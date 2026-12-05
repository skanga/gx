package workspace

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// AT_CLKTCK supplies the units used by /proc/PID/stat, independently of
// the kernel scheduler frequency.
var linuxCPUTick = sync.OnceValue(func() time.Duration {
	data, _ := os.ReadFile("/proc/self/auxv")
	word := strconv.IntSize / 8
	for len(data) >= 2*word {
		readWord := func(b []byte) uint64 {
			if word == 4 {
				return uint64(binary.NativeEndian.Uint32(b))
			}
			return binary.NativeEndian.Uint64(b)
		}
		if readWord(data) == 17 {
			if hz := readWord(data[word:]); hz > 0 && hz <= 1e9 {
				return time.Second / time.Duration(hz)
			}
		}
		data = data[2*word:]
	}
	return 10 * time.Millisecond
})

// Sample the command and its descendants. A child may exit between reads.
// Linux exposes CPU counters in USER_HZ ticks and physical writes in bytes.
func processActivity(root int) (shellActivity, bool) {
	var total shellActivity
	pending := []int{root}
	seen := map[int]bool{}
	readRoot := false
	for len(pending) > 0 {
		pid := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		if seen[pid] {
			continue
		}
		seen[pid] = true
		dir := "/proc/" + strconv.Itoa(pid)
		stat, err := os.ReadFile(dir + "/stat")
		if err != nil {
			continue
		}
		// comm may contain spaces or closing parentheses.
		end := strings.LastIndexByte(string(stat), ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(stat[end+1:]))
		if len(fields) < 15 {
			continue
		}
		if pid == root {
			readRoot = true
		}
		for _, value := range fields[11:15] {
			ticks, _ := strconv.ParseUint(value, 10, 64)
			total.cpu += time.Duration(ticks) * linuxCPUTick()
		}
		data, _ := os.ReadFile(dir + "/io")
		for _, line := range strings.Split(string(data), "\n") {
			if value, ok := strings.CutPrefix(line, "write_bytes:"); ok {
				n, _ := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
				total.writes += n
				break
			}
		}
		tasks, _ := os.ReadDir(dir + "/task")
		for _, task := range tasks {
			children, _ := os.ReadFile(filepath.Join(dir, "task", task.Name(), "children"))
			for _, child := range strings.Fields(string(children)) {
				if n, err := strconv.Atoi(child); err == nil && n > 0 {
					pending = append(pending, n)
				}
			}
		}
	}
	return total, readRoot
}
