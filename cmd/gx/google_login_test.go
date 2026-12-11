package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gx/internal/gateway"
)

func enableGoogleExperiment(t *testing.T, dir string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "settings.json"), []byte(`{"experimental":{"google":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestGoogleLoginWithoutDesktopClient(t *testing.T) {
	dir := t.TempDir()
	enableGoogleExperiment(t, dir)
	handled, err := gatewayLogin([]string{"login", "google"}, dir, nil)
	if !handled || err == nil || !strings.Contains(err.Error(), "this build has no Google client secret") || !strings.Contains(err.Error(), "gx login google --api-key") {
		t.Fatalf("handled=%v error=%v", handled, err)
	}
}

func TestGoogleDisconnectCLI(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	enableGoogleExperiment(t, dir)
	for _, tc := range []struct {
		args    []string
		success bool
		message string
	}{
		{[]string{"google", "--disconnect"}, true, "No Google Account session found."},
		{[]string{"--disconnect", "GOOGLE", "--disconnect"}, true, "No Google Account session found."},
		{[]string{"CODEX"}, true, "No Codex login session found."},
		{[]string{"ai-gateway"}, true, "No Vercel login session found."},
		{[]string{"--disconnect", "google"}, true, "No Google Account session found."},
		{[]string{"codex", "--disconnect"}, false, "--disconnect works only with google"},
	} {
		args := append([]string{"-test.run=^TestAskProcess$", "--", "logout"}, tc.args...)
		cmd := exec.Command(os.Args[0], args...)
		cmd.Env = append(os.Environ(), "GX_HOME="+dir, "GX_ASK_CHILD=1", "GX_DISABLE_KEYCHAIN=1")
		data, err := cmd.CombinedOutput()
		if (err == nil) != tc.success || !strings.Contains(string(data), tc.message) {
			t.Fatalf("logout %v: %s %v", tc.args, data, err)
		}
	}
}

func TestAccountCommandsDetachedTerminal(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses Linux detached PTY semantics")
	}
	const fixture = `import os, pty, subprocess, sys
for args in (["login", "google"], ["teams"], ["login", "vercel", "--api-key"], ["login", "google", "--api-key"]):
    master, slave = pty.openpty()
    os.close(master)
    try:
        p = subprocess.run([sys.argv[1], "-test.run=^TestAskProcess$", "--", *args],
                           stdin=slave, capture_output=True, timeout=5)
    finally:
        os.close(slave)
    if p.returncode != 129 or p.stdout or p.stderr:
        sys.exit(f"{args}: exit={p.returncode} stdout={p.stdout!r} stderr={p.stderr!r}")
`
	cmd := exec.Command("python3", "-c", fixture, os.Args[0])
	dir := t.TempDir()
	enableGoogleExperiment(t, dir)
	cmd.Env = append(os.Environ(), "GX_HOME="+dir, "GX_ASK_CHILD=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, output)
	}
}

func TestMaskedKeyLimit(t *testing.T) {
	for _, size := range []int{gateway.MaxKeyBytes - 1, gateway.MaxKeyBytes} {
		payload := strings.Repeat("k", size)
		key, err := readMaskedKey(strings.NewReader(payload+"\r"), io.Discard)
		if size == gateway.MaxKeyBytes {
			if err == nil || key != nil {
				t.Fatal("accepted a key at the masked-input limit")
			}
		} else if err != nil || string(key) != payload {
			t.Fatalf("could not submit a key below the masked-input limit: %v", err)
		}
	}
}

func TestDisabledGoogleAccountCommands(t *testing.T) {
	dir := t.TempDir()
	keyFile := filepath.Join(dir, "gemini-api-key")
	if err := os.WriteFile(keyFile, []byte("keep-fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"login", "google"}, {"login", "google", "--api-key"}, {"logout", "google"}, {"logout", "GOOGLE", "--disconnect"}} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_HOME="+dir, "GX_ASK_CHILD=1", "GX_DISABLE_KEYCHAIN=1")
		raw, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != 2 || !strings.HasPrefix(string(raw), "usage: gx "+args[0]+" ") {
			t.Fatalf("%v: %v %s", args, err, raw)
		}
	}
	if raw, err := os.ReadFile(keyFile); err != nil || string(raw) != "keep-fixture" {
		t.Fatal("disabled logout changed saved key")
	}
}
