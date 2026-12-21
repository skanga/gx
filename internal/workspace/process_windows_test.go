package workspace

import (
	"bytes"
	"context"
	"fmt"
	"golang.org/x/sys/windows"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

func TestWindowsProviderGracefulStop(t *testing.T) {
	switch os.Getenv("GX_TEST_CONSOLE_STOP") {
	case "provider":
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := os.WriteFile("provider-ready", nil, 0600); err != nil {
			t.Fatal(err)
		}
		select {
		case <-ctx.Done():
			fmt.Println("provider acknowledged the interrupt")
		case <-time.After(15 * time.Second):
			t.Fatal("provider did not receive a control event")
		}
	case "host":
		dir := t.TempDir()
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(ctx, exe, "-test.run=^TestWindowsProviderGracefulStop$")
		cmd.Env = append(os.Environ(), "GX_TEST_CONSOLE_STOP=provider")
		var out bytes.Buffer
		cmd.Stdout, cmd.Stderr, cmd.Dir = &out, &out, dir
		configureProcess(cmd)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		defer func() {
			cancel()
			if cmd.ProcessState == nil {
				cmd.Wait()
			}
		}()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if _, err := os.Stat(filepath.Join(dir, "provider-ready")); err == nil {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("provider did not start")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := terminateShell(cmd.Process); err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil || !bytes.Contains(out.Bytes(), []byte("provider acknowledged the interrupt")) {
			t.Fatalf("provider exit: %v, output: %s", err, &out)
		}
	default:
		privateConsoleTest(t, "GX_TEST_CONSOLE_STOP=host")
	}
}

func privateConsoleTest(t *testing.T, env string) {
	t.Helper()
	// Hosted runners redirect standard handles. The provider and the host
	// still need a shared console to exchange Windows control events.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), env)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_CONSOLE, HideWindow: true}
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("console host: %v: %s", err, b)
	}
}

func TestWindowsSandboxStop(t *testing.T) {
	if os.Getenv("GX_TEST_SANDBOX_CONSOLE") != "host" {
		privateConsoleTest(t, "GX_TEST_SANDBOX_CONSOLE=host")
		return
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	provider := []string{exe, "-test.run=^TestWindowsSandboxProvider$"}
	checkForegroundSandboxInterrupt(t, append(provider, "acknowledged"))
	checkSandboxStopEscalation(t, append(provider, "stopping"))
}

func TestWindowsSandboxProvider(t *testing.T) {
	if os.Getenv("GX_TEST_SANDBOX_CONSOLE") != "host" {
		return
	}
	marker := os.Args[2]
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := os.WriteFile("ready", nil, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case <-ctx.Done():
	case <-time.After(15 * time.Second):
		t.Fatal("provider missed its break event")
	}
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if marker == "stopping" {
		time.Sleep(15 * time.Second)
		t.Fatal("provider survived force stop")
	}
}
