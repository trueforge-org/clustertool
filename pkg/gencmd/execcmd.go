package gencmd

import (
	"fmt"
	"github.com/rs/zerolog/log"
	"github.com/trueforge-org/clustertool/pkg/clusterconfig"
	"github.com/trueforge-org/clustertool/pkg/helper"
	"github.com/trueforge-org/clustertool/pkg/nodestatus"
	"os/exec"
	"slices"
	"strings"
	"time"
)

var runCommand = helper.RunCommandWithTimeout
var checkStatus = nodestatus.CheckStatus
var waitReady = func(node string) error { _, err := nodestatus.WaitForHealth(node, nil); return err }
var checkMachineHealth = nodestatus.CheckHealth
var guardControlPlane = controlPlaneGuard
var recoveryDelay = func() { time.Sleep(5 * time.Second) }
var readBootID = func(node string) (string, error) {
	inv, err := clusterconfig.LoadInventory()
	if err != nil {
		return "", err
	}
	nodes, err := inv.Select(node)
	if err != nil {
		return "", err
	}
	out, stderr, err := runCommand(nodeCommand("read", nodes[0], "/proc/sys/kernel/random/boot_id", "-e", node).Args, true)
	if err != nil {
		return "", fmt.Errorf("node %s boot ID: %w: %s", node, err, strings.TrimSpace(stderr))
	}
	nodestatus.LogTalosWarnings(node, stderr)
	id := strings.TrimSpace(out)
	if id == "" {
		return "", fmt.Errorf("empty boot ID on %s", node)
	}
	return id, nil
}

func ExecCmd(cmd Command) error {
	_, err := executeCommand(cmd)
	return err
}

func executeCommand(cmd Command) ([]byte, error) {
	if cmd.Err != nil {
		return nil, cmd.Err
	}
	if len(cmd.Args) < 2 {
		return nil, fmt.Errorf("empty Talos command")
	}
	var err error
	cmd, err = resolveControlPlane(cmd)
	if err != nil {
		return nil, err
	}
	operation := cmd.Args[1]
	switch operation {
	case "apply-config":
		log.Info().Str("node", cmd.Node).Msg("Applying Talos configuration")
	case "upgrade":
		log.Info().Str("node", cmd.Node).Msg("Upgrading Talos")
	}
	defer helper.StartProgress(fmt.Sprintf("Waiting for Talos %s on %s", operation, cmd.Node))()
	out, stderr, err := runCommand(cmd.Args, false)
	if err != nil {
		// Keep the full diagnostics on the exit error without replaying the live output.
		if exitErr, ok := err.(*exec.ExitError); ok {
			exitErr.Stderr = []byte(stderr)
		}
		return []byte(out), fmt.Errorf("node %s, %s: %w", cmd.Node, operation, err)
	}
	return []byte(out), nil
}

func resolveControlPlane(cmd Command) (Command, error) {
	if !cmd.Failover {
		return cmd, nil
	}
	inv, err := clusterconfig.LoadInventory()
	if err != nil {
		return cmd, err
	}
	address, err := ExistingControlPlane(inv)
	if err != nil {
		return cmd, err
	}
	cmd.Args = append([]string{}, cmd.Args...)
	for i := 0; i+1 < len(cmd.Args); i++ {
		if cmd.Args[i] == "-n" {
			cmd.Args[i+1] = address
		}
	}
	cmd.Node = address
	return cmd, nil
}

// Execute the already validated generated files. Never regenerate during execution.
func ExecCmds(commands []Command, healthcheck bool) error {
	if len(commands) == 0 {
		return fmt.Errorf("no node commands generated")
	}
	for _, cmd := range commands {
		if cmd.Err != nil {
			return cmd.Err
		}
	}
	var confirmedPair []string
	for index, cmd := range commands {
		if len(cmd.Args) < 2 {
			return fmt.Errorf("empty Talos command")
		}
		operation := cmd.Args[1]
		var bootID string
		var members []string
		disruptive := operation == "apply-config" || operation == "upgrade" || operation == "reset"
		if disruptive {
			stage, err := checkStatus(cmd.Node)
			if err != nil {
				return fmt.Errorf("node %s preflight (%d completed, %d pending): %w", cmd.Node, index, len(commands)-index, err)
			}
			if stage == "maintenance" {
				if operation != "apply-config" {
					return fmt.Errorf("node %s is in maintenance; apply its configuration first", cmd.Node)
				}
				// Maintenance uses a direct endpoint. Never ask another configured endpoint
				// to proxy an unauthenticated request to an unconfigured node.
				cmd.Args = append(append([]string{}, cmd.Args...), "-e", cmd.Node, "--insecure")
			} else if healthcheck {
				if err := waitReady(cmd.Node); err != nil {
					return fmt.Errorf("node %s preflight: %w", cmd.Node, err)
				}
				if operation == "apply-config" {
					bootID, err = readBootID(cmd.Node)
					if err != nil {
						return fmt.Errorf("node %s boot identity: %w", cmd.Node, err)
					}
				}
				if operation != "reset" {
					members, err = guardControlPlane(cmd.Node)
					if err != nil {
						return fmt.Errorf("node %s control-plane preflight: %w", cmd.Node, err)
					}
					if operation == "apply-config" && len(members) == 2 {
						log.Warn().Msg("A configuration change can restart etcd and temporarily interrupt quorum even without a reboot.")
						cmd.Args = append(append([]string{}, cmd.Args...), "--mode=no-reboot")
					}
				}
			}
		}
		if operation == "upgrade" && len(members) > 0 {
			if len(members) == 2 && confirmedPair == nil {
				if !confirmQuorumLoss() {
					return fmt.Errorf("upgrade cancelled: temporary loss of etcd quorum was not confirmed")
				}
				confirmedPair = members
				// The cluster may have changed while waiting for the operator.
				current, err := guardControlPlane(cmd.Node)
				if err != nil {
					return fmt.Errorf("node %s after confirmation: %w", cmd.Node, err)
				}
				members = current
			}
			if confirmedPair != nil && !slices.Equal(confirmedPair, members) {
				return fmt.Errorf("node %s: etcd membership changed since confirmation", cmd.Node)
			}
		}
		out, err := executeCommand(cmd)
		if err != nil {
			return fmt.Errorf("%d completed; stopped with %d pending: %w", index, len(commands)-index-1, err)
		}
		if healthcheck && disruptive && operation != "reset" {
			if bootID != "" && strings.Contains(strings.ToLower(string(out)), "with a reboot") {
				start := time.Now()
				deadline := start.Add(15 * time.Minute)
				for {
					current, err := readBootID(cmd.Node)
					if err == nil && current != bootID {
						break
					}
					if time.Now().After(deadline) {
						return fmt.Errorf("node %s did not complete its requested reboot", cmd.Node)
					}
					log.Info().Str("node", cmd.Node).Msgf("Waiting for reboot (%s elapsed)", time.Since(start).Truncate(time.Second))
					recoveryDelay()
				}
			}
			if len(members) > 0 {
				err = waitForStableControlPlane(cmd.Node)
			} else {
				err = waitReady(cmd.Node)
			}
			if err != nil {
				return fmt.Errorf("node %s recovery; %d pending: %w", cmd.Node, len(commands)-index-1, err)
			}
			recovered, err := guardControlPlane(cmd.Node)
			if err != nil {
				return fmt.Errorf("node %s membership after recovery: %w", cmd.Node, err)
			}
			if len(members) > 0 && !slices.Equal(members, recovered) {
				return fmt.Errorf("node %s: etcd membership changed during recovery (before %v, after %v)", cmd.Node, members, recovered)
			}
		}
	}
	return nil
}
