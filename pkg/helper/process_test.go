package helper

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"
)

func TestCommandChild(t *testing.T) {
	mode := os.Getenv("CLUSTERTOOL_COMMAND_TEST")
	if mode == "" {
		return
	}
	if mode == "stream" {
		fmt.Fprintln(os.Stdout, "bootstrap is not available yet")
		fmt.Fprintln(os.Stderr, "x509: certificate signed by unknown authority")
		os.Exit(7)
	}
	fmt.Fprint(os.Stdout, "maintenance")
	fmt.Fprint(os.Stderr, "WARNING: server version is older than client version\n")
	switch mode {
	case "fail":
		os.Exit(7)
	case "timeout":
		time.Sleep(time.Minute)
	}
	os.Exit(0)
}

func TestRunCommandWithTimeout(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"ok", "fail", "timeout"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("CLUSTERTOOL_COMMAND_TEST", mode)
			out, stderr, err := RunCommandWithTimeout([]string{exe, "-test.run=^TestCommandChild$"}, true)
			if out != "maintenance" || !strings.Contains(stderr, "WARNING:") {
				t.Fatalf("stdout=%q stderr=%q", out, stderr)
			}
			if (err != nil) != (mode != "ok") {
				t.Fatalf("unexpected error: %v", err)
			}
			if mode == "timeout" && (!errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "30s")) {
				t.Fatalf("missing timeout context: %v", err)
			}
		})
	}
	if _, _, err := RunCommandWithTimeout(nil, true); err == nil {
		t.Fatal("empty command accepted")
	}
}

func TestRunCommandStreamsUnfilteredOutput(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLUSTERTOOL_COMMAND_TEST", "stream")
	stdout, err := os.CreateTemp(t.TempDir(), "stdout")
	if err != nil {
		t.Fatal(err)
	}
	defer stdout.Close()
	stderr, err := os.CreateTemp(t.TempDir(), "stderr")
	if err != nil {
		t.Fatal(err)
	}
	defer stderr.Close()
	originalOut, originalErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = stdout, stderr
	out, diagnostic, err := RunCommandWithTimeout([]string{exe, "-test.run=^TestCommandChild$"}, false)
	os.Stdout, os.Stderr = originalOut, originalErr
	if err == nil || out != "bootstrap is not available yet\n" || diagnostic != "x509: certificate signed by unknown authority\n" {
		t.Fatalf("stdout=%q stderr=%q err=%v", out, diagnostic, err)
	}
	for file, want := range map[*os.File]string{stdout: out, stderr: diagnostic} {
		got, err := os.ReadFile(file.Name())
		if err != nil || string(got) != want {
			t.Fatalf("streamed %q, want %q, err=%v", got, want, err)
		}
	}
}
