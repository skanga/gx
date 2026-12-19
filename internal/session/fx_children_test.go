package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"gx/internal/model"
	"hash/crc32"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func fxFamilyFixture(t *testing.T, root, repo string) func(string, string, string, ...string) {
	return func(id, role, header string, records ...string) {
		t.Helper()
		dir := filepath.Join(root, "sessions", "v2", id)
		requireOK(t, os.MkdirAll(dir, 0700))
		requireOK(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0600))
		var log strings.Builder
		header = fmt.Sprintf(`"kind":"session_created","id":%q,"role":%q,"host":"app","workspace":%q`, id, role, repo) + header
		for i, r := range append([]string{header, `"kind":"set","key":"prefs","value":{"model":"openai/gpt-5","effort":"auto","fast_mode":false}`}, records...) {
			line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, r)
			fmt.Fprintf(&log, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
		}
		requireOK(t, os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(log.String()), 0600))
	}
}

func TestInspectFXChildAddress(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	spawn := func(id, work, name string) string {
		return fmt.Sprintf(`"kind":"child_spawned","child":%q,"work_id":%q,"data":{"agent":%q}`, id, work, name)
	}
	finish := func(id, work string) string {
		return fmt.Sprintf(`"kind":"child_finished","child":%q,"work_id":%q,"outcome":"ok","data":{"closed":true}`, id, work)
	}
	write("familyRoot01", "root", `,"forked_from":{"id":"source","seq":3}`, spawn("copied", "w0", "inherited"), spawn("first", "w1", "reviewer"), spawn("second", "w2", "reviewer"), finish("first", "w1"), finish("second", "stale"), spawn("nameless", "w", "Bad Name"), spawn("helper", "w", "helper"))
	write("first", "child", `,"parent":"familyRoot01"`, spawn("leaf", "w", "worker"))
	write("leaf", "child", `,"parent":"first"`, `"kind":"turn_started","turn":1`, `"kind":"item","turn":1,"type":"user","data":{"text":"review","images":[]}`, `"kind":"item","turn":1,"type":"assistant","data":{"text":"checked nested change"}`, `"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`, `"kind":"turn_committed","turn":1`)
	const address = "familyRoot01/reviewer/worker"
	detail, err := Inspect(root, repo, address, 1)
	requireOK(t, err)
	if detail.Address != address || detail.ID != "leaf" || len(detail.History) != 1 || detail.History[0].Assistant == nil || *detail.History[0].Assistant != "checked nested change" {
		t.Fatalf("%+v", detail)
	}
	for _, name := range []string{"missing", "inherited"} {
		_, err := Inspect(root, repo, "familyRoot01/"+name, 0)
		var missing *AgentAddressError
		if !errors.As(err, &missing) || missing.Code != "AgentNotFound" || !strings.HasSuffix(missing.Message, "its agents: reviewer, helper") {
			t.Fatalf("%v", err)
		}
	}
	for _, addr := range []string{"first/worker", "leaf"} {
		if _, err := Inspect(root, repo, addr, 0); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: %v", addr, err)
		}
	}
}

