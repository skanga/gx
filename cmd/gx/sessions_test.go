package main

import (
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"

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
	rows := []sessionTableRow{{cells: []string{title, "3", "session-123"}}}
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

func TestSessionListTerminalStyle(t *testing.T) {
	master, slave, err := pty.Open()
	if errors.Is(err, pty.ErrUnsupported) {
		t.Skip("pseudoterminals unavailable")
	}
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	if err := pty.Setsize(slave, &pty.Winsize{Rows: 24, Cols: 60}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		term, noColor string
		columns       int
	}{{"xterm", "", 60}, {"xterm", "1", 0}, {"dumb", "", 0}} {
		t.Setenv("TERM", tc.term)
		t.Setenv("NO_COLOR", tc.noColor)
		got := listStyle(slave)
		if got.width != tc.columns || got.color != (tc.columns > 0) {
			t.Errorf("%q NO_COLOR=%q: %+v", tc.term, tc.noColor, got)
		}
	}
}

func TestLiveSessionTreeTitleClipping(t *testing.T) {
	rows := appendLiveAgents(nil, []session.LiveAgent{{Name: "supervisor", State: "idle", Agents: []session.LiveAgent{{Name: "working-on-a-long-task", State: "working"}}}}, "")
	style := sessionListStyle{width: 25, color: true}
	var out strings.Builder
	style.table(&out, []string{"TITLE", "STATUS"}, rows)
	for _, want := range []string{"\x1b[2m└─ \x1b[0m\x1b[2msupervisor\x1b[0m", "\x1b[2m   └─ \x1b[0mworking-on-a-…", "\x1b[32mworking\x1b[0m"} {
		if !strings.Contains(out.String(), want) {
			t.Fatalf("expected %q in %q", want, out.String())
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

func TestSessionListingDaylightSaving(t *testing.T) {
	root, workspace := t.TempDir(), testutil.Workspace(t)
	for id, ms := range map[string]int64{"summer": 1688963400000, "winter": 1700022600000, "epoch": 0} {
		dir := filepath.Join(root, "sessions", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		header, err := json.Marshal(map[string]any{
			"schema_version": 4, "id": id, "workspace_root": workspace, "origin_workspace_root": workspace,
			"created_at_ms": ms, "updated_at_ms": ms, "title": id, "provider": "gateway", "model": "test",
			"effort": "auto", "conversation_language": "en", "subagent_child": false, "fast_mode": false,
		})
		if err != nil {
			t.Fatal(err)
		}
		for file, data := range map[string][]byte{"session.json": header, "events.jsonl": nil, "session.lock": nil} {
			if err := os.WriteFile(filepath.Join(dir, file), data, 0600); err != nil {
				t.Fatal(err)
			}
		}
		stamp := time.UnixMilli(ms)
		if err := os.Chtimes(filepath.Join(dir, "events.jsonl"), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ zone, summer, winter string }{
		{"EST5EDT,M3.2.0,M11.1.0", "2023-07-10", "2023-11-14"},
		{"<WEST>5:30", "2023-07-09", "2023-11-14"},
		{"UTC", "2023-07-10", "2023-11-15"},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "sessions", "--all")
		cmd.Dir = workspace
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root, "TZ="+tc.zone)
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, raw)
		}
		fields := strings.Join(strings.Fields(string(raw)), " ")
		for id, date := range map[string]string{"summer": tc.summer, "winter": tc.winter, "epoch": "1970-01-01"} {
			if !strings.Contains(fields, id+" 0 "+date+" "+id) {
				t.Fatalf("TZ=%s: %s", tc.zone, raw)
			}
		}
	}
}

func TestNestedWorkspaceSessionSelection(t *testing.T) {
	storage, root := t.TempDir(), testutil.Workspace(t)
	nested := filepath.Join(root, "src")
	for _, dir := range []string{nested, filepath.Join(root, ".git")} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(dir string, dst any, args ...string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+storage, "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture", "GX_MODEL=fixture", "GX_TEST_FINAL_REPLY=done")
		raw, err := cmd.CombinedOutput()
		if err != nil || json.Unmarshal(raw, dst) != nil {
			t.Fatalf("%s %v: %v %s", dir, args, err, raw)
		}
	}
	var inner, outer, resumed askResult
	run(nested, &inner, "ask", "--json", "First nested turn")
	run(root, &outer, "ask", "--json", "More recent root turn")
	run(nested, &resumed, "ask", "--json", "--resume", "last", "Second nested turn")
	if inner.Session == "" || inner.Session == outer.Session || resumed.Session != inner.Session {
		t.Fatalf("inner=%s outer=%s resumed=%s", inner.Session, outer.Session, resumed.Session)
	}
	for dir, id := range map[string]string{root: outer.Session, nested: inner.Session} {
		var page session.Page
		run(dir, &page, "sessions", "--json")
		if page.Count != 1 || page.Sessions[0].ID != id || page.Sessions[0].Workspace != dir {
			t.Fatal(page)
		}
		var last session.Detail
		run(dir, &last, "session", "last", "--tail", "1", "--json")
		if last.ID != id || len(last.History) != 1 {
			t.Fatal(last)
		}
	}
	var detail session.Detail
	run(nested, &detail, "session", "--id", outer.Session, "--json")
	if detail.ID != outer.Session {
		t.Fatal(detail)
	}
	var fork session.ForkResult
	run(nested, &fork, "session", "fork", "last", "--json")
	if fork.SourceID != inner.Session || fork.Repository != nested {
		t.Fatal(fork)
	}
}
