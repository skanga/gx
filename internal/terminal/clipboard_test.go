//go:build !windows

package terminal

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalClipboardImage(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	for _, k := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		t.Setenv(k, "")
	}
	const pixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a4oYAAAAASUVORK5CYII="
	data, err := base64.StdEncoding.DecodeString(pixel)
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join(dir, "pixel")
	t.Setenv("GX_TEST_IMAGE", source)
	if err := os.WriteFile(source, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "osascript"), []byte("#!/bin/sh\ncp \"$GX_TEST_IMAGE\" \"$3\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	got := readLocalClipboard(context.Background(), "darwin", false)
	if got.image == nil || got.image.Name != "clipboard.png" || got.image.MediaType != "image/png" || got.image.Base64 != pixel {
		t.Fatal(got.notice)
	}
	t.Setenv("SSH_CONNECTION", "remote")
	got = readLocalClipboard(context.Background(), "darwin", false)
	if got.image != nil || got.notice == "" {
		t.Fatal("remote session accessed native clipboard")
	}
}

func TestTraceFileClipboard(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	path := filepath.Join(dir, "trace with a ' quote.jsonl")
	t.Setenv("GX_TEST_TRACE", path)
	helper := filepath.Join(dir, "osascript")
	const stub = `#!/bin/sh
[ "$#" = 5 ] && [ "$1" = "-l" ] && [ "$2" = "JavaScript" ] && [ "$3" = "-e" ] && [ "$5" = "$GX_TEST_TRACE" ] || exit 1
case "$4" in *public.file-url*NSFilenamesPboardType*) ;; *) exit 1 ;; esac
exit "$GX_TEST_COPY_STATUS"
`
	if err := os.WriteFile(helper, []byte(stub), 0700); err != nil {
		t.Fatal(err)
	}
	const review = ". Review and redact it before sharing."
	for _, tc := range []struct{ platform, status, want string }{
		{"darwin", "0", "Trace copied to clipboard" + review},
		{"darwin", "1", "Clipboard copy failed. Trace saved at " + path + review},
		{"linux", "0", "Trace saved at " + path + review},
	} {
		t.Setenv("GX_TEST_COPY_STATUS", tc.status)
		if got := traceNotice(context.Background(), tc.platform, path); got != tc.want {
			t.Errorf("traceNotice = %q, want %q", got, tc.want)
		}
	}
}