func TestResumeSettledFXFamily(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	const parent, reviewer, archived = "FamilyRoot01", "ReviewKid001", "ClosedKid001"
	spawn := func(id, name string) string {
		return fmt.Sprintf(`"kind":"child_spawned","child":%q,"work_id":"w","data":{"agent":%q,"fingerprint":"0123456789abcdef","purpose":"Check parser","profile":"main","report":"every_turn"}`, id, name)
	}
	write(parent, "root", "", spawn(reviewer, "reviewer"), `"kind":"child_finished","child":"ReviewKid001","work_id":"w","outcome":"ok","data":{"report":true}`,
		spawn(archived, "old"), `"kind":"child_finished","child":"ClosedKid001","work_id":"w","outcome":"cancelled","data":{"closed":true,"cause":"user_close"}`,
		`"kind":"turn_started","turn":1`, `"kind":"item","turn":1,"type":"user","data":{"text":"finished review","images":[]}`, `"kind":"item","turn":1,"type":"author","data":{"by":"child"}`, `"kind":"item","turn":1,"type":"child_report","data":{"child":"ReviewKid001","work_id":"w"}`, `"kind":"item","turn":1,"type":"assistant","data":{"text":"acknowledged"}`, `"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`, `"kind":"turn_committed","turn":1`)
	child := func(id, answer string) {
		write(id, "child", `,"parent":"FamilyRoot01"`, `"kind":"set","key":"prefs","value":{"model":"openai/gpt-5","effort":"high","fast_mode":false,"instructions":"Only review parser changes."}`,
			`"kind":"turn_started","turn":1`, `"kind":"item","turn":1,"type":"user","data":{"text":"review","images":[]}`, `"kind":"item","turn":1,"type":"author","data":{"by":"parent"}`, fmt.Sprintf(`"kind":"item","turn":1,"type":"assistant","data":{"text":%q}`, answer), `"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`, `"kind":"turn_committed","turn":1`)
	}
	child(reviewer, "first answer")
	if s, err := OpenStoredID(root, repo, parent); err == nil {
		s.Close()
		t.Fatal("published incomplete family")
	}
	if _, err := readSnapshot(root, repo, parent); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial parent: %v", err)
	}
	child(reviewer, "updated before retry")
	child(archived, "archived answer")
	s, err := OpenStoredID(root, repo, parent)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(filepath.Join(root, "sessions", "v2")))
	s, err = OpenStoredID(root, repo, parent)
	requireOK(t, err)
	defer s.Close()
	if !slices.Equal(s.OpenChildNames(), []string{"reviewer"}) || !slices.Equal(s.UserClosedChildNames(), []string{"old"}) || !s.Messages()[0].ChildMail || len(s.PendingChildReports()) != 0 {
		t.Fatalf("incorrect parent state: %+v", s.state)
	}
	c, err := s.OpenChild("reviewer")
	requireOK(t, err)
	work := c.CurrentChildWork()
	if c.ID() != reviewer || work.Purpose != "Check parser" || work.Instructions != "Only review parser changes." || work.Reporting() != "every_turn" || work.Outcome != "completed" || c.AgentProfile().Effort != "high" || c.Messages()[1].Content != "updated before retry" || c.Messages()[0].ChildMail {
		t.Fatalf("incorrect child state: %+v %+v", work, c.Messages())
	}
	requireOK(t, c.Append(model.Message{Role: "user", Content: "check again"}))
	requireOK(t, c.Append(model.Message{Role: "assistant", Content: "second answer"}))
	requireOK(t, c.Close())
	fork, err := ForkID(root, repo, parent)
	requireOK(t, err)
	detail, err := Inspect(root, repo, fork.ForkID+"/reviewer", 0)
	requireOK(t, err)
	if len(detail.History) != 1 || detail.History[0].Assistant == nil || *detail.History[0].Assistant != "updated before retry" {
		t.Fatalf("fork crossed the parent turn boundary: %+v", detail)
	}
	for name, want := range map[string]string{"old": "archived answer", "reviewer": "second answer"} {
		d, err := Inspect(root, repo, parent+"/"+name, 1)
		requireOK(t, err)
		if len(d.History) != 1 || d.History[0].Assistant == nil || *d.History[0].Assistant != want {
			t.Fatal(d)
		}
	}
}

func TestFXFamilyPendingReportAcrossWork(t *testing.T) {
	var family fxFamily
	dir := t.TempDir()
	observe := func(r fxRecord) { t.Helper(); requireOK(t, family.observeForImport(dir, r)) }
	spawn := func(work, data string) {
		observe(fxRecord{Seq: 2, Kind: "child_spawned", Child: "kid", WorkID: work, Data: []byte(data)})
	}
	end := func(work, outcome string) {
		observe(fxRecord{Seq: 3, Kind: "child_finished", Child: "kid", WorkID: work, Outcome: outcome})
	}
	spawn("a", `{"agent":"reader","report":"every_turn"}`)
	end("a", "interrupted")
	spawn("b", `{"agent":"reader","report":"never"}`)
	end("b", "ok")
	if _, ok := family.pending[fxWorkKey{"kid", "a"}]; !ok {
		t.Fatal("a newer work hid an undelivered crash report")
	}
	spawn("c", `{"agent":"reader","report":"final","replaces":"a"}`)
	observe(fxRecord{Seq: 4, Kind: "child_finished", Child: "kid", WorkID: "c", Outcome: "interrupted", Data: []byte("{}")})
	if len(family.pending) != 0 {
		t.Fatal("replacement left a duplicate report")
	}
}

