package gencmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/trueforge-org/clustertool/pkg/helper"
)

const healthyEtcd = `{"metadata":{"created":"2026-01-01T10:00:00Z"},"spec":{"running":true,"healthy":true,"unknown":false}}`

func TestMemberHealth(t *testing.T) {
	mockExecution(t)
	for _, tc := range []struct {
		name, output string
		wantHealthy  bool
	}{
		{"healthy", healthyEtcd, true},
		{"stopped", `{"spec":{"running":false,"healthy":true,"unknown":false}}`, false},
		{"unhealthy", `{"spec":{"running":true,"healthy":false,"unknown":false}}`, false},
		{"unknown", `{"spec":{"running":true,"healthy":true,"unknown":true}}`, false},
		{"incomplete", `{"spec":{"running":true,"healthy":true}}`, false},
		{"invalid", "not JSON", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runCommand = func(args []string, silent bool) (string, string, error) {
				if !silent || args[1] != "get" || !strings.HasSuffix(strings.Join(args, " "), "-n cp1 services etcd -e cp1 -o json") {
					t.Fatalf("unexpected etcd health check: %v", args)
				}
				return tc.output, "WARNING: version mismatch", nil
			}
			if _, err := checkMemberHealth("cp1"); (err == nil) != tc.wantHealthy {
				t.Fatalf("want healthy=%v, got %v", tc.wantHealthy, err)
			}
		})
	}
}

func TestTwoMemberApplyCannotReboot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockExecution(t)
		guardControlPlane = func(string) ([]string, error) { return []string{"cp1", "cp2"}, nil }
		start := time.Now()
		var applied []string
		runCommand = func(args []string, _ bool) (string, string, error) {
			if args[1] == "get" {
				// Initially ready, then etcd restarts without a node reboot.
				if time.Since(start) == 10*time.Second {
					return "", "", errors.New("etcd service unavailable")
				}
				return healthyEtcd, "", nil
			}
			if !slices.Contains(args, "--mode=no-reboot") {
				t.Fatalf("missing no-reboot: %v", args)
			}
			if len(applied) > 0 && time.Since(start) < 45*time.Second {
				t.Fatalf("second apply before recovery: %s", time.Since(start))
			}
			applied = append(applied, args[2])
			return "", "", nil
		}
		if err := ExecCmds(controlPlaneCommands("apply-config"), true); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(applied, []string{"cp1", "cp2"}) || time.Since(start) != 75*time.Second {
			t.Fatalf("applied %v in %s", applied, time.Since(start))
		}
	})
}

func controlPlaneCommands(operation string) []Command {
	return []Command{
		{Node: "cp1", Args: []string{"talosctl", operation, "cp1"}},
		{Node: "cp2", Args: []string{"talosctl", operation, "cp2"}},
	}
}

func TestEtcdRestartBetweenHealthChecks(t *testing.T) {
	var output bytes.Buffer
	original := log.Logger
	log.Logger = zerolog.New(&output)
	t.Cleanup(func() { log.Logger = original })
	synctest.Test(t, func(t *testing.T) {
		mockExecution(t)
		start := time.Now()
		runCommand = func([]string, bool) (string, string, error) {
			if time.Since(start) >= 20*time.Second {
				return strings.Replace(healthyEtcd, "10:00:00", "10:00:18", 1), "", nil
			}
			return healthyEtcd, "", nil
		}
		if err := waitForStableControlPlane("cp1"); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 50*time.Second {
			t.Fatalf("expected 30 seconds after detecting the new service, got %s total", elapsed)
		}
		before, after, detected := strings.Cut(output.String(), "Etcd service restarted")
		if !detected || strings.Contains(before, "are stable") || !strings.Contains(after, "healthy (0s/30s)") || !strings.Contains(after, "are stable (30s/30s)") {
			t.Fatalf("progress did not restart with the service:\n%s", output.String())
		}
	})
}

func TestUpgradeOnlyStabilizesExistingControlPlanes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockExecution(t)
		guardControlPlane = func(node string) ([]string, error) {
			if node == "cp1" {
				return []string{node}, nil
			}
			return nil, nil
		}
		start := time.Now()
		runCommand = func(args []string, _ bool) (string, string, error) {
			if args[1] == "get" && !slices.Contains(args, "cp1") {
				t.Fatal("worker checked for etcd")
			}
			return healthyEtcd, "", nil
		}
		commands := []Command{
			{Node: "cp1", Args: []string{"talosctl", "upgrade"}},
			{Node: "worker", Args: []string{"talosctl", "upgrade"}},
		}
		if err := ExecCmds(commands, true); err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed != 30*time.Second {
			t.Fatalf("expected one stabilization window, got %s", elapsed)
		}
	})
}

