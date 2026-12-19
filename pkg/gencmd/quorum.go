package gencmd

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/trueforge-org/clustertool/pkg/clusterconfig"
	"github.com/trueforge-org/clustertool/pkg/talosconfig"
	fthelper "github.com/trueforge-org/forgetool/v4/pkg/helper"
)

// etcdMembers parses the pinned Talos CLI's table, failing closed if its format
// changes. Learners cannot be counted as voting members.
func etcdMembers(output string) ([]string, error) {
	return parseEtcdMembers(output, false)
}

func parseEtcdMembers(output string, allowLearners bool) ([]string, error) {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) < 2 || strings.Join(strings.Fields(lines[0]), " ") != "NODE ID HOSTNAME PEER URLS CLIENT URLS LEARNER" {
		return nil, fmt.Errorf("unrecognized or empty etcd membership response")
	}
	var hosts []string
	seen := map[string]bool{}
	for _, line := range lines[1:] {
		fields := strings.Fields(line)
		if len(fields) != 6 || (fields[5] != "false" && (!allowLearners || fields[5] != "true")) || seen[fields[2]] {
			return nil, fmt.Errorf("etcd membership is incomplete, contains learners, or is ambiguous")
		}
		seen[fields[2]] = true
		hosts = append(hosts, fields[2])
	}
	return hosts, nil
}

// controlPlaneGuard returns the sorted live voters for a control plane and
// no members for a worker. Inventory entries alone do not prove membership.
func controlPlaneGuard(address string) ([]string, error) {
	inv, err := clusterconfig.LoadInventory()
	if err != nil {
		return nil, err
	}
	selected, err := inv.Select(address)
	if err != nil {
		return nil, err
	}
	if selected[0].Role != "control-plane" {
		return nil, nil
	}
	out, stderr, err := runCommand(nodeCommand("etcd", selected[0], "members", "-e", address).Args, true)
	if err != nil {
		return nil, fmt.Errorf("read etcd membership on %s: %w: %s", address, err, strings.TrimSpace(stderr))
	}
	if strings.TrimSpace(stderr) != "" {
		log.Warn().Str("node", address).Msg(strings.TrimSpace(stderr))
	}
	hosts, err := etcdMembers(out)
	if err != nil {
		return nil, err
	}
	known := map[string]clusterconfig.Node{}
	for _, n := range inv.Nodes {
		if n.Role != "control-plane" {
			continue
		}
		host, err := talosconfig.GeneratedNodeValue(talosconfig.NodeConfigPath(n), "HostnameConfig", "hostname")
		if err != nil {
			return nil, err
		}
		if _, exists := known[host]; exists {
			return nil, fmt.Errorf("multiple control planes have hostname %s", host)
		}
		known[host] = n
	}
	for _, host := range hosts {
		n, ok := known[host]
		if !ok {
			return nil, fmt.Errorf("live etcd member %s is absent from generated clustertool.yaml nodes; reconcile clustertool.yaml before maintenance", host)
		}
		if _, err := checkMemberHealth(n.Address); err != nil {
			return nil, fmt.Errorf("etcd member %s is not ready: %w", host, err)
		}
	}
	slices.Sort(hosts)
	return hosts, nil
}

// Talos can report the machine ready while the etcd quorum check is still unknown.
func checkMemberHealth(address string) (string, error) {
	if err := checkMachineHealth(address, "ready", true); err != nil {
		return "", err
	}
	cmd := nodeCommand("get", clusterconfig.Node{Address: address}, "services", "etcd", "-e", address, "-o", "json")
	out, stderr, err := runCommand(cmd.Args, true)
	if err != nil {
		return "", fmt.Errorf("read etcd service on %s: %w: %s", address, err, strings.TrimSpace(stderr))
	}
	if strings.TrimSpace(stderr) != "" {
		log.Warn().Str("node", address).Msg(strings.TrimSpace(stderr))
	}
	var service struct {
		Metadata struct {
			Created string `json:"created"`
		} `json:"metadata"`
		Spec struct {
			Running bool  `json:"running"`
			Healthy bool  `json:"healthy"`
			Unknown *bool `json:"unknown"`
		} `json:"spec"`
	}
	if err := json.Unmarshal([]byte(out), &service); err != nil {
		return "", fmt.Errorf("decode etcd service on %s: %w", address, err)
	}
	if service.Spec.Unknown == nil || *service.Spec.Unknown {
		return "", fmt.Errorf("etcd health on %s is unknown", address)
	}
	if !service.Spec.Running || !service.Spec.Healthy {
		return "", fmt.Errorf("etcd on %s is not healthy (running=%t, healthy=%t)", address, service.Spec.Running, service.Spec.Healthy)
	}
	return service.Metadata.Created, nil
}

// A configuration change can restart etcd after the machine first reports ready.
func waitForStableControlPlane(address string) error {
	const window = 30 * time.Second
	start := time.Now()
	deadline := start.Add(15 * time.Minute)
	logger := log.With().Str("node", address).Logger()
	logger.Info().Msgf("Waiting for the control plane and etcd to stay healthy for %s", window)
	var stableSince time.Time
	var serviceCreated string
	var lastErr error
	for time.Now().Before(deadline) {
		created, err := checkMemberHealth(address)
		now := time.Now()
		if !now.Before(deadline) {
			lastErr = err
			break
		}
		if err != nil {
			lastErr = err
			stableSince = time.Time{}
			logger.Info().Err(err).Msgf("Waiting for control-plane recovery (%s elapsed)", now.Sub(start).Truncate(time.Second))
		} else if stableSince.IsZero() || created != serviceCreated {
			// Talos recreates the service resource on restart, even between polls.
			if serviceCreated != "" && created != serviceCreated {
				logger.Info().Msg("Etcd service restarted, restarting stabilization period")
			}
			serviceCreated = created
			stableSince = now
		} else if now.Sub(stableSince) >= window {
			logger.Info().Msgf("Control plane and etcd are stable (%s/%s)", now.Sub(stableSince).Truncate(time.Second), window)
			return nil
		}
		if err == nil {
			logger.Info().Msgf("Control plane and etcd healthy (%s/%s)", now.Sub(stableSince).Truncate(time.Second), window)
		}
		time.Sleep(min(5*time.Second, deadline.Sub(now)))
	}
	if lastErr != nil {
		return fmt.Errorf("control plane did not stabilize within 15 minutes: %w", lastErr)
	}
	return fmt.Errorf("control plane did not stabilize within 15 minutes")
}

func confirmQuorumLoss() bool {
	log.Warn().Msg("Both etcd voters are required for quorum. Each control-plane reboot will interrupt Kubernetes writes until both members recover. Verify your etcd backup before continuing.")
	if fthelper.NonInteractive {
		return false
	}
	fmt.Print("Upgrade with temporary loss of etcd quorum? [y/N]: ")
	var answer string
	_, err := fmt.Scanln(&answer)
	return err == nil && (strings.EqualFold(answer, "y") || strings.EqualFold(answer, "yes"))
}
