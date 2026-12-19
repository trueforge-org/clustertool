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
	var output bytes.Buffer
	original := log.Logger
	log.Logger = zerolog.New(&output)
	t.Cleanup(func() { log.Logger = original })

	synctest.Test(t, func(t *testing.T) {
		stop := StartProgress("Waiting for chart")
		time.Sleep(9 * time.Second)
		synctest.Wait()
		if output.Len() != 0 {
			t.Fatal("short operations should not print an extra progress line")
		}
		time.Sleep(12 * time.Second)
		stop()
		time.Sleep(20 * time.Second)
		got := output.String()
		if strings.Count(got, "Waiting for chart") != 2 || !strings.Contains(got, "10s elapsed") || !strings.Contains(got, "20s elapsed") {
			t.Fatal(got)
		}
	})
}
