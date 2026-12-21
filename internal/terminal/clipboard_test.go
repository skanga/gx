//go:build !windows

package terminal

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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

func TestCopyReplyRequiresCompleteDelivery(t *testing.T) {
	dir := t.TempDir()
	name := "xclip"
	if runtime.GOOS == "darwin" {
		name = "pbcopy"
	} else if runtime.GOOS != "linux" {
		t.Skip("no native text clipboard")
	}
	t.Setenv("PATH", dir)
	dest := filepath.Join(dir, "copied")
	t.Setenv("GX_TEST_DEST", dest)
	var output bytes.Buffer
	term := Terminal{Out: &output}
	text := strings.Repeat("exact reply bytes\r\n", 65536)
	for _, tc := range []struct{ helper, want string }{
		{"exit 0", "Failed to copy to clipboard."},
		{`exec /bin/cat > "$GX_TEST_DEST"`, "Copied to clipboard."},
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+tc.helper+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		output.Reset()
		term.copyReply("all", []string{text})
		if got := strings.TrimSpace(output.String()); got != tc.want {
			t.Errorf("notice %q, want %q", got, tc.want)
		}
	}
	got, err := os.ReadFile(dest)
	if err != nil || string(got) != text {
		t.Errorf("clipboard delivered %d of %d bytes: %v", len(got), len(text), err)
	}
}

func TestClipboardReadFailures(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, name := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		t.Setenv(name, "")
	}
	for _, tc := range []struct{ script, want string }{
		{"printf text; printf '%01025d' 0 >&2", "couldn't read the clipboard text"},
		{"exec /bin/sleep 5", "couldn't read the clipboard: it took too long"},
		{"printf partial; /bin/sleep 1 2>/dev/null & exit 0", "couldn't read the clipboard: it took too long"},
	} {
		if err := os.WriteFile(filepath.Join(dir, "xclip"), []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
		result := readLocalClipboard(ctx, "linux", false)
		cancel()
		if result.notice != tc.want || result.text != "" {
			t.Errorf("text=%q notice=%q, want %q", result.text, result.notice, tc.want)
		}
	}
}

func TestClipboardTextSizeLimits(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", dir)
	for _, k := range []string{"SSH_CONNECTION", "SSH_CLIENT", "SSH_TTY"} {
		t.Setenv(k, "")
	}
	data := filepath.Join(dir, "text")
	t.Setenv("GX_TEST_TEXT", data)
	if err := os.WriteFile(data, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "xclip"), []byte("#!/bin/sh\nexec /bin/cat \"$GX_TEST_TEXT\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		size   int64
		notice string
	}{
		{pasteLimit + 1, pasteLimitNotice},
		{16<<20 + 1, "clipboard text is larger than gx can paste"},
	} {
		if err := os.Truncate(data, tc.size); err != nil {
			t.Fatal(err)
		}
		got := readLocalClipboard(context.Background(), "linux", false)
		if got.notice != tc.notice || got.text != "" {
			t.Fatalf("%d bytes: %q", tc.size, got.notice)
		}
	}
}
