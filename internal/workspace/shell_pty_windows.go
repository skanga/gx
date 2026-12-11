package workspace

import (
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const supportsShellProfiles = false

var supportsShellTTY = windows.NewLazySystemDLL("kernel32.dll").NewProc("CreatePseudoConsole").Find() == nil

func configureCaptureSession(*exec.Cmd) {}
func endCaptureSession(cmd *exec.Cmd)   { cmd.Process.Kill() }

// The process inherits the pseudoconsole and job membership at creation. Closing
// the job also ends descendants that detached from the console.
func startConsoleCommand(cmd *exec.Cmd, console, group windows.Handle) (*os.Process, error) {
	attrs, err := windows.NewProcThreadAttributeList(2)
	if err != nil {
		return nil, err
	}
	defer attrs.Delete()
	// The API takes the HPCON value itself, whereas JOB_LIST takes an array.
	if err := attrs.Update(windows.PROC_THREAD_ATTRIBUTE_PSEUDOCONSOLE, *(*unsafe.Pointer)(unsafe.Pointer(&console)), unsafe.Sizeof(console)); err != nil {
		return nil, err
	}
	const procThreadAttributeJobList = 0x0002000d
	if err := attrs.Update(procThreadAttributeJobList, unsafe.Pointer(&group), unsafe.Sizeof(group)); err != nil {
		return nil, err
	}
	si := windows.StartupInfoEx{ProcThreadAttributeList: attrs.List()}
	si.Cb = uint32(unsafe.Sizeof(si))
	// Explicit null handles let the console supply stdin, stdout, and stderr
	// even when gx itself was launched with redirected standard streams.
	si.Flags = windows.STARTF_USESTDHANDLES
	app, err := windows.UTF16PtrFromString(cmd.Path)
	if err != nil {
		return nil, err
	}
	dir, err := windows.UTF16PtrFromString(cmd.Dir)
	if err != nil {
		return nil, err
	}
	line, err := windows.UTF16PtrFromString(cmd.SysProcAttr.CmdLine)
	if err != nil {
		return nil, err
	}
	env := cmd.Environ()
	sort.Slice(env, func(i, j int) bool { return strings.ToUpper(env[i]) < strings.ToUpper(env[j]) })
	var block []uint16
	for _, v := range env {
		entry, err := windows.UTF16FromString(v)
		if err != nil {
			return nil, err
		}
		block = append(block, entry...)
	}
	block = append(block, 0)
	var pi windows.ProcessInformation
	err = windows.CreateProcess(app, line, nil, nil, false, windows.EXTENDED_STARTUPINFO_PRESENT|windows.CREATE_UNICODE_ENVIRONMENT, &block[0], dir, &si.StartupInfo, &pi)
	if err != nil {
		return nil, err
	}
	defer windows.CloseHandle(pi.Thread)
	defer windows.CloseHandle(pi.Process)
	return os.FindProcess(int(pi.ProcessId))
}

// Enter is CR in the virtual terminal input stream. Accept the newline the
// shell tool documents while preserving the byte count returned to the caller.
type consoleInput struct{ net.Conn }

func (input consoleInput) Write(p []byte) (int, error) {
	if bytes.IndexByte(p, '\n') < 0 {
		return input.Conn.Write(p)
	}
	data := bytes.Clone(p)
	for i, b := range data {
		if b == '\n' && (i == 0 || p[i-1] != '\r') {
			data[i] = '\r'
		}
	}
	return input.Conn.Write(data)
}

func runShellTTY(cmd *exec.Cmd, job *shellJob) error {
	in, write, err := os.Pipe()
	if err != nil {
		return err
	}
	defer in.Close()
	defer write.Close()
	read, out, err := os.Pipe()
	if err != nil {
		return err
	}
	defer read.Close()
	defer out.Close()
	var console windows.Handle
	if err := windows.CreatePseudoConsole(windows.Coord{X: 80, Y: 24}, windows.Handle(in.Fd()), windows.Handle(out.Fd()), 0, &console); err != nil {
		return err
	}

	drained := make(chan error, 1)
	go func() { _, err := io.Copy(job, read); drained <- err }()
	finishOutput := sync.OnceValue(func() error {
		out.Close()
		windows.ClosePseudoConsole(console)
		return <-drained
	})
	defer finishOutput()
	group, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return err
	}
	closeGroup := sync.OnceFunc(func() { windows.CloseHandle(group) })
	defer closeGroup()
	var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err := windows.SetInformationJobObject(group, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits))); err != nil {
		return err
	}
	if err := job.ctx.Err(); err != nil {
		return err
	}
	proc, err := startConsoleCommand(cmd, console, group)
	if err != nil {
		return err
	}
	in.Close()
	out.Close()
	// The console uses synchronous pipes. A bounded relay gives the tool a
	// deadline-aware input writer even if a program stops reading the console.
	input, relay := net.Pipe()
	defer input.Close()
	fed := make(chan struct{})
	go func() { defer close(fed); defer relay.Close(); _, _ = io.Copy(write, relay) }()
	job.mu.Lock()
	job.process, job.input = proc, consoleInput{input}
	close(job.started)
	job.mu.Unlock()
	stop := context.AfterFunc(job.ctx, closeGroup)
	cmd.ProcessState, err = proc.Wait()
	stop()
	closeGroup()
	readErr := finishOutput()
	input.Close()
	<-fed
	if err != nil {
		return err
	}
	if !cmd.ProcessState.Success() {
		return &exec.ExitError{ProcessState: cmd.ProcessState}
	}
	return readErr
}
