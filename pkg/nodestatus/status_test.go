package nodestatus

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func TestTalosVersionWarnings(t *testing.T) {
	const (
		first  = "192.0.2.1"
		second = "192.0.2.2"
		older  = "1.15.0-rc.0 is older than client version 1.15.0"
		newer  = "1.15.0-rc.1 is older than client version 1.15.0"
		raw    = "WARNING: " + first + ": server version " + older
		other  = "WARNING: unrelated warning"
	)
	logger := log.Logger
	t.Cleanup(func() {
		log.Logger = logger
		lastVersionWarning.Delete(first)
		lastVersionWarning.Delete(second)
	})
	var messages bytes.Buffer
	log.Logger = zerolog.New(&messages)

	LogTalosWarnings(first, raw)
	LogTalosWarnings(second, "WARNING: "+second+": server version "+older)
	LogTalosWarnings("control-1", other+"\r\n"+raw+"\r\n"+other+"\r\n")
	LogTalosWarnings(first, "WARNING: server version "+newer)
	LogTalosWarnings(first, raw)
	LogTalosWarnings(first, "")

	type event struct{ Level, Node, Message string }
	var got []event
	for line := range bytes.Lines(messages.Bytes()) {
		var e event
		if err := json.Unmarshal(line, &e); err != nil {
			t.Fatal(err)
		}
		got = append(got, e)
	}
	want := []event{
		{"warn", first, "Server version " + older},
		{"warn", second, "Server version " + older},
		{"warn", "control-1", other},
		{"debug", first, "Server version " + older},
		{"warn", "control-1", other},
		{"warn", first, "Server version " + newer},
		{"warn", first, "Server version " + older},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestStatusWarningAndInsecureGuard(t *testing.T) {
	t.Cleanup(func() { lastVersionWarning.Delete("192.168.1.151") })
	for _, stage := range []string{"maintenance", "running", "", "not maintenance"} {
		t.Run(stage, func(t *testing.T) {
			previous, logger := runCommand, log.Logger
			t.Cleanup(func() { runCommand, log.Logger = previous, logger })
			var messages bytes.Buffer
			log.Logger = zerolog.New(&messages)
			calls := 0
			runCommand = func(args []string, silent bool) (string, string, error) {
				calls++
				if !silent {
					t.Fatal("status command must be silent")
				}
				if calls == 1 {
					return "", "certificate signed by unknown authority", errors.New("exit status 1")
				}
				if !strings.Contains(strings.Join(args, " "), "--insecure") {
					t.Fatal("missing maintenance retry")
				}
				return stage + "\n", "WARNING: server version 1.14.0 is older than client version 1.14.1", nil
			}
			got, err := CheckStatus("192.168.1.151")
			if (err == nil) != (stage == "maintenance") {
				t.Fatalf("status=%q err=%v", got, err)
			}
			if stage == "maintenance" && got != stage {
				t.Fatal(got)
			}
			if strings.Contains(messages.String(), "Node is in maintenance mode") != (stage == "maintenance") {
				t.Fatalf("unexpected maintenance report: %s", messages.String())
			}
			if calls != 2 || !strings.Contains(messages.String(), "Server version 1.14.0") {
				t.Fatalf("calls=%d logs=%s", calls, messages.String())
			}
		})
	}
}

func TestReadyWarningAndCommandFailure(t *testing.T) {
	previous := runCommand
	t.Cleanup(func() { runCommand = previous })
	runCommand = func([]string, bool) (string, string, error) { return "true\n", "WARNING: version mismatch", nil }
	if got, err := CheckReadyStatus("node", true); err != nil || got != "true" {
		t.Fatal(got, err)
	}
	runCommand = func([]string, bool) (string, string, error) { return "false", "WARNING: true is not the status", nil }
	if _, err := CheckReadyStatus("node", true); err == nil {
		t.Fatal("stderr influenced readiness")
	}
	failure := errors.New("exit status 1")
	runCommand = func([]string, bool) (string, string, error) { return "maintenance", "connection refused", failure }
	if _, err := CheckStatus("node"); !errors.Is(err, failure) || !strings.Contains(err.Error(), "connection refused") {
		t.Fatal(err)
	}
	if _, err := CheckReadyStatus("node", true); !errors.Is(err, failure) || !strings.Contains(err.Error(), "connection refused") {
		t.Fatal(err)
	}
}

func TestNodeStatusLogLevels(t *testing.T) {
	t.Cleanup(func() {
		for _, node := range []string{"cp-a", "cp-b"} {
			lastStageLog.Delete(node)
			lastReadinessLog.Delete(node)
		}
	})
	previous, logger := runCommand, log.Logger
	t.Cleanup(func() { runCommand, log.Logger = previous, logger })
	var messages bytes.Buffer
	log.Logger = zerolog.New(&messages)

	for _, tc := range []struct {
		node, stage, ready                                      string
		checkLevel, stageLevel, readinessCheckLevel, readyLevel string
	}{
		{"cp-a", "maintenance", "", "info", "info", "", ""},
		{"cp-a", "maintenance", "", "debug", "debug", "", ""},
		{"cp-a", "booting", "", "debug", "info", "", ""},
		{"cp-a", "running", "false", "debug", "info", "info", "info"},
		{"cp-a", "running", "false", "debug", "debug", "debug", "debug"},
		{"cp-b", "running", "true", "info", "info", "info", "info"},
		{"cp-a", "running", "true", "debug", "debug", "debug", "info"},
		{"cp-a", "running", "true", "debug", "debug", "debug", "debug"},
		{"cp-a", "running", "false", "debug", "debug", "debug", "info"},
		{"cp-a", "running", "true", "debug", "debug", "debug", "info"},
		{"cp-a", "booting", "", "debug", "info", "", ""},
		{"cp-a", "running", "true", "debug", "info", "debug", "info"},
	} {
		messages.Reset()
		var stages, readiness int
		runCommand = func(args []string, silent bool) (string, string, error) {
			switch args[len(args)-1] {
			case "jsonpath={.spec.stage}":
				stages++
				return tc.stage, "", nil
			case "jsonpath={.spec.status.ready}":
				readiness++
				return tc.ready, "", nil
			default:
				t.Fatalf("unexpected command: %v", args)
				return "", "", nil
			}
		}
		err := CheckHealth(tc.node, "ready", true)
		wantReadiness := 0
		if tc.stage == "running" {
			wantReadiness = 1
		}
		if (err == nil) != (tc.ready == "true") || stages != 1 || readiness != wantReadiness {
			t.Fatalf("%+v: stages=%d readiness=%d err=%v", tc, stages, readiness, err)
		}
		var check, stage, readinessCheck, ready string
		for line := range bytes.Lines(messages.Bytes()) {
			var event struct{ Level, Message, Node, Status string }
			if err := json.Unmarshal(line, &event); err != nil {
				t.Fatal(err)
			}
			if event.Node != tc.node {
				continue
			}
			switch event.Message {
			case "Checking node status":
				check = event.Level
			case "Checking node readiness status":
				readinessCheck = event.Level
			case "Node is ready", "Node is not ready":
				ready = event.Level
			default:
				if event.Status == tc.stage {
					stage = event.Level
				}
			}
		}
		if check != tc.checkLevel || stage != tc.stageLevel || readinessCheck != tc.readinessCheckLevel || ready != tc.readyLevel {
			t.Fatalf("%+v: got check=%s stage=%s readinessCheck=%s ready=%s", tc, check, stage, readinessCheck, ready)
		}
	}
}
