package session

import (
	"os"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestRecoverOlderShellPreservesOriginAndResult(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	source := newSession(t, root, repo)
	call := model.Call{ID: "term", Name: "shell", Arguments: `{"command":"cat","tty":true}`}
	const output = `{"backend":"tty","state":"running","session_id":"shell-original","output":"hello"}`
	requireOK(t, source.Append(model.Message{Role: "user", Content: "start cat"}))
	requireOK(t, source.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
	requireOK(t, source.Start(call, "approved"))
	requireOK(t, source.Finish(call.ID, "completed", output, nil))
	// Simulate a pre-ownership snapshot before the turn is sealed.
	source.state.Operations[0].ShellOwner = ""
	requireOK(t, source.Append(model.Message{Role: "assistant", Content: "running"}))
	requireOK(t, source.Append(model.Message{Role: "user", Content: "unfinished"}))
	id := source.ID()
	for range 2 {
		result, err := Recover(root, repo, id)
		requireOK(t, err)
		id = result.RecoveredID
		dst, err := OpenID(root, repo, id)
		requireOK(t, err)
		defer dst.Close()
		ops := dst.Operations()
		if len(ops) != 1 || ops[0].ShellOwner != source.ID() || ops[0].Result != output {
			t.Fatalf("recovered shell history: %+v", ops)
		}
		if turns, end := dst.state.verifiedTurns(); turns != 1 || end != 4 || len(dst.Messages()) != end {
			t.Fatalf("recovered %d turns through %d: %+v", turns, end, dst.Messages())
		}
	}
}

func TestSessionCopyWebArtifacts(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	src := newSession(t, root, repo)
	handle, path, err := src.WriteWebArtifact("application/pdf", []byte("report"))
	requireOK(t, err)
	digest, _, _ := strings.Cut(strings.TrimPrefix(handle, "artifact-"), ".")
	const old = "artifact-legacy.pdf"
	src.state.MovedWebArtifacts = map[string]string{old: digest}
	call := model.Call{ID: "fetch", Name: "web_fetch", Arguments: "{}"}
	requireOK(t, src.Append(model.Message{Role: "user", Content: "download"}))
	requireOK(t, src.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
	requireOK(t, src.Start(call, "approved"))
	requireOK(t, src.Finish(call.ID, "completed", "<artifact_handle>"+handle+"</artifact_handle>", nil))
	requireOK(t, src.Append(model.Message{Role: "assistant", Content: "saved"}))
	f, err := Fork(root, repo, src.ID())
	requireOK(t, err)
	r, err := Recover(root, repo, src.ID())
	requireOK(t, err)
	if r.Status != "recovered" {
		t.Fatal(r)
	}
	requireOK(t, os.Remove(path))
	for _, id := range []string{f.ForkID, r.RecoveredID} {
		dst, err := OpenID(root, repo, id)
		requireOK(t, err)
		defer dst.Close()
		for _, h := range []string{handle, old} {
			p, err := dst.WebArtifactPath(h)
			requireOK(t, err)
			body, err := os.ReadFile(p)
			requireOK(t, err)
			if string(body) != "report" {
				t.Fatal(string(body))
			}
		}
	}
	for _, damage := range []string{"missing", "corrupt"} {
		if damage == "corrupt" {
			requireOK(t, os.WriteFile(path, []byte("wrong"), 0600))
		}
		r, err := Recover(root, repo, src.ID())
		requireOK(t, err)
		if r.Status != RecoveryWithUnverifiedArtifacts {
			t.Fatal(damage, r)
		}
		dst, err := OpenID(root, repo, r.RecoveredID)
		requireOK(t, err)
		defer dst.Close()
		if _, err := dst.WebArtifactPath(handle); err == nil {
			t.Fatal("copied damaged download")
		}
	}
}

func TestRecoveryRequiresRetainedOutputPrompt(t *testing.T) {
	state := snapshot{Messages: []model.Message{{Role: "user"}, {Role: "assistant"}}}
	profile := t.TempDir()
	handle := ResultHandle("text")
	for index, ok := range map[string]bool{"": false, "-1": false, "1": false, "2": true} {
		prefix := ""
		if index != "" {
			prefix = `"PromptIndex":` + index + ","
		}
		raw := []byte("{" + prefix + `"Results":{"` + handle + `":"text"}}`)
		if state.restoreDetachedOutputs(profile, raw) != ok || state.RecoveredOutputs != nil {
			t.Fatalf("unexpected recovery at prompt %q", index)
		}
	}
}
