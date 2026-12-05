package workspace

import (
	"fmt"
	"os"
	"strconv"
	"time"
)

type shellActivity struct {
	cpu    time.Duration
	writes uint64
}

func quietLimit() time.Duration {
	const normal = 2 * time.Minute
	ms, err := strconv.ParseUint(os.Getenv("GX_TEST_SHELL_QUIET_NOTICE_MS"), 10, 32)
	if err != nil || ms < 100 || ms > uint64(normal.Milliseconds()) {
		return normal
	}
	return time.Duration(ms) * time.Millisecond
}

func quietNotice(elapsed time.Duration, previous, current shellActivity) string {
	n, unit := int64(elapsed/time.Second), "s"
	if elapsed >= time.Minute {
		n, unit = int64(elapsed/time.Minute), "min"
	}
	cpu := current.cpu-previous.cpu >= 10*time.Millisecond
	write := current.writes > previous.writes
	var detail string
	switch {
	case cpu && write:
		detail = "using CPU and writing files"
	case cpu:
		detail = "using CPU"
	case write:
		detail = "writing files"
	default:
		return fmt.Sprintf("No output for %d %s. Check whether this command is still working or has hung. A server or watcher can stay quiet while it works.", n, unit)
	}
	return fmt.Sprintf("No output for %d %s, still active (%s).", n, unit, detail)
}

// After a burst of output, establish a fresh activity baseline halfway
// through the quiet interval. One timer follows the burst, even for chatty jobs.
func (j *shellJob) noteOutput(now time.Time) {
	j.lastOutput = now
	if !j.tty && j.quietLimit > 0 && j.baselineTimer == nil {
		j.baselineTimer = time.AfterFunc(j.quietLimit/2, j.refreshBaseline)
	}
}
func (j *shellJob) refreshBaseline() {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.baselineTimer == nil {
		return
	}
	if remaining := time.Until(j.lastOutput.Add(j.quietLimit / 2)); remaining > 0 {
		j.baselineTimer.Reset(remaining)
		return
	}
	j.baselineTimer = nil
	if j.sampledAt.Before(j.lastOutput) {
		j.sampleActivity()
	}
}
func (j *shellJob) sampleActivity() shellActivity {
	previous := j.activity
	select {
	case <-j.started:
		if current, ok := processActivity(j.process.Pid); ok {
			j.activity = current
		}
	default:
	}
	j.sampledAt = time.Now()
	return previous
}
