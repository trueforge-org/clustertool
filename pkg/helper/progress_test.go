package helper

import (
	"bytes"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/rs/zerolog"
	"github.com/rs/zerolog/log"
)

func TestProgressStopsOnCompletion(t *testing.T) {
	original := log.Logger
	t.Cleanup(func() { log.Logger = original })

	t.Run("short operation", func(t *testing.T) {
		var output bytes.Buffer
		log.Logger = zerolog.New(&output)

		synctest.Test(t, func(t *testing.T) {
			stop := StartProgress("Waiting for chart")
			time.Sleep(9 * time.Second)
			stop()
		})

		if output.Len() != 0 {
			t.Fatal("short operations should not print an extra progress line")
		}
	})

	t.Run("long operation", func(t *testing.T) {
		var output bytes.Buffer
		log.Logger = zerolog.New(&output)

		synctest.Test(t, func(t *testing.T) {
			stop := StartProgress("Waiting for chart")
			time.Sleep(21 * time.Second)
			stop()
			time.Sleep(20 * time.Second)
		})

		got := output.String()
		if strings.Count(got, "Waiting for chart") != 2 || !strings.Contains(got, "10s elapsed") || !strings.Contains(got, "20s elapsed") {
			t.Fatal(got)
		}
	})
}
