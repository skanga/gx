package terminal

import (
	"strings"
	"testing"
	"time"

	"gx/internal/filelock"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/syntax"
	"gx/internal/testutil"
)

func TestResumeOpenWhileFiltering(t *testing.T) {
	var op resumeOpen
	defer op.stop()
	p := sessionPicker{label: "Resume"}
	rows := []session.Summary{{ID: "one"}, {ID: "two"}}
	rows[0].Title = "First"
	rows[1].Title = "Second"
	p.replaceResumeRows(rows)
	release := make(chan struct{})
	defer close(release)
	op.start(&p, "one", func() (*session.Session, error) { <-release; return nil, nil })
	first := op.result
	op.start(&p, "two", func() (*session.Session, error) { return nil, nil })
	if first != op.result {
		t.Fatal("duplicate open")
	}
	render := func() []string { return p.resumeRows(80, 4, syntax.Palette{}, time.Now()) }
	lit := render()
	if len(lit) != 2 || !strings.Contains(lit[0], "• Opening…") || strings.Contains(lit[1], "Opening") {
		t.Fatal(lit)
	}
	p.input(inputEvent{pasted: true, line: "Second"})
	if got := render(); len(got) != 1 || strings.Contains(got[0], "Opening") {
		t.Fatal(got)
	}
	p.filter("")
	p.openingLit = false
	dark := render()
	if strings.Replace(lit[0], "•", " ", 1) != dark[0] {
		t.Fatal(lit, dark)
	}
	op.stop()
	if op.tick != nil || op.result != nil || strings.Contains(render()[0], "Opening") {
		t.Fatal("opening survived cancellation")
	}
}

func TestResumeAbandonedOpenReleasesLock(t *testing.T) {
	storage, repo := t.TempDir(), testutil.Workspace(t)
	s, err := session.Open(storage, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "user", Content: "saved"}); err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var op resumeOpen
	defer op.stop()
	p := sessionPicker{label: "Resume"}
	held := make(chan error, 1)
	release := make(chan struct{})
	op.start(&p, id, func() (*session.Session, error) {
		next, err := session.OpenID(storage, repo, id)
		held <- err
		<-release
		return next, err
	})
	err = <-held
	op.stop()
	close(release)
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		next, err := session.OpenID(storage, repo, id)
		if err == nil {
			next.Close()
			return
		}
		if time.Now().After(deadline) {
			t.Fatal(err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestResumeDismissedDuringHandoff(t *testing.T) {
	storage, repo := t.TempDir(), testutil.Workspace(t)
	s, err := session.Open(storage, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "user", Content: "switching agents"}); err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	var op resumeOpen
	p := sessionPicker{label: "Resume"}
	op.start(&p, id, func() (*session.Session, error) { return s, nil })
	result := <-op.result
	op.stop()
	if op.accept(nil, result) {
		t.Fatal("installed session over the agent list")
	}
	reopened, err := session.OpenID(storage, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
}

func TestResumeOpeningKeepsTitleOnNarrowTerminals(t *testing.T) {
	s := &session.Summary{ID: "one", Workspace: "/work/alpha"}
	s.Title = "Review changes"
	p := sessionPicker{label: "Resume", openingID: s.ID, openingLit: true}
	p.resumeSource.repo = s.Workspace
	p.replaceResumeRows([]session.Summary{*s})
	for _, tc := range []struct {
		width int
		want  string
	}{
		{12, "  Review ch…"},
		{18, "  Revi… • Opening…"},
		{28, "  Review changes • Opening…"},
		{80, "  Review changes    • Opening…"},
	} {
		rows := p.resumeMenuRows(tc.width, 2, syntax.Palette{}, time.Now())
		if len(rows) != 2 || rows[1] != tc.want {
			t.Errorf("width %d got %q, want %q", tc.width, rows, tc.want)
		}
	}
}

// Ported from fx app_session_runtime.zig. The picker remains interactive
// while a session opens, so the highlighted row can change before failure.
func TestResumeOpenFailureFollowsRequestedSession(t *testing.T) {
	for _, action := range []string{"stay", "move", "filter", "remove", "reorder"} {
		t.Run(action, func(t *testing.T) {
			p := sessionPicker{label: "Resume"}
			rows := []session.Summary{{ID: "busy"}, {ID: "other"}}
			rows[0].Title = "\x1b]999;owned\x07\x1b[31mInjectedTitle 👩‍💻"
			rows[1].Title = "Second"
			p.replaceResumeRows(rows)
			var op resumeOpen
			defer op.stop()
			op.start(&p, "busy", func() (*session.Session, error) { return nil, filelock.ErrBusy })
			switch action {
			case "move":
				p.input(inputEvent{key: down})
			case "filter":
				p.input(inputEvent{pasted: true, line: "Second"})
			case "remove":
				p.replaceResumeRows(rows[1:])
			case "reorder":
				p.replaceResumeRows([]session.Summary{rows[1], rows[0]})
			}
			result := <-op.result
			if !op.accept(&p, result) {
				t.Fatal("lost picker")
			}
			notice := p.reportResumeFailure(result.id, result.err)
			if action == "stay" || action == "reorder" {
				if notice != "" || p.resumeFailure != resumeFailureText(filelock.ErrBusy) {
					t.Fatal(notice, p.resumeFailure)
				}
				p.replaceResumeRows(rows[1:])
				if p.resumeFailure != "" {
					t.Fatal("removed session left retry on a different row")
				}
				return
			}
			want := "InjectedTitle 👩‍💻"
			if action == "remove" {
				want = "busy"
			}
			if p.resumeFailure != "" || strings.ContainsAny(notice, "\x1b\x07") || !strings.HasSuffix(notice, want+": "+resumeFailureText(filelock.ErrBusy)) || p.items[p.selected].id != "other" {
				t.Fatalf("notice %q, row %q", notice, p.resumeFailure)
			}
		})
	}
}