func TestResumeFXUndeliveredReports(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	const parent, named, oneOff = "FamilyRoot01", "ReviewKid001", "OneOffKid001"
	spawn := func(id, work, name string) string {
		return fmt.Sprintf(`"kind":"child_spawned","child":%q,"work_id":%q,"data":{"agent":%q,"report":"final","by":"user"}`, id, work, name)
	}
	finish := func(id, work, outcome, data string) string {
		return fmt.Sprintf(`"kind":"child_finished","child":%q,"work_id":%q,"outcome":%q%s`, id, work, outcome, data)
	}
	write(parent, "root", "", spawn(named, "old", "reviewer"), spawn(oneOff, "temporary", ""),
		finish(oneOff, "temporary", "ok", `,"data":{"report":true}`), finish(named, "old", "failed", `,"data":{"report":true,"failure":"upload failed"}`),
		spawn(named, "new", "reviewer"), finish(named, "new", "interrupted", ""))
	turn := func(number int, work, reply string) []string {
		return []string{fmt.Sprintf(`"kind":"turn_started","turn":%d`, number), fmt.Sprintf(`"kind":"item","turn":%d,"type":"user","data":{"text":"check","images":[],"work_id":%q}`, number, work), fmt.Sprintf(`"kind":"item","turn":%d,"type":"assistant","data":{"text":%q}`, number, reply), fmt.Sprintf(`"kind":"item","turn":%d,"type":"turn_end","data":{"files":[]}`, number), fmt.Sprintf(`"kind":"turn_committed","turn":%d`, number)}
	}
	write(oneOff, "child", `,"parent":"FamilyRoot01"`, turn(1, "temporary", "one-off result")...)
	write(named, "child", `,"parent":"FamilyRoot01"`, append(turn(1, "old", "saved partial"), turn(2, "new", "second reply")...)...)
	s, err := OpenStoredID(root, repo, parent)
	requireOK(t, err)
	reports := s.PendingChildReports()
	if len(reports) != 3 {
		t.Fatalf("got %d reports", len(reports))
	}
	for i, expected := range []ChildReport{
		{Agent: oneOff, ChildID: oneOff, WorkID: "temporary", Outcome: "completed", Output: "one-off result"},
		{Agent: "reviewer", ChildID: named, WorkID: "old", Outcome: "failed", Output: "Subagent failed: upload failed. Earlier tool calls may have completed; their effects are not rolled back.\n\nPartial result:\nsaved partial"},
		{Agent: "reviewer", ChildID: named, WorkID: "new", Outcome: "interrupted", Output: "fx stopped before it finished.\n\nWhat it had written:\nsecond reply", StartedBy: "user"},
	} {
		if got := reports[i]; got != expected.Message(true) {
			t.Fatalf("report %d: %q", i, got)
		}
	}
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(filepath.Join(root, "sessions", "v2")))
	for i, report := range reports {
		s, err = OpenStoredID(root, repo, parent)
		requireOK(t, err)
		if !slices.Equal(s.PendingChildReports(), reports[i:]) {
			t.Fatal("lost queue position after reopening")
		}
		requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: report, ChildMail: true}, "test", false))
		requireOK(t, s.Append(model.Message{Role: "assistant", Content: "received"}))
		requireOK(t, s.Close())
	}
	s, err = OpenStoredID(root, repo, parent)
	requireOK(t, err)
	defer s.Close()
	if len(s.PendingChildReports()) != 0 || len(s.Messages()) != 6 {
		t.Fatal("report delivered more than once")
	}
}

func TestResumeFXUnfinishedChildren(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	const parent, reviewer, lost = "FamilyRoot01", "ReviewKid001", "NotRunKid001"
	write(parent, "root", "",
		`"kind":"child_spawned","child":"ReviewKid001","work_id":"w1","data":{"agent":"reviewer","report":"never"}`,
		`"kind":"child_spawned","child":"NotRunKid001","work_id":"w2","data":{"agent":"helper","report":"final","profile":"scout","started_with":{"v":1,"from":"project","tools":["read_file"]}}`,
		`"kind":"child_spawned","child":"QuietWork001","work_id":"legacy","data":{}`)
	write(reviewer, "child", `,"parent":"FamilyRoot01"`, `"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"check","images":[],"work_id":"w1"}`,
		`"kind":"item","turn":1,"type":"assistant_running","data":{"text":"partial"}`)
	s, err := OpenStoredID(root, repo, parent)
	requireOK(t, err)
	reports := s.PendingChildReports()
	if len(reports) != 2 || !strings.Contains(reports[0], "interrupted") || !strings.Contains(reports[1], "lost") || len(s.state.ChildTasks) != 0 {
		t.Fatalf("unexpected repair: reports %q, tasks %+v", reports, s.state.ChildTasks)
	}
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(filepath.Join(root, "sessions", "v2")))
	if _, err := Inspect(root, repo, parent+"/helper", 0); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("lost work has a transcript: %v", err)
	}
	s, err = OpenStoredID(root, repo, parent)
	requireOK(t, err)
	for _, name := range []string{"reviewer", "helper"} {
		c, err := s.OpenChild(name)
		requireOK(t, err)
		if c.state.SuspendedSystem != nil || c.state.TurnRunning {
			t.Fatal("child task resumed", name)
		}
		if name == "helper" {
			if p := c.AgentProfile(); p.Name != "scout" || p.Tools.Allows("shell") || !p.Tools.Allows("read_file") {
				t.Fatal(p)
			}
			if c.ID() != lost || c.CurrentChildWork().Outcome != "lost" || len(c.Messages()) != 0 {
				t.Fatalf("lost child: %+v", c.state)
			}
			requireOK(t, c.Append(model.Message{Role: "user", Content: "try again"}))
			requireOK(t, c.Append(model.Message{Role: "assistant", Content: "done"}))
		} else if c.ID() != reviewer || c.CurrentChildWork().Outcome != "interrupted" || len(c.state.TurnSeals) != 1 || !c.state.TurnSeals[0].Interrupted {
			t.Fatalf("interrupted child: %+v", c.state)
		}
		requireOK(t, c.Close())
	}
	d, err := Inspect(root, repo, parent+"/helper", 0)
	requireOK(t, err)
	if len(d.History) != 1 || d.History[0].User.Text != "try again" {
		t.Fatal(d)
	}
	for _, report := range reports {
		requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: report, ChildMail: true}, "test", false))
		requireOK(t, s.Append(model.Message{Role: "assistant", Content: "received"}))
	}
	requireOK(t, s.Close())
	s, err = OpenStoredID(root, repo, parent)
	requireOK(t, err)
	defer s.Close()
	if len(s.PendingChildReports()) != 0 || len(s.state.ChildTasks) != 0 {
		t.Fatal("repeated after reopen")
	}
}

