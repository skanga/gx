package session

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFXSavedDiffPack(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "oldfilediff1"
	dir := filepath.Join(root, "sessions", id)
	store := filepath.Join(dir, "tool-results")
	requireOK(t, os.MkdirAll(store, 0700))
	header, err := json.Marshal(legacyHeader{Version: 4, ID: id, Origin: repo, Workspace: repo, Created: 1, Updated: 2, Language: "en"})
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	digest := func(s string) string {
		h := sha256.Sum256([]byte(s))
		return fmt.Sprintf("%x", h[:8])
	}
	const pack = `{"previous_content":[111,108,100,255,10],"after_content":"saved\n"}`
	const body = "edited note.txt"
	handle := "diff-" + digest("edit") + "-" + digest(pack) + ".json"
	result := "result-edit_file-" + digest("edit") + "-" + digest(body) + ".txt"
	requireOK(t, os.WriteFile(filepath.Join(store, handle), []byte(pack), 0600))
	requireOK(t, os.WriteFile(filepath.Join(store, result), []byte(body), 0600))
	var log strings.Builder
	for i, event := range []string{
		`{"user":{"text":"fix","images":[]}}`,
		`{"tool_call":{"call_id":"edit","tool_name":"edit_file","arguments_json":"{}"}}`,
		fmt.Sprintf(`{"tool_result":{"call_id":"edit","tool_name":"edit_file","status":"success","artifact_ref":%q,"stored_bytes":%d,"preview":%q,"completeness":"complete","committed_file_presentation":{"path":"note.txt","kind":"edited","lines":[{"kind":"notice","text":"short preview"}],"additions":1,"deletions":1,"truncated":true,"previous_content":null,"after_content":null,"content_handle":%q}}}`, result, len(body), body, handle),
		`{"assistant":{"text":"done"}}`,
		`{"turn_completed":{"files":[]}}`,
	} {
		fmt.Fprintf(&log, "{\"schema_version\":3,\"seq\":%d,\"timestamp_ms\":100,\"event\":%s}\n", i+1, event)
	}
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(log.String()), 0600))
	requireOK(t, os.WriteFile(filepath.Join(repo, "note.txt"), []byte("changed elsewhere"), 0600))
	// A damaged pack leaves the v1 session usable and the visible preview intact.
	damagedProfile := t.TempDir()
	damagedDir := filepath.Join(damagedProfile, "sessions", id)
	requireOK(t, os.CopyFS(damagedDir, os.DirFS(dir)))
	requireOK(t, os.WriteFile(filepath.Join(damagedDir, "tool-results", handle), []byte("{}"), 0600))
	damaged, err := OpenStoredID(damagedProfile, repo, id)
	requireOK(t, err)
	if review := damaged.Diff(); !strings.Contains(review, "short preview") || strings.Contains(review, "+saved") {
		t.Fatalf("lost fallback preview: %q", review)
	}
	requireOK(t, damaged.Close())
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(dir))
	fork, err := ForkID(root, repo, id)
	requireOK(t, err)
	for _, key := range []string{id, fork.ForkID} {
		s, err := OpenStoredID(root, repo, key)
		requireOK(t, err)
		if diff := s.Diff(); !strings.Contains(diff, "-old\xff\n+saved\n") || strings.Contains(diff, "short preview") {
			t.Fatalf("%s lost the saved diff: %q", key, diff)
		}
		if _, _, ok := s.PopUndo(); ok {
			t.Fatal("historical diff became an undo operation")
		}
		if s.ContextMessages()[2].Content != body {
			t.Fatal("tool result changed")
		}
		requireOK(t, s.Close())
	}
}

func TestFXDiffPackFallback(t *testing.T) {
	dir := t.TempDir()
	store := filepath.Join(dir, "tool-results")
	requireOK(t, os.Mkdir(store, 0700))
	call := sha256.Sum256([]byte("edit"))
	for _, content := range []string{`{"after_content":[]}`, `{"after_content":null}`, `{"after_content":[null]}`, `{"after_content":[256]}`, `{"after_content":"a","after_content":"b"}`, `{"after_content":"a","extra":0}`} {
		sum := sha256.Sum256([]byte(content))
		name := fmt.Sprintf("diff-%x-%x.json", call[:8], sum[:8])
		p := json.RawMessage(fmt.Sprintf(`{"content_handle":%q}`, name))
		requireOK(t, os.WriteFile(filepath.Join(store, name), []byte(content), 0600))
		got := loadFXDiffContent(fxArtifacts{dir: dir}, "edit", p)
		if (got != nil) != (content == `{"after_content":[]}`) {
			t.Fatalf("%s: %+v", content, got)
		}
		if loadFXDiffContent(fxArtifacts{dir: dir}, "wrong-call", p) != nil {
			t.Fatal("accepted another call's pack")
		}
		requireOK(t, os.WriteFile(filepath.Join(store, name), []byte(`{"after_content":"changed"}`), 0600))
		if loadFXDiffContent(fxArtifacts{dir: dir}, "edit", p) != nil {
			t.Fatal("accepted altered pack")
		}
	}
}
