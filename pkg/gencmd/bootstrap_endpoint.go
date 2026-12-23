package gencmd

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/rs/zerolog/log"
	"github.com/trueforge-org/clustertool/pkg/clusterconfig"
	"github.com/trueforge-org/clustertool/pkg/helper"
)

func bootstrapCommand(inv *clusterconfig.Inventory, operation string, extra ...string) Command {
	node := inv.Bootstrap()
	return nodeCommand(operation, node, append([]string{"-e", node.Address}, extra...)...)
}

// Bound both membership probes and bootstrap RPCs by the overall installation deadline.
var runBootstrapCommand = func(ctx context.Context, args []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var output bytes.Buffer
	cmd.Stdout, cmd.Stderr = &output, &output
	err := cmd.Run()
	if ctx.Err() != nil {
		return output.Bytes(), ctx.Err()
	}
	return output.Bytes(), err
}

var certificateNotYetValid = regexp.MustCompile(`x509: certificate has expired or is not yet valid: current time (\S+) is before ([0-9T:.+Z-]+)`)

// Talosctl reports the verifier's time and certificate NotBefore in RFC3339.
// Retry only a small positive gap; every attempt still verifies TLS normally.
func shortBootstrapCertificateDelay(out []byte, err error) bool {
	message := string(out) + " " + err.Error()
	matches := certificateNotYetValid.FindStringSubmatch(message)
	if len(matches) != 3 {
		return false
	}
	current, currentErr := time.Parse(time.RFC3339Nano, matches[1])
	notBefore, notBeforeErr := time.Parse(time.RFC3339Nano, matches[2])
	if currentErr != nil || notBeforeErr != nil {
		return false
	}
	gap := notBefore.Sub(current)
	return gap > 0 && gap <= 30*time.Second
}

func permanentBootstrapError(out []byte, err error) bool {
	message := strings.ToLower(string(out) + " " + err.Error())
	for _, fatal := range []string{"unknown authority", "is after", "unauthenticated", "permissiondenied", "permission denied", "invalidargument", "invalid argument", "unknown flag"} {
		if strings.Contains(message, fatal) {
			return true
		}
	}
	return (strings.Contains(message, "x509") || strings.Contains(message, "certificate")) &&
		!shortBootstrapCertificateDelay(out, err)
}

func temporaryBootstrapError(out []byte, err error) bool {
	if permanentBootstrapError(out, err) {
		return false
	}
	if shortBootstrapCertificateDelay(out, err) {
		return true
	}
	message := strings.ToLower(string(out) + " " + err.Error())
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	// Talos can report these startup conditions before etcd can bootstrap.
	for _, detail := range []string{string(out), err.Error()} {
		reason := strings.ToLower(strings.TrimSpace(detail))
		if _, desc, ok := strings.Cut(reason, "code = failedprecondition desc = "); ok {
			reason = desc
		}
		switch reason {
		case "etcd is not ready yet", "time is not in sync yet",
			"bootstrap is not allowed during unattended install (phase: pending)",
			"bootstrap is not allowed during unattended install (phase: installing)",
			"bootstrap is not allowed during unattended install (phase: waiting-for-reboot)":
			return true
		}
	}
	for _, temporary := range []string{"bootstrap is not available yet", "connection refused", "connection reset", "no route to host", "network is unreachable", "i/o timeout", "transport is closing", "unexpected eof"} {
		if strings.Contains(message, temporary) {
			return true
		}
	}
	return strings.Contains(message, "code = unavailable") && strings.Contains(message, "eof")
}

func bootstrapIfNeeded(inv *clusterconfig.Inventory) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()
	return waitForBootstrap(ctx, inv, 5*time.Second)
}

func waitForBootstrap(ctx context.Context, inv *clusterconfig.Inventory, interval time.Duration) error {
	node := inv.Bootstrap().Address
	var lastErr error
	defer helper.StartProgress("Waiting for bootstrap on " + node)()
	var lastReason string
	certificateWaiting := false
	reportCertificateWait := func(out []byte, err error) {
		if !certificateWaiting && shortBootstrapCertificateDelay(out, err) {
			log.Info().Msgf("Waiting for the Talos certificate to become valid on %s; retrying with TLS verification.", node)
			certificateWaiting = true
		}
	}
	for {
		// A previous RPC may have succeeded even if its response was lost.
		for _, n := range inv.Nodes {
			if n.Role != "control-plane" {
				continue
			}
			if ctx.Err() != nil {
				break
			}
			cmd := nodeCommand("etcd", n, "members", "-e", n.Address)
			if cmd.Err != nil {
				return cmd.Err
			}
			out, err := runBootstrapCommand(ctx, cmd.Args)
			if err != nil {
				probeErr := fmt.Errorf("read etcd membership on %s: %w: %s", n.Address, err, strings.TrimSpace(string(out)))
				if n.Address == node && permanentBootstrapError(out, err) {
					return probeErr
				}
				if n.Address == node {
					reportCertificateWait(out, err)
				}
				lastErr = probeErr
				log.Debug().Err(probeErr).Msg("Bootstrap membership not available")
			}
			if err == nil {
				if _, parseErr := parseEtcdMembers(string(out), true); parseErr == nil {
					log.Info().Str("node", n.Address).Msg("Existing etcd membership confirmed, skipping bootstrap")
					return nil
				}
			}
		}
		if ctx.Err() != nil {
			return fmt.Errorf("waiting for bootstrap on %s: %w; last error: %v", node, ctx.Err(), lastErr)
		}
		cmd := bootstrapCommand(inv, "bootstrap")
		if cmd.Err != nil {
			return cmd.Err
		}
		if lastReason == "" {
			log.Info().Str("node", node).Msg("Bootstrapping etcd")
		}
		out, err := runBootstrapCommand(ctx, cmd.Args)
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("node %s, bootstrap: %w: %s", node, err, strings.TrimSpace(string(out)))
		if !temporaryBootstrapError(out, err) {
			return lastErr
		}
		reportCertificateWait(out, err)
		reason := "Waiting for the Talos API"
		if _, detail, ok := strings.Cut(string(out), "code = FailedPrecondition desc = "); ok {
			reason = "Waiting to bootstrap: " + strings.TrimSpace(detail)
		}
		if reason != lastReason {
			log.Info().Str("node", node).Msg(reason)
			lastReason = reason
		}
		log.Debug().Err(lastErr).Msg("Bootstrap not ready; retrying")
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return fmt.Errorf("waiting for bootstrap on %s: %w; last error: %v", node, ctx.Err(), lastErr)
		case <-timer.C:
		}
	}
}
