package main

import (
	"fmt"
	"os"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"

	"github.com/go-logr/zerologr"
	"github.com/trueforge-org/clustertool/cmd"
	"github.com/trueforge-org/clustertool/embed"
	"github.com/trueforge-org/clustertool/pkg/helper"
	fthelper "github.com/trueforge-org/forgetool/v4/pkg/helper"
	k8slog "sigs.k8s.io/controller-runtime/pkg/log"
)

var Version = "dev"
var noColor = false

func main() {
	// Configure zerolog
	zerolog.DurationFieldUnit = time.Second

	var zerologLevel zerolog.Level

	// Switch-case for setting the global log level
	switch os.Getenv("LOGLEVEL") {
	case "trace":
		zerologLevel = zerolog.TraceLevel
	case "debug":
		zerologLevel = zerolog.DebugLevel
	case "warn":
		zerologLevel = zerolog.WarnLevel
	case "error":
		zerologLevel = zerolog.ErrorLevel
	case "fatal":
		zerologLevel = zerolog.FatalLevel
	case "panic":
		zerologLevel = zerolog.PanicLevel
	case "info":
		zerologLevel = zerolog.InfoLevel
	default:
		zerologLevel = zerolog.InfoLevel
	}

	if os.Getenv("DEBUG") != "" {
		noColor = true
	}

	// Set zerolog level
	zerolog.SetGlobalLevel(zerologLevel)

	// Configure console output
	consoleWriter := zerolog.ConsoleWriter{
		Out:        os.Stdout,
		TimeFormat: time.RFC3339,
		NoColor:    noColor,
	}
	log.Logger = log.Output(consoleWriter)

	// Configure Kubernetes logging
	consoleWriter.Out = os.Stderr
	zlogger := zerolog.New(consoleWriter).With().Timestamp().Logger()
	k8slog.SetLogger(zerologr.New(&zlogger))

	fmt.Printf("\n%s\n", helper.Logo)
	fmt.Printf("---\nClusterTool Version: %s\n---\n", Version)

	embed.AllToCache()

	fthelper.CheckSystemTime()
	fthelper.CheckReqDomains()

	err := cmd.Execute()
	if err != nil {
		log.Fatal().Err(err).Msg("Failed to execute command")
	}
}
