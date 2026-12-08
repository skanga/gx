package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestGoogleLoginWithoutDesktopClient(t *testing.T) {
	handled, err := gatewayLogin([]string{"login", "google"}, nil)
	if !handled || err == nil || !strings.Contains(err.Error(), "this build has no Google client secret") || !strings.Contains(err.Error(), "gx login google --api-key") {
		t.Fatalf("handled=%v error=%v", handled, err)
	}
}

func TestGoogleDisconnectCLI(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args    []string
		success bool
		message string
	}{
		{[]string{"google", "--disconnect"}, true, "No Google Account session found."},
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