func TestControlPlaneRecoveryTimeoutStopsUpgrade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		mockExecution(t)
		guardControlPlane = func(string) ([]string, error) { return []string{"cp1", "cp2", "cp3"}, nil }
		start := time.Now()
		var upgraded []string
		runCommand = func(args []string, _ bool) (string, string, error) {
			if args[1] == "get" {
				return healthyEtcd, "", nil
			}
			upgraded = append(upgraded, args[2])
			return "", "", nil
		}
		checkMachineHealth = func(string, string, bool) error {
			if time.Since(start)%(25*time.Second) == 0 {
				return errors.New("machine not ready")
			}
			return nil
		}
		err := ExecCmds(controlPlaneCommands("upgrade"), true)
		if err == nil || !strings.Contains(err.Error(), "machine not ready") || time.Since(start) != 15*time.Minute || !slices.Equal(upgraded, []string{"cp1"}) {
			t.Fatalf("upgraded %v in %s: %v", upgraded, time.Since(start), err)
		}
	})
}

func TestTwoMemberUpgrade(t *testing.T) {
	for _, tc := range []struct {
		name, input, failure, wantError string
		wantUpgrades                    int
	}{
		{"declined", "n\n", "", "not confirmed", 0},
		{"no input", "", "", "not confirmed", 0},
		{"membership changed during prompt", "y\n", "prompt", "membership changed", 0},
		{"confirmed once", "yes\n", "", "", 2},
		{"peer unhealthy", "y\n", "preflight", "not healthy", 0},
		{"lost member", "y\n", "missing", "membership changed", 1},
		{"peer failed", "y\n", "recovery", "not healthy", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mockExecution(t)
			guardControlPlane = controlPlaneGuard
			commands := twoMemberUpgradeFixture(t, tc.input)
			synctest.Test(t, func(t *testing.T) {
				var upgrades, membershipReads int
				start := time.Now()
				runCommand = func(args []string, _ bool) (string, string, error) {
					switch args[1] {
					case "version":
						return `{"version":{"tag":"v1.14.8"}}`, "", nil
					case "etcd":
						membershipReads++
						members := "NODE ID HOSTNAME PEER URLS CLIENT URLS LEARNER\n10.0.0.1 1 control-1 peer1 client1 false\n"
						// Two preflight reads, then one before and one after confirmation.
						if tc.failure == "missing" && upgrades > 0 || tc.failure == "prompt" && membershipReads >= 4 {
							return members, "", nil
						}
						return members + "10.0.0.1 2 control-2 peer2 client2 false\n", "", nil
					case "get":
						if slices.Contains(args, "10.0.0.2") && (tc.failure == "preflight" || tc.failure == "recovery" && upgrades > 0) {
							return `{"spec":{"running":true,"healthy":false,"unknown":false}}`, "", nil
						}
						return healthyEtcd, "", nil
					case "upgrade":
						if time.Since(start) < time.Duration(upgrades)*30*time.Second {
							t.Fatal("second upgrade before stabilization")
						}
						upgrades++
						return "", "", nil
					default:
						t.Fatalf("unexpected command: %v", args)
						return "", "", nil
					}
				}
				err := PreflightUpgrade(commands, Command{})
				if err == nil {
					err = ExecCmds(commands, true)
				}
				if upgrades != tc.wantUpgrades || (err == nil) != (tc.wantError == "") || err != nil && !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("upgrades=%d, error=%v", upgrades, err)
				}
			})
		})
	}
}

func twoMemberUpgradeFixture(t *testing.T, answer string) []Command {
	t.Helper()
	withSingleNodeFixture(t)
	oldGenerated := helper.TalosGenerated
	helper.TalosGenerated = t.TempDir()
	t.Cleanup(func() { helper.TalosGenerated = oldGenerated })
	if err := os.Mkdir(filepath.Join(helper.TalosPath, "patches", "nodes", "control-2"), 0700); err != nil {
		t.Fatal(err)
	}
	inventory := filepath.Join(helper.TalosPath, "clustertool.yaml")
	data, err := os.ReadFile(inventory)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(inventory, append(data, "  - name: control-2\n    role: control-plane\n    address: 10.0.0.2\n"...), 0600); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"control-1", "control-2"} {
		config := "kind: HostnameConfig\nhostname: " + name + "\n---\nkind: UnattendedInstallConfig\ninstaller:\n  image: factory.talos.dev/metal-installer/test:v1.15.0-rc.0\n"
		if err := os.WriteFile(filepath.Join(helper.TalosGenerated, name+".yaml"), []byte(config), 0600); err != nil {
			t.Fatal(err)
		}
	}
	input, err := os.CreateTemp(t.TempDir(), "answer")
	if err != nil {
		t.Fatal(err)
	}
	oldInput := os.Stdin
	os.Stdin = input
	t.Cleanup(func() { os.Stdin = oldInput; input.Close() })
	if _, err := input.WriteString(answer); err != nil {
		t.Fatal(err)
	}
	if _, err := input.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	commands, err := GenUpgrade("all", nil)
	if err != nil {
		t.Fatal(err)
	}
	return commands
}
