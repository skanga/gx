package session

import (
	"testing"

	"gx/internal/model"
)

func TestIdlePingUsageSurvivesCloseAndResume(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	s := newSession(t, profile, repo)
	requireOK(t, s.Append(model.Message{Role: "user", Content: "remember"}))
	requireOK(t, s.AppendReply(model.Message{Role: "assistant", Content: "OK"}))
	read, write, output := int64(30), int64(72), int64(1)
	requireOK(t, s.RecordCacheUsage(&model.Usage{CacheRead: &read, Output: &output}))
	requireOK(t, s.RecordCacheUsage(&model.Usage{CacheWrite: &write, Output: &output}))
	id := s.ID()
	requireOK(t, s.Close())
	s, err := OpenID(profile, repo, id)
	requireOK(t, err)
	defer s.Close()
	u := s.state.ImportedUsage
	if u == nil || u.CacheRead == nil || *u.CacheRead != 30 || u.CacheWrite == nil || *u.CacheWrite != 72 || u.Output == nil || *u.Output != 2 {
		t.Fatalf("lost idle usage after resume: %#v", u)
	}
	if len(s.ContextMessages()) != 2 {
		t.Fatal("idle pings appeared in the transcript")
	}
}
