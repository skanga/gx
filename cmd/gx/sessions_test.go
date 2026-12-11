package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/testutil"
)

func TestSavedSessionsCLI(t *testing.T) {
	profile := t.TempDir()
	work := testutil.Workspace(t)
	other := testutil.Workspace(t)
	for _, repo := range []string{work, other} {
		if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(repo string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "sessions"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+profile, "GX_ASK_CHILD=1")
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return string(b)
	}
	if s := run(work, "--json"); strings.TrimSpace(s) != `{"kind":"sessions","count":0,"sessions":[]}` {
		t.Fatal(s)
	}
	if got := run(work, "convert", "--json"); strings.TrimSpace(got) != `{"kind":"sessions_convert","converted":0,"busy":0,"unreadable":0,"skipped":[],"left_out":[],"kept":[]}` {
		t.Fatal(got)
	}
	for _, repo := range []string{work, work, other} {
		s, err := session.Open(profile, repo, false)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Append(model.Message{Role: "user", Content: "Review the changes\nand test them"}); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
	}
	page := func(args ...string) session.Page {
		t.Helper()
		var p session.Page
		if err := json.Unmarshal([]byte(run(work, args...)), &p); err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := page("ls", "--limit", "1", "--json")
	if first.Count != 1 || !first.More || first.Cursor == "" {
		t.Fatal(first)
	}
	item := first.Sessions[0]
	if item.Title != "Review the changes" || item.Turns != 1 || item.Preview == nil || *item.Preview != "Review the changes\nand test them" || item.Created <= 0 || item.Updated < item.Created {
		t.Fatal(item)
	}
	next := page("--cursor", first.Cursor, "--json")
	if next.Count != 1 || next.More || next.Sessions[0].ID == item.ID {
		t.Fatal(next)
	}
	if got := page("--all", "--json"); got.Count != 3 {
		t.Fatal(got)
	}
	if got := run(work); !strings.Contains(got, "TITLE") || !strings.Contains(got, item.ID) {
		t.Fatal(got)
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--json", "--resume", item.ID, "Continue the review")
	cmd.Dir = other
	cmd.Env = append(os.Environ(), "GX_HOME="+profile, "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture", "GX_MODEL=fixture", "GX_TEST_FINAL_REPLY=Review continued.")
	if result, err := cmd.CombinedOutput(); err != nil {
		t.Fatal(err, string(result))
	}
	var moved session.Page
	if err := json.Unmarshal([]byte(run(other, "--json")), &moved); err != nil {
		t.Fatal(err)
	}
	for _, saved := range moved.Sessions {
		if saved.ID == item.ID && saved.Origin == work && saved.Workspace == other && saved.Turns == 2 {
			return
		}
	}
	t.Fatalf("resumed session missing in destination checkout: %+v", moved)

}

func TestSessionListTitleWidth(t *testing.T) {
	title := strings.Repeat("界", 15)
	rows := [][]string{{title, "3", "session-123"}}
	for _, tc := range []struct {
		width int
		want  string
	}{{32, strings.Repeat("界", 9) + "…"}, {0, title}} {
		var out strings.Builder
		style := sessionListStyle{width: tc.width}
		style.table(&out, []string{"TITLE", "TURNS", "SESSION ID"}, rows)
		if got := out.String(); !strings.Contains(got, tc.want) || !strings.Contains(got, "    3  session-123") {
			t.Fatal(got)
		}
	}
}

func TestLiveSessionsGroupAndSummarize(t *testing.T) {
	mainModel, other := "common-model", "another-model"
	rows := []session.LiveSession{
		{Title: "Idle session", State: "idle", Model: &mainModel},
		{Title: "Unknown session", State: "unknown", Model: &other},
		{Title: "Active session", State: "working", Model: &mainModel},
	}
	var out strings.Builder
	if err := writeLiveSessions(&out, rows, false, false); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	active, unknown, idle := strings.Index(got, "Active session"), strings.Index(got, "Unknown session"), strings.Index(got, "Idle session")
	if active < 0 || unknown <= active || idle <= unknown || !strings.Contains(got, "\n\nUnknown session") || strings.Count(got, mainModel) != 1 || !strings.Contains(got, other) || rows[0].State != "idle" {
		t.Fatal(got)
	}
}

func TestLiveSessionTreeCLI(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	parent, err := session.Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if err := parent.TrackLive("fixture"); err != nil {
		t.Fatal(err)
	}
	open := func(s *session.Session, name string) *session.Session {
		t.Helper()
		child, err := s.OpenChild(name)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = child.Close() })
		return child
	}
	lead := open(parent, "reviewer")
	helper := open(lead, "helper")
	scout := open(parent, "analyst")
	if err := scout.Close(); err != nil {
		t.Fatal(err)
	}
	if err := helper.TrackLive("fixture"); err != nil {
		t.Fatal(err)
	}
	if err := helper.SetWorking(true); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "sessions", "--live", "--all"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(out))
		}
		return string(out)
	}
	read := func() []session.LiveSession {
		t.Helper()
		var page struct {
			Count    int
			Sessions []session.LiveSession
		}
		raw := run("--json")
		if err := json.Unmarshal([]byte(raw), &page); err != nil || page.Count != len(page.Sessions) {
			t.Fatal(err, raw)
		}
		return page.Sessions
	}
	rows := read()
	if len(rows) != 1 || rows[0].ID != parent.ID() || len(rows[0].Agents) != 2 {
		t.Fatal(rows)
	}
	a, b := rows[0].Agents[0], rows[0].Agents[1]
	if a.Name != "reviewer" || a.ID != lead.ID() || len(a.Agents) != 1 || b.Name != "analyst" || b.State != "idle" || b.Agents == nil {
		t.Fatal(a, b)
	}
	h := a.Agents[0]
	if h.Address != parent.ID()+"/reviewer/helper" || h.ID != helper.ID() || h.State != "working" {
		t.Fatal(h)
	}
	raw := run()
	for _, want := range []string{"1 live session", "├─ reviewer", "│  └─ helper", "└─ analyst", "Read a subagent"} {
		if !strings.Contains(raw, want) {
			t.Fatal(raw)
		}
	}
	if err := helper.Close(); err != nil {
		t.Fatal(err)
	}
	if state := read()[0].Agents[0].Agents[0].State; state != "idle" {
		t.Fatal(state)
	}
	if err := parent.Close(); err != nil {
		t.Fatal(err)
	}
	if rows := read(); len(rows) != 0 {
		t.Fatal(rows)
	}
}

func TestConvertLocatesRetainedFiles(t *testing.T) {
	_, storage, _, dir := legacyImageSession(t)
	relative := "terminal/a/b/c/d/e/f/g/👩‍💻"
	retained := filepath.Join(dir, filepath.FromSlash(relative))
	if err := os.MkdirAll(retained, 0700); err != nil {
		t.Fatal(err)
	}
	var text strings.Builder
	if err := convertSessions(storage, nil, &text); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := "converted without " + relative + " because it is nested deeper than the copy goes; " + resolved + " keeps it"
	if !strings.Contains(text.String(), want) {
		t.Fatalf("wanted %q in %q", want, text.String())
	}
	if _, err := os.Stat(retained); err != nil {
		t.Fatal(err)
	}
	if got := conversionLine("bad\xff\r\n\x1b[31m\t👩‍💻"); got != `bad\xff\x0d\x0a\x1b[31m\x09👩‍💻` {
		t.Fatalf("reported name %q", got)
	}
}
