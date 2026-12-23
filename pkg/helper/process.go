package helper

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"os/exec"
	"time"

	"github.com/rs/zerolog/log"
)

// RunCommandWithTimeout follows Forgetool's RunCommand, with a deadline and
// separate, unfiltered stdout and stderr results for callers to interpret.
func RunCommandWithTimeout(args []string, silent bool) (stdout string, stderr string, err error) {
	if len(args) == 0 {
		return "", "", fmt.Errorf("empty command")
	}
	log.Trace().Msg("Command slice structure:")
	for i, arg := range args {
		log.Trace().Msgf("Index: %d, Value: %s\n", i, arg)
	}
	timeout := 30 * time.Second
	if !silent {
		timeout = 35 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, args[0], args[1:]...)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdoutBuf, &stderrBuf
	if !silent {
		cmd.Stdout = io.MultiWriter(&stdoutBuf, os.Stdout)
		cmd.Stderr = io.MultiWriter(&stderrBuf, os.Stderr)
	}
	err = cmd.Run()
	if ctx.Err() != nil {
		err = fmt.Errorf("command timed out after %s: %w", timeout, ctx.Err())
	}
	return stdoutBuf.String(), stderrBuf.String(), err
}