func TestResumeOverlappingFXChildren(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	ids := []string{"ReviewKid001", "ReviewKid002", "ReviewKid003"}
	var records []string
	for i, name := range []string{"review", "review-2", "review"} {
		id := ids[i]
		records = append(records, fmt.Sprintf(`"kind":"child_spawned","child":%q,"work_id":%q,"data":{"agent":%q,"fingerprint":"0123456789abcdef","purpose":"Check parser","profile":"main","report":"every_turn"}`, id, id, name), fmt.Sprintf(`"kind":"child_finished","child":%q,"work_id":%q,"outcome":"ok","data":{"report":true}`, id, id))
		write(id, "child", `,"parent":"FamilyRoot01"`)
	}
	records = append(records, `"kind":"turn_started","turn":1`, `"kind":"item","turn":1,"type":"user","data":{"text":"check","images":[]}`, `"kind":"item","turn":1,"type":"assistant","data":{"text":"done"}`, `"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`, `"kind":"turn_committed","turn":1`)
	write("FamilyRoot01", "root", "", records...)
	names := []string{"review-3", "review-2", "review"}
	fork, err := ForkID(root, repo, "FamilyRoot01")
	requireOK(t, err)
	copySession, err := OpenStoredID(root, repo, fork.ForkID)
	requireOK(t, err)
	requireOK(t, copySession.Close())
	if !slices.Equal(copySession.OpenChildNames(), names) {
		t.Fatal(copySession.OpenChildNames())
	}
	s, err := OpenStoredID(root, repo, "FamilyRoot01")
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.RemoveAll(filepath.Join(root, "sessions", "v2")))
	s, err = OpenStoredID(root, repo, "FamilyRoot01")
	requireOK(t, err)
	defer s.Close()

	reports := s.PendingChildReports()
	if !slices.Equal(s.OpenChildNames(), names) || len(reports) != 3 {
		t.Fatalf("%v %v", s.OpenChildNames(), reports)
	}
	for i, name := range names {
		c, err := s.OpenChild(name)
		requireOK(t, err)
		requireOK(t, c.Close())
		var report ChildReport
		requireOK(t, json.Unmarshal([]byte(strings.TrimPrefix(reports[i], childReportHeader)), &report))
		if c.ID() != ids[i] || report.Agent != name || report.ChildID != ids[i] {
			t.Fatalf("%s: %s %+v", name, c.ID(), report)
		}
	}
}

func TestFXClosedNameKeepsNewestBinding(t *testing.T) {
	name := strings.Repeat("x", 64)
	f := fxFamily{children: []fxChild{{name: name, id: "first", seq: 1}, {name: name, id: "last", seq: 2, closed: true}}}
	alias := name[:62] + "-2"
	addressed := f.addressed()
	for key, want := range map[string]string{name: "last", alias: "first"} {
		got, err := addressed.named("root", key)
		if err != nil || got != want || !ValidChildName(key) {
			t.Fatalf("%s: %s %v", key, got, err)
		}
	}
	if f.children[0].name != name {
		t.Fatal("changed replay state")
	}
}

func TestChildOutputBudget(t *testing.T) {
	for _, input := range []string{"a\x00b", "a\xffb"} {
		if got := LimitChildOutput(input, 0); got != "binary or non-utf8 tool output omitted (3 bytes)" {
			t.Fatal(got)
		}
	}
	input := strings.Repeat("界", 100)
	for limit := uint64(1); limit <= 301; limit++ {
		got := LimitChildOutput(input, limit)
		if uint64(len(got)) > limit || strings.ContainsRune(got, '�') || limit >= 300 && got != input || limit >= 128 && limit < 300 && !strings.Contains(got, "original 300 bytes") {
			t.Fatalf("%d %q", limit, got)
		}
	}
}
