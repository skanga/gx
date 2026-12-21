package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gx/internal/model"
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
		{"host reference", nil, nil, "", false},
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
	plain, err := restoreLegacyImages(dir, []legacyPromptImage{{ID: 1, Path: &original, MediaType: &media}})
	requireOK(t, err)
	if len(plain) != 1 || plain[0].Base64 != base64.StdEncoding.EncodeToString(png) {
		t.Fatalf("path-only image: %+v", plain)
	}
	requireOK(t, os.Remove(original))
	got, err := restoreLegacyImages(dir, []legacyPromptImage{{ID: 1, Path: &original, MediaType: &media}})
	requireOK(t, err)
	if len(got) != 0 {
		t.Fatalf("missing path-only image retained: %+v", got)
	}
}

func TestCleanupVerifiesAttachmentAndResultBytes(t *testing.T) {
	dir := t.TempDir()
	png := []byte("saved image")
	sum := sha256.Sum256(png)
	image := fmt.Sprintf("images/image-2-%x.bin", sum[:8])
	result := "tool-results/result-test.txt"
	for _, name := range []string{image, result} {
		requireOK(t, os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0700))
	}
	requireOK(t, os.WriteFile(filepath.Join(dir, image), png, 0600))
	requireOK(t, os.WriteFile(filepath.Join(dir, result), []byte("saved result"), 0600))
	state := snapshot{Messages: []model.Message{{Images: []model.Image{{ID: 2, Base64: base64.StdEncoding.EncodeToString(png)}}}}, Operations: []Operation{{Result: "saved result", Legacy: &legacyToolResult{HasBody: true, InspectResult: InspectResult{ResultMetadata: &ResultMetadata{Handle: "result-test.txt"}}}}}}
	verify := func(want bool) {
		t.Helper()
		source := inspectLegacyCleanupSource(dir)
		if source.fingerprint == "" || source.savedSideFiles(dir, filepath.Dir(filepath.Dir(dir)), "", &state) != want {
			t.Fatal("unexpected cleanup verdict", want)
		}
	}
	verify(true)
	state.Operations[0].Result = "edited result"
	verify(false)
	state.Operations[0].Result = "saved result"
	requireOK(t, os.WriteFile(filepath.Join(dir, "images", "unattached.bin"), png, 0600))
	verify(false)
}

func TestInlineLegacyImageMigration(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "inline-images"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	path := filepath.Join(repo, "kept.png")
	png := []byte("\x89PNG\r\n\x1a\ntest")
	requireOK(t, os.WriteFile(path, png, 0600))
	type obj = map[string]any
	img := func(path string, id int) obj { return obj{"path": path, "id": id, "media_type": "image/png"} }
	turn := func(text string, images ...obj) obj {
		return obj{"kind": "assistant", "user": obj{"text": text, "images": images}, "assistant": "seen"}
	}
	history := []obj{turn("first [Image #1]", img(path, 0)), turn("second [Image #1] [Image #bad] [Image #9]", img(path, 0), img(path+".missing", 0), img(path, 0)), turn("existing [Image #3]", img(path, 3))}
	data, err := json.Marshal(obj{"schema_version": 2, "id": id, "workspace_root": repo, "history_len": len(history), "history": history})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
	d, err := Inspect(root, repo, id, 0)
	requireOK(t, err)
	const repaired = "second [Image #2] [Image #bad] [Image #9]"
	if len(d.History) != 3 || d.History[1].User.Text != repaired {
		t.Fatal(d.History)
	}
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.Remove(path))
	requireOK(t, os.RemoveAll(dir))
	s, err = OpenStoredID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	var ids []int
	for _, m := range s.state.Messages {
		for _, im := range m.Images {
			if im.Base64 != base64.StdEncoding.EncodeToString(png) {
				t.Fatal(im)
			}
			ids = append(ids, im.ID)
		}
	}
	if !slices.Equal(ids, []int{1, 2, 9, 3}) {
		t.Fatal(ids)
	}
}
