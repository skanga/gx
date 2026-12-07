package upgrade

import (
	"context"
	"time"
)

// Background checks for newer releases until the interactive host exits. Local
// development binaries have no release version to compare with the published one.
func Background(current Build, channel string) (<-chan string, func()) {
	if _, released := versionParts(current.Version); !released {
		return nil, func() {}
	}
	u, err := installedUpdater()
	if err != nil {
		return nil, func() {}
	}
	return startChecks(current, channel, 10*time.Second, 30*time.Minute, u.run)
}

func startChecks(current Build, channel string, delay, interval time.Duration, execute func(context.Context, Build, string) (Result, error)) (<-chan string, func()) {
	ctx, cancel := context.WithCancel(context.Background())
	ready := make(chan string, 1)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		defer close(ready)
		timer := time.NewTimer(delay)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
				result, err := execute(ctx, current, channel)
				if err == nil && result.Changed {
					current = result.Latest
					label := "v" + current.Version
					if current.Channel == "dev" {
						label = "dev " + current.Revision[:min(len(current.Revision), 12)]
					}
					select {
					case ready <- label:
					case <-ctx.Done():
						return
					}
				}
				timer.Reset(interval)
			}
		}
	}()
	return ready, func() { cancel(); <-stopped }
}
