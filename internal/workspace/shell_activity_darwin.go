package workspace

import (
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// kern.proc.all provides a single process-tree snapshot.
func processActivity(root int) (shellActivity, bool) {
	procs, err := unix.SysctlKinfoProcSlice("kern.proc.all")
	if err != nil {
		return shellActivity{}, false
	}
	children := map[int][]int{}
	var found bool
	for _, p := range procs {
		id, parent := int(p.Proc.P_pid), int(p.Eproc.Ppid)
		if id == 0 {
			continue
		}
		children[parent] = append(children[parent], id)
		if id == root {
			found = true
		}
	}
	if !found {
		return shellActivity{}, false
	}
	var total shellActivity
	pending := []int{root}
	for len(pending) > 0 {
		id := pending[len(pending)-1]
		pending = pending[:len(pending)-1]
		sample := darwinActivity(id)
		total.cpu += sample.cpu
		total.writes += sample.writes
		pending = append(pending, children[id]...)
		delete(children, id)
	}
	return total, true
}

// rusage_info_v2 layout from Darwin's sys/resource.h. The unused counters
// retain their ABI positions. proc_info accepts this buffer on both supported
// Darwin architectures and keeps the distributed binary independent of cgo.
type darwinRusageV2 struct {
	UUID                   [16]byte
	User, System           uint64
	_                      [8]uint64
	ChildUser, ChildSystem uint64
	_                      [5]uint64
	Written                uint64
}

var darwinTickFrequency = sync.OnceValue(func() uint64 {
	if hz, err := unix.SysctlUint64("hw.tbfrequency"); err == nil {
		return hz
	}
	hz, _ := unix.SysctlUint32("hw.tbfrequency")
	return uint64(hz)
})

func darwinActivity(pid int) shellActivity {
	const pidRusage = 9
	const version2 = 2
	var ru darwinRusageV2
	_, _, errno := syscall.Syscall6(unix.SYS_PROC_INFO, pidRusage, uintptr(pid), version2, 0, uintptr(unsafe.Pointer(&ru)), 0)
	if errno != 0 {
		ru = darwinRusageV2{}
	}
	// PROC_PIDTASKINFO includes CPU used by threads which are still running.
	var task struct {
		_            [2]uint64
		User, System uint64
		_            [2]uint64
		_            [12]int32
	}
	const pidInfo = 2
	const taskInfo = 4
	n, _, err := syscall.Syscall6(unix.SYS_PROC_INFO, pidInfo, uintptr(pid), taskInfo, 0, uintptr(unsafe.Pointer(&task)), unsafe.Sizeof(task))
	own := ru.User + ru.System
	if err == 0 && n == unsafe.Sizeof(task) {
		own = task.User + task.System
	}
	ticks := own + ru.ChildUser + ru.ChildSystem
	result := shellActivity{writes: ru.Written}
	if hz := darwinTickFrequency(); hz > 0 {
		result.cpu = time.Duration(ticks/hz)*time.Second + time.Duration(ticks%hz*uint64(time.Second)/hz)
	}
	return result
}
