package nodestatus

import (
	"fmt"
	"path"
	"regexp"
	"strings"
	"sync"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
	"github.com/trueforge-org/clustertool/embed"
	"github.com/trueforge-org/clustertool/pkg/helper"
)

var runCommand = helper.RunCommandWithTimeout

func baseStatusCMD(node string) []string {
	argsslice := [...]string{embed.GetTalosExec(), "--talosconfig=" + path.Join(helper.ClusterPath, "/talos/generated/talosconfig"), "-n", node, "-e", node, "get", "machinestatus"}

	log.Debug().Strs("command", argsslice[:]).Msg("Constructed base command for machine status")
	return argsslice[:]
}

// These observations only select log levels for this CLI invocation.
// Every check still queries Talos, including repeated checks on the same node.
var lastStageLog, lastReadinessLog, lastVersionWarning sync.Map

var versionWarning = regexp.MustCompile(`^WARNING: (?:(\S+): )?server version (\S+ is older than client version \S+)$`)

// LogTalosWarnings keeps repeated version warnings from successful node checks at DEBUG.
func LogTalosWarnings(node, stderr string) {
	var other strings.Builder
	logOther := func() {
		if msg := strings.TrimSpace(other.String()); msg != "" {
			log.Warn().Str("node", node).Msg(msg)
		}
		other.Reset()
	}
	for line := range strings.Lines(stderr) {
		match := versionWarning.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil {
			other.WriteString(line)
			continue
		}
		logOther()

		// Some checks use the node name, while talosctl reports its address.
		address := match[1]
		if address == "" {
			address = node
		}
		previous, _ := lastVersionWarning.Swap(address, match[2])
		level := zerolog.WarnLevel
		if previous == match[2] {
			level = zerolog.DebugLevel
		}
		log.WithLevel(level).Str("node", address).Msg("Server version " + match[2])
	}
	logOther()
}

func nodeLog(node string, repeated bool) *zerolog.Event {
	if repeated {
		return log.Debug().Str("node", node)
	}
	return log.Info().Str("node", node)
}

func logStage(node, stage string) {
	previous, _ := lastStageLog.Swap(node, stage)
	if previous != nil && previous != stage {
		// Report readiness again after a stage change, but keep the poll itself at DEBUG.
		if _, checked := lastReadinessLog.Load(node); checked {
			lastReadinessLog.Store(node, nil)
		}
	}
	event := nodeLog(node, previous == stage).Str("status", stage)
	if stage == "maintenance" {
		event.Msg("Node is in maintenance mode")
	} else {
		event.Msg("Node status retrieved successfully")
	}
}

func CheckStatus(node string) (string, error) {
	_, checked := lastStageLog.LoadOrStore(node, nil)
	nodeLog(node, checked).Msg("Checking node status")

	argsslice := append(baseStatusCMD(node), "-o", "jsonpath={.spec.stage}")
	out, stderr, err := runCommand(argsslice, true)
	if err != nil {
		log.Debug().Err(err).Str("stderr", stderr).Msg("Error running command, checking for certificate issue")
		if strings.Contains(stderr, "certificate signed by unknown authority") {
			log.Debug().Msg("Certificate signed by unknown authority; retrying with insecure flag")
			argsslice = append(baseStatusCMD(node), "-o", "jsonpath={.spec.stage}", "--insecure")
			out2, stderr2, err2 := runCommand(argsslice, true)
			if err2 != nil {
				return "ERROR", fmt.Errorf("node %s status: %w: %s", node, err2, strings.TrimSpace(stderr2))
			}
			LogTalosWarnings(node, stderr2)
			if strings.TrimSpace(out2) != "maintenance" {
				return "ERROR", fmt.Errorf("node %s reported %q; refusing insecure access outside maintenance", node, strings.TrimSpace(out2))
			}
			logStage(node, "maintenance")
			return "maintenance", nil
		} else {
			return "ERROR", fmt.Errorf("node %s status: %w: %s", node, err, strings.TrimSpace(stderr))
		}
	}
	LogTalosWarnings(node, stderr)
	stage := strings.TrimSpace(out)
	logStage(node, stage)
	return stage, nil
}

// CheckReadyStatus reports transitions even when called from a silent health check.
func CheckReadyStatus(node string, _ bool) (string, error) {
	_, checked := lastReadinessLog.LoadOrStore(node, nil)
	nodeLog(node, checked).Msg("Checking node readiness status")

	argsslice := append(baseStatusCMD(node), "-o", "jsonpath={.spec.status.ready}")
	out, stderr, err := runCommand(argsslice, true)

	if err != nil {
		return "ERROR", fmt.Errorf("node %s readiness: %w: %s", node, err, strings.TrimSpace(stderr))
	}
	LogTalosWarnings(node, stderr)
	ready := strings.TrimSpace(out)
	previous, _ := lastReadinessLog.Swap(node, ready)
	event := nodeLog(node, previous == ready)
	if ready == "true" {
		event.Msg("Node is ready")
	} else {
		event.Msg("Node is not ready")
		return ready, fmt.Errorf("node %s is not ready", node)
	}
	return ready, nil
}
