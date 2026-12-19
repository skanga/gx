package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/testutil"
)

func TestRecordPromptInLaunchDirectory(t *testing.T) {
	repo, home := testutil.Workspace(t), t.TempDir()
	subdir := filepath.Join(repo, "src")
	for _, path := range []string{subdir, filepath.Join(repo, ".git")} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{repo, subdir} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=chat", "GX_MODEL=test", "GX_BASE_URL=http://fixture")
		cmd.Stdin = strings.NewReader("/version\n/quit\n")
		if raw, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
	}
	raw, err := os.ReadFile(filepath.Join(home, "history.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		var row struct {
			Workspace string `json:"workspace_root"`
			Text      string `json:"text"`
		}
		if err := json.Unmarshal(line, &row); err != nil {
			t.Fatal(err)
		}
		rows = append(rows, row.Workspace+" "+row.Text)
	}
	want := []string{repo + " /version", repo + " /quit", subdir + " /version", subdir + " /quit"}
	if strings.Join(rows, "\n") != strings.Join(want, "\n") {
		t.Fatal(rows)
	}
}
