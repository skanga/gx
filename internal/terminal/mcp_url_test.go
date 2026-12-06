package terminal

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"gx/internal/mcp"
)

func TestBrowserRetriesEndInCancellation(t *testing.T) {
	dir := t.TempDir()
	log := filepath.Join(dir, "attempts")
	for _, launcher := range []string{"xdg-open", "open"} {
		if err := os.WriteFile(filepath.Join(dir, launcher), []byte("#!/bin/sh\nprintf 'attempt\\n' >> \"$GX_OPEN_LOG\"\nexit 1\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir)
	t.Setenv("GX_OPEN_LOG", log)
	var out strings.Builder
	confirm := LineFormConfirmation(bufio.NewReader(strings.NewReader("1\n2\n2\n2\n")), &out, func() {})
	form := mcp.Form{Browser: &mcp.BrowserRequest{URL: "https://exämple.test/private", Host: "exämple.test"}}
	answer, err := confirm(context.Background(), "fixture", form)
	if err != nil || answer.Action != "cancel" || answer.Content != nil {
		t.Fatalf("after retries: %+v, %v", answer, err)
	}
	if !strings.Contains(out.String(), "non-ASCII") || strings.Count(out.String(), "Retry browser") != 3 {
		t.Errorf("prompts: %s", out.String())
	}
	if runtime.GOOS == "linux" || runtime.GOOS == "darwin" {
		raw, err := os.ReadFile(log)
		if err != nil || strings.Count(string(raw), "attempt") != 4 {
			t.Errorf("launches: %q, %v", raw, err)
		}
	}
}
