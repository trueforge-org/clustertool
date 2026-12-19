package helper

import (
	"time"

	"github.com/rs/zerolog/log"
)

// StartProgress reports elapsed time while a blocking operation runs.
// Call the returned function before reporting completion or failure.
func StartProgress(message string) func() {
	start := time.Now()
	ticker := time.NewTicker(10 * time.Second)
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				log.Info().Msgf("%s (%s elapsed)", message, time.Since(start).Truncate(time.Second))
			}
		}
	}()
	return func() {
		close(stop)
		<-done
	}
}
