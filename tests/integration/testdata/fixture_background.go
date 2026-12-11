package upgrade

import (
	"os"
	"time"
)

// The PTY harness replaces the executable before signalling that it is ready.
func Background(Build, string) (<-chan string, func()) {
	ready := make(chan string, 1)
	stop := make(chan struct{})
	go func() {
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				if _, err := os.Stat(os.Getenv("GX_FIXTURE_READY_FILE")); err == nil {
					ready <- "v2.0.0"
					return
				}
			}
		}
	}()
	return ready, func() { close(stop) }
}
