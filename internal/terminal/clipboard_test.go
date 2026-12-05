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
