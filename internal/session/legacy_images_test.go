package session

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLegacyImageSources(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "legacyImages")
	requireOK(t, os.MkdirAll(filepath.Join(dir, "images"), 0700))
	png := []byte("\x89PNG\r\n\x1a\ntest")
	original := filepath.Join(dir, "original.png")
	snapshot := "images/saved.bin"
	requireOK(t, os.WriteFile(original, png, 0600))
	requireOK(t, os.WriteFile(filepath.Join(dir, snapshot), png, 0600))
	str := func(s string) *string { return &s }
	digest := fmt.Sprintf("%x", sha256.Sum256(png))
	media := "image/png"
	for _, tc := range []struct {
		name         string
		path, inline *string
		digest       string
		available    bool
	}{
		{"snapshot", &snapshot, nil, digest, true},
		{"moved", str("/elsewhere/legacyImages/images/saved.bin"), nil, digest, true},
		{"wrong session", str("/elsewhere/another/images/saved.bin"), nil, digest, false},
		{"escape", str("images/../original.png"), nil, digest, false},
		{"missing", str("images/missing.bin"), nil, digest, false},
		{"wrong digest", &snapshot, nil, "bad", false},
		{"path only", nil, nil, "", true},
		{"inline", nil, str("GIF89aabcdef"), fmt.Sprintf("%x", sha256.Sum256([]byte("GIF89aabcdef"))), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mime := media
			expect := png
			if tc.inline != nil {
				mime = "image/gif"
				expect = []byte(*tc.inline)
			}
			im := legacyPromptImage{ID: 2, Path: &original, MediaType: &mime, Snapshot: tc.path, Digest: tc.digest, Inline: tc.inline, SourceRef: "ref"}
			got, err := restoreLegacyImages(dir, []legacyPromptImage{im})
			requireOK(t, err)
			if len(got) != 1 || got[0].Name != original || got[0].ID != 2 || got[0].MediaType != mime || got[0].SourceRef != "ref" {
				t.Fatalf("metadata: %+v", got)
			}
			want := ""
			if tc.available {
				want = base64.StdEncoding.EncodeToString(expect)
			}
			if got[0].Base64 != want {
				t.Fatalf("payload: %q, want %q", got[0].Base64, want)
			}
		})
	}
	requireOK(t, os.Remove(original))
	got, err := restoreLegacyImages(dir, []legacyPromptImage{{ID: 1, Path: &original, MediaType: &media}})
	requireOK(t, err)
	if len(got) != 0 {
		t.Fatalf("missing path-only image retained: %+v", got)
	}
}
