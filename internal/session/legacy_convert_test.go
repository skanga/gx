package session

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"gx/internal/filelock"
)

func legacyFixtureHeader(id, repo string) legacyHeader {
	return legacyHeader{
		Version: 4, ID: id, Origin: repo, Workspace: repo, Created: 1, Updated: 2,
		Provider: "gateway", Model: "fixture", Effort: "auto", Fast: new(bool), Language: "en", Title: "Session",
	}
}

func TestConvertLegacySessionWithUnrelatedFile(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const id = "LegacyExtra1"
	dir := filepath.Join(home, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	note := filepath.Join(dir, "notes.txt")
	requireOK(t, os.WriteFile(note, []byte("keep me"), 0600))
	for _, count := range []int{1, 0} {
		report, err := ConvertLegacySessions(home)
		requireOK(t, err)
		if report.Converted != count || len(report.Skipped) != 0 {
			t.Fatal(report)
		}
		bytes, err := os.ReadFile(note)
		requireOK(t, err)
		if string(bytes) != "keep me" {
			t.Fatalf("unexpected contents after conversion: %q", bytes)
		}
	}
}

func TestConvertStandaloneFileEvidence(t *testing.T) {
	for _, version := range []int{1, 2} {
		t.Run(strconv.Itoa(version), func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "LegacyFiles1"
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			dest := "renamed.go"
			files := []FileEvidence{
				{Path: "old.go", CallID: "read", Tool: "read_file", Action: "read", Status: "success", FullFileView: true, Stale: true},
				{Path: "old.go", NewPath: &dest, CallID: "move", Tool: "rename_file", Action: "rename", Status: "success"},
			}
			type obj = map[string]any
			execution := obj{"schema_version": 1, "files": files, "tool_steps": []any{}}
			turn := obj{"kind": "assistant", "user": obj{"text": "move it"}, "assistant": "done", "execution": execution}
			data, err := json.Marshal(obj{"schema_version": version, "id": id, "created_at_ms": 1, "updated_at_ms": 2, "workspace_root": repo, "conversation_language": "en", "history_len": 1, "history": []obj{turn}})
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
			report, err := ConvertLegacySessions(root)
			requireOK(t, err)
			if report.Converted != 1 || report.Unreadable != 0 {
				t.Fatal(report)
			}
			detail, err := Inspect(root, repo, id, 0)
			requireOK(t, err)
			if len(detail.History) != 1 || detail.History[0].Execution == nil || !reflect.DeepEqual(detail.History[0].Execution.Files, files) {
				t.Fatal(detail)
			}
			s, err := OpenStoredID(root, repo, id)
			requireOK(t, err)
			defer s.Close()
			data, err = s.EngineCheckpoint()
			requireOK(t, err)
			other := NewEphemeral(repo)
			requireOK(t, other.RestoreEngineCheckpoint(data))
			messages := other.Messages()
			if len(messages) != 2 || messages[0].FileEvidence == nil || !reflect.DeepEqual(*messages[0].FileEvidence, files) || len(other.Operations()) != 0 {
				t.Fatalf("restored messages = %+v, operations = %+v", messages, other.Operations())
			}
		})
	}
}

func TestConvertLegacySessions(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const good, busy, bad, orphan = "LegacySaved1", "LegacyBusy01", "LegacyBad001", "LegacyOrphan"
	for _, id := range []string{good, busy, bad, orphan} {
		dir := filepath.Join(root, "sessions", id)
		requireOK(t, os.MkdirAll(dir, 0700))
		h := legacyFixtureHeader(id, repo)
		h.Child = id == orphan
		data, err := json.Marshal(h)
		requireOK(t, err)
		if id == bad {
			data = []byte("{}")
		}
		requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), data, 0600))
		journal := `{"schema_version":3,"seq":1,"timestamp_ms":10,"event":{"user":{"text":"resume me","images":[]}}}
{"schema_version":3,"seq":2,"timestamp_ms":11,"event":{"assistant":{"text":"ready"}}}
{"schema_version":3,"seq":3,"timestamp_ms":12,"event":{"turn_completed":{"files":[]}}}
`
		requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(journal), 0600))
	}
	terminal := filepath.Join(root, "sessions", good, "terminal")
	deep := filepath.Join(terminal, filepath.FromSlash(strings.Repeat("a/", 8)))
	requireOK(t, os.MkdirAll(deep, 0700))
	lock, err := filelock.Try(filepath.Join(root, "sessions", busy, "session.lock"))
	requireOK(t, err)
	report, err := ConvertLegacySessions(root)
	requireOK(t, lock.Close())
	requireOK(t, err)
	if report.Converted != 1 || report.Busy != 1 || report.Unreadable != 1 || len(report.Skipped) != 2 || len(report.Kept) != 1 || report.Kept[0].ID != orphan || len(report.LeftOut) != 1 || report.LeftOut[0].Cause != "too_deep" || report.LeftOut[0].Member != good {
		t.Fatalf("%+v", report)
	}
	requireOK(t, os.RemoveAll(filepath.Join(root, "sessions", good)))
	state, err := readSnapshot(root, repo, good)
	requireOK(t, err)
	if len(state.Messages) != 2 || state.Messages[0].Content != "resume me" || state.Messages[1].Content != "ready" {
		t.Fatal(state.Messages)
	}
	report, err = ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 1 || report.Busy != 0 || report.Unreadable != 1 {
		t.Fatal(report)
	}
	report, err = ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 0 || report.Unreadable != 1 {
		t.Fatal(report)
	}
}

func TestCleanupAfterEarlierImport(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "LegacyClean1"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	journal := filepath.Join(dir, "events.jsonl")
	requireOK(t, os.WriteFile(journal, nil, 0600))
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	convert := func() {
		t.Helper()
		report, err := ConvertLegacySessions(root)
		requireOK(t, err)
		if report.Converted != 0 || len(report.Skipped) != 0 {
			t.Fatal(report)
		}
	}
	lock, err := filelock.Try(filepath.Join(dir, "session.lock"))
	requireOK(t, err)
	convert()
	_, err = os.Stat(journal)
	requireOK(t, err)
	requireOK(t, lock.Close())
	requireOK(t, os.WriteFile(journal, []byte("changed since import"), 0600))
	convert()
	data, err := os.ReadFile(journal)
	requireOK(t, err)
	if string(data) != "changed since import" {
		t.Fatal(string(data))
	}
	requireOK(t, os.WriteFile(journal, nil, 0600))
	headerPath := filepath.Join(dir, "session.json")
	requireOK(t, os.WriteFile(headerPath, []byte("{}"), 0600))
	convert()
	_, err = os.Stat(headerPath)
	requireOK(t, err)
	requireOK(t, os.WriteFile(headerPath, header, 0600))
	convert()
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("expected source cleanup", err)
	}
	s, err = OpenStoredID(root, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
}

func TestCleanupVerifiesHostedTerminalCopy(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const id = "TerminalRoot"
	dir := filepath.Join(home, "sessions", id)
	src := filepath.Join(dir, "terminal", "journal")
	dst := filepath.Join(home, "terminal", id, "terminal", "journal")
	requireOK(t, os.MkdirAll(filepath.Dir(src), 0700))
	header, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
	data := []byte{0, 1, 255}
	requireOK(t, os.WriteFile(src, data, 0600))
	s, err := OpenStoredID(home, repo, id)
	requireOK(t, err)
	requireOK(t, s.Close())
	requireOK(t, os.WriteFile(dst, []byte{0, 1, 0}, 0600))
	_, err = ConvertLegacySessions(home)
	requireOK(t, err)
	_, err = os.Stat(src)
	requireOK(t, err)
	requireOK(t, os.WriteFile(dst, data, 0600))
	_, err = ConvertLegacySessions(home)
	requireOK(t, err)
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Fatal("expected verified source to be removed", err)
	}
	got, err := os.ReadFile(dst)
	requireOK(t, err)
	if !bytes.Equal(got, data) {
		t.Fatalf("terminal archive contains %x", got)
	}
}

func TestConversionPreservesSourceWithInvalidTimestamps(t *testing.T) {
	for _, times := range [][2]int64{{-1, 2}, {5, 4}} {
		root, repo := t.TempDir(), t.TempDir()
		const id = "LegacyClock1"
		dir := filepath.Join(root, "sessions", id)
		requireOK(t, os.MkdirAll(dir, 0700))
		h := legacyFixtureHeader(id, repo)
		h.Created, h.Updated = times[0], times[1]
		header, err := json.Marshal(h)
		requireOK(t, err)
		path := filepath.Join(dir, "session.json")
		requireOK(t, os.WriteFile(path, header, 0600))
		requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
		report, err := ConvertLegacySessions(root)
		requireOK(t, err)
		if report.Converted != 0 || report.Unreadable != 1 || len(report.Skipped) != 1 || report.Skipped[0].Reason != "session.json InvalidSessionMetadata" {
			t.Fatal(times, report)
		}
		after, err := os.ReadFile(path)
		requireOK(t, err)
		if !bytes.Equal(after, header) {
			t.Fatalf("conversion changed the source header for timestamps %v", times)
		}
	}
}

func TestLegacyTimestamp(t *testing.T) {
	for raw, want := range map[string]int64{
		`1792257546039`: 1792257546039, `"+01"`: 1, `"1__000"`: 1000,
		`"9223372036854775807.0"`: 9223372036854775807, `1.792257546039e12`: 1792257546039,
		`"0x1.0p4"`: 16, `"1e-99999999999999999999"`: 0,
	} {
		got, err := legacyTimestamp(json.RawMessage(raw))
		if err != nil || got != want {
			t.Errorf("%s: got %d, %v; want %d", raw, got, err, want)
		}
	}
	for _, raw := range []string{"", "null", "false", "1.5", `"1.0p1"`, `"0b1.0"`, `"9223372036854775808"`, `"1e99999999999999999999"`} {
		if _, err := legacyTimestamp(json.RawMessage(raw)); err != errInvalidLegacyMetadata {
			t.Errorf("%q: expected invalid metadata, got %v", raw, err)
		}
	}
}

func TestConvertedJournalActivity(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "LegacyClock2"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header := `{"schema_version":4,"subagent_child":false,"provider":"gateway","model":"fixture","effort":"auto","fast_mode":false,"conversation_language":"en","id":"LegacyClock2","created_at_ms":"1e2","updated_at_ms":"9_000","origin_workspace_root":` + strconv.Quote(repo) + `,"workspace_root":` + strconv.Quote(repo) + `}`
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), []byte(header), 0600))
	events := `{"schema_version":3,"seq":1,"timestamp_ms":301,"event":{"user":{"text":"read","images":[]}}}
{"schema_version":3,"seq":2,"timestamp_ms":300,"event":{"assistant":{"text":"done"}}}
{"schema_version":3,"seq":3,"timestamp_ms":300,"event":{"turn_completed":{"files":[]}}}
`
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(events), 0600))
	report, err := ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 1 {
		t.Fatal(report)
	}
	detail, err := Inspect(root, repo, id, 0)
	requireOK(t, err)
	if detail.Created != 100 || detail.Updated != 301 {
		t.Fatalf("converted timestamps = %d, %d", detail.Created, detail.Updated)
	}
}

func TestConversionRejectsMalformedV4Metadata(t *testing.T) {
	const id = "IerT7Kltrcr8"
	const metadataError = "session.json InvalidSessionMetadata"
	for _, tc := range []struct {
		name, key string
		value     any
		reason    string
	}{
		{"missing fast mode", "fast_mode", nil, metadataError},
		{"null fast mode", "fast_mode", json.RawMessage("null"), metadataError},
		{"empty effort", "effort", "", metadataError},
		{"malformed effort", "effort", "a level", metadataError},
		{"unknown provider", "provider", "chat", metadataError},
		{"unknown field", "unexpected", true, metadataError},
		{"invalid language", "conversation_language", " en", metadataError},
		{"empty title", "title", "", metadataError},
		{"missing marker", "subagent_child", nil, "its subagent marker can't be read (InvalidSessionFormat)"},
		{"different session", "id", "another", "session.json names another session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			requireOK(t, os.CopyFS(root, os.DirFS("../../testdata/legacy-session")))
			path := filepath.Join(root, "sessions", id, "session.json")
			raw, err := os.ReadFile(path)
			requireOK(t, err)
			var header map[string]any
			requireOK(t, json.Unmarshal(raw, &header))
			if tc.value == nil {
				delete(header, tc.key)
			} else {
				header[tc.key] = tc.value
			}
			raw, err = json.Marshal(header)
			requireOK(t, err)
			requireOK(t, os.WriteFile(path, raw, 0600))
			report, err := ConvertLegacySessions(root)
			requireOK(t, err)
			if report.Converted != 0 || report.Unreadable != 1 || len(report.Skipped) != 1 || report.Skipped[0].Reason != tc.reason {
				t.Fatal(report)
			}
			after, err := os.ReadFile(path)
			requireOK(t, err)
			if !bytes.Equal(raw, after) {
				t.Fatal("conversion changed the source header")
			}
		})
	}
}

func TestConvertIncompleteLegacySession(t *testing.T) {
	const id = "IerT7Kltrcr8"
	for _, tc := range []struct {
		name, file, contents, reason string
		remove                       bool
	}{
		{name: "missing header", file: "session.json", remove: true},
		{name: "missing events", file: "events.jsonl", remove: true},
		{name: "invalid header", file: "session.json", contents: "{", reason: "session.json is not valid JSON"},
		{name: "invalid JSON", file: "events.jsonl", contents: "\n", reason: "events.jsonl line 1 is not valid JSON"},
		{name: "invalid frame", file: "events.jsonl", contents: "{}\n", reason: "events.jsonl line 1 is not a valid event"},
		{name: "out of order", file: "events.jsonl", contents: "{\"schema_version\":3,\"seq\":2,\"timestamp_ms\":0,\"event\":{\"user\":{\"text\":\"x\",\"images\":[]}}}\n", reason: "events.jsonl line 1 is out of order"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			repo := t.TempDir()
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			meta := legacyFixtureHeader(id, repo)
			header, err := json.Marshal(meta)
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
			requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
			path := filepath.Join(dir, tc.file)
			if tc.remove {
				requireOK(t, os.Remove(path))
			} else {
				requireOK(t, os.WriteFile(path, []byte(tc.contents), 0600))
			}
			report, err := ConvertLegacySessions(root)
			requireOK(t, err)
			switch {
			case tc.reason != "":
				if report.Converted != 0 || report.Unreadable != 1 || len(report.Skipped) != 1 || report.Skipped[0].Reason != tc.reason {
					t.Fatal(report)
				}
				_, err := os.Stat(path)
				requireOK(t, err)
			case tc.file == "events.jsonl":
				if report.Converted != 1 || report.Unreadable != 0 {
					t.Fatal(report)
				}
				state, err := readSnapshot(root, repo, id)
				requireOK(t, err)
				if len(state.Messages) != 0 || state.Title != meta.Title {
					t.Fatalf("unexpected converted session: title %q, %d messages", state.Title, len(state.Messages))
				}
			default:
				if report.Unreadable != 0 || report.Converted != 0 || len(report.Skipped) != 0 {
					t.Fatal(report)
				}
				_, err := os.Stat(filepath.Join(dir, "events.jsonl"))
				requireOK(t, err)
			}
		})
	}
}

func TestConvertEarlierEventSchemas(t *testing.T) {
	const id = "IerT7Kltrcr8"
	for _, version := range []string{"1", "2", "omitted"} {
		t.Run(version, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			header, err := json.Marshal(legacyFixtureHeader(id, repo))
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
			path := filepath.Join(dir, "events.jsonl")
			events, err := os.ReadFile(filepath.Join("../../testdata/legacy-session/sessions", id, "events.jsonl"))
			requireOK(t, err)
			field := ""
			if version != "omitted" {
				field = `"schema_version":` + version + ","
			}
			events = bytes.ReplaceAll(events, []byte(`"schema_version":3,`), []byte(field))
			requireOK(t, os.WriteFile(path, events, 0600))
			report, err := ConvertLegacySessions(root)
			requireOK(t, err)
			if report.Converted != 1 || report.Unreadable != 0 {
				t.Fatal(report)
			}
			state, err := readSnapshot(root, repo, id)
			requireOK(t, err)
			if len(state.Messages) == 0 || state.Messages[0].Content != "CONV_FIRST" {
				t.Fatal("missing first user message from converted journal")
			}
		})
	}
}

func TestConvertMissingLegacyToolOutput(t *testing.T) {
	const id = "LegacyOutput"
	const handle = "result-read_file-0000000000000000-0000000000000000.txt"
	const journal = `{"seq":1,"timestamp_ms":1,"event":{"user":{"text":"read it"}}}
{"seq":2,"timestamp_ms":2,"event":{"tool_call":{"call_id":"c","tool_name":"read_file","arguments_json":"{}"}}}
{"seq":3,"timestamp_ms":3,"event":{"tool_result":{"call_id":"c","tool_name":"read_file","status":"success","stored_bytes":5,"artifact_ref":"` + handle + `","completeness":"complete"}}}
{"seq":4,"timestamp_ms":4,"event":{"turn_completed":{}}}
`
	for _, name := range []string{"missing", "different contents"} {
		t.Run(name, func(t *testing.T) {
			present := name == "different contents"
			root, repo := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(filepath.Join(dir, "tool-results"), 0700))
			header, err := json.Marshal(legacyFixtureHeader(id, repo))
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
			requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(journal), 0600))
			path := filepath.Join(dir, "tool-results", handle)
			if present {
				requireOK(t, os.WriteFile(path, []byte("other"), 0600))
			}
			report, err := ConvertLegacySessions(root)
			requireOK(t, err)
			if report.Converted != 1 || report.Unreadable != 0 {
				t.Fatal(report)
			}
			if present {
				body, err := os.ReadFile(path)
				requireOK(t, err)
				if string(body) != "other" || len(report.LeftOut) != 1 || report.LeftOut[0].File != "tool-results/"+handle {
					t.Fatal(report)
				}
			} else {
				_, err := os.Lstat(dir)
				if len(report.LeftOut) != 0 || !os.IsNotExist(err) {
					t.Fatalf("missing output: report %+v, legacy folder stat %v", report, err)
				}
			}
			detail, err := Inspect(root, repo, id, 0)
			requireOK(t, err)
			if len(detail.History) != 1 || detail.History[0].Execution.Steps[0].Results[0].Handle != handle {
				t.Fatal(detail)
			}
		})
	}
}

func TestConvertReportsRetainedFXChild(t *testing.T) {
	const id = "LegacyHelper"
	for _, tc := range []struct{ name, record, reason string }{
		{"restored", "", "fx converted it already, so anything an older fx added since stays only in this folder"},
		{"single file", `{"left_out":[{"file":"terminal/link","cause":"not_regular"}]}`, "fx converted it already without terminal/link, so this folder keeps it"},
		{"partial list", `{"left_out_total":33,"left_out":[{"file":"one","cause":"too_deep"}]}`, "fx converted it already without 33 of its files, so this folder keeps them"},
		{"unnamed", `{"left_out_total":1}`, "fx converted it already without 1 of its files, so this folder keeps them"},
		{"corrupt", "", "fx can't read its converted copy (Corrupt), so this folder stays as it is"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(filepath.Join(dir, "subagent"), 0700))
			header := legacyFixtureHeader(id, repo)
			// Exercise both explicit and discovered identities, including the older control file.
			header.Child = tc.name != "restored" && tc.name != "partial list"
			raw, err := json.Marshal(header)
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), raw, 0600))
			marker := "owner.json"
			if tc.name == "partial list" {
				marker = "control.json"
			}
			requireOK(t, os.WriteFile(filepath.Join(dir, "subagent", marker), []byte(`{"parent_id":"LegacyParent"}`), 0600))
			rows, err := readLegacyCatalog(context.Background(), filepath.Dir(dir), nil)
			requireOK(t, err)
			if len(rows) != 0 {
				t.Fatalf("managed child visible in root catalog: %+v", rows)
			}
			var records []string
			if tc.record != "" {
				records = append(records, `"kind":"set","key":"v1_source","value":`+tc.record)
			}
			fxFamilyFixture(t, root, repo)(id, "child", `,"parent":"LegacyParent"`, records...)
			if tc.name == "corrupt" {
				requireOK(t, os.WriteFile(filepath.Join(root, "sessions", "v2", id, "log.jsonl"), []byte("not a log\n"), 0600))
			}
			report, err := ConvertLegacySessions(root)
			requireOK(t, err)
			if report.Converted != 0 || len(report.Skipped) != 0 || !reflect.DeepEqual(report.Kept, []KeptSession{{id, tc.reason}}) {
				t.Fatalf("%+v", report)
			}
			retained, err := os.ReadFile(filepath.Join(dir, "session.json"))
			requireOK(t, err)
			if !bytes.Equal(retained, raw) {
				t.Fatal("legacy header changed")
			}
		})
	}
}

func TestConversionRetainsRootWithUnreadableFXCopy(t *testing.T) {
	for _, tc := range []struct{ name, reason string }{
		{"corrupt", "the new store can't read its copy (Corrupt)"},
		{"directory", "the new store can't read its copy (Io)"},
		{"missing", "the session LegacyParent was deleted from the new store"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "LegacyParent"
			dir := filepath.Join(root, "sessions", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			raw, err := json.Marshal(legacyFixtureHeader(id, repo))
			requireOK(t, err)
			requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), raw, 0600))
			fxFamilyFixture(t, root, repo)(id, "root", "")
			log := filepath.Join(root, "sessions", "v2", id, "log.jsonl")
			requireOK(t, os.Remove(log))
			switch tc.name {
			case "directory":
				requireOK(t, os.Mkdir(log, 0700))
			case "corrupt":
				requireOK(t, os.WriteFile(log, []byte("not a log\n"), 0600))
			}
			report, err := ConvertLegacySessions(root)
			requireOK(t, err)
			if report.Unreadable != 1 || report.Converted != 0 || !reflect.DeepEqual(report.Skipped, []ConversionIssue{{id, "InvalidSessionFormat", tc.reason}}) {
				t.Fatalf("%+v", report)
			}
			retained, err := os.ReadFile(filepath.Join(dir, "session.json"))
			requireOK(t, err)
			if !bytes.Equal(retained, raw) {
				t.Fatal("legacy header changed")
			}
		})
	}
}

func TestEmptyLegacyConversionCatalogAndTranscript(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const id = "LegacyEmpty1"
	dir := filepath.Join(home, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header := legacyFixtureHeader(id, repo)
	header.Updated = header.Created
	raw, err := json.Marshal(header)
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), raw, 0600))
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), nil, 0600))
	report, err := ConvertLegacySessions(home)
	requireOK(t, err)
	if report.Converted != 1 {
		t.Fatal(report)
	}
	page, err := SavedPage(home, repo, false, 10, "")
	requireOK(t, err)
	if len(page.Sessions) != 1 || page.Sessions[0].ID != id || page.Sessions[0].Turns != 1 {
		t.Fatalf("converted catalog: %+v", page)
	}
	detail, err := Inspect(home, repo, id, 0)
	requireOK(t, err)
	if detail.Total != 0 || len(detail.History) != 0 {
		t.Fatalf("unexpected transcript: %+v", detail)
	}
}

// A converted fx journal records one workspace. Its original directory is
// the one saved at conversion, even when a later resume rebinds the session.
func TestConvertedWorkspaceAfterMove(t *testing.T) {
	// Windows can spell a temporary directory with an 8.3 alias. Use the
	// same canonical launch path as the session opener on every platform.
	workspaceDir := func(t *testing.T) string {
		t.Helper()
		dir, err := filepath.EvalSymlinks(t.TempDir())
		requireOK(t, err)
		return dir
	}
	for _, mode := range []string{"bulk", "resume", "rebind"} {
		t.Run(mode, func(t *testing.T) {
			home, original, saved := t.TempDir(), workspaceDir(t), workspaceDir(t)
			const id = "IerT7Kltrcr8"
			requireOK(t, os.CopyFS(home, os.DirFS("../../testdata/legacy-session")))
			path := filepath.Join(home, "sessions", id, "session.json")
			raw, err := os.ReadFile(path)
			requireOK(t, err)
			var fields map[string]any
			requireOK(t, json.Unmarshal(raw, &fields))
			fields["origin_workspace_root"], fields["workspace_root"] = original, saved
			raw, err = json.Marshal(fields)
			requireOK(t, err)
			requireOK(t, os.WriteFile(path, raw, 0600))
			check := func(workspace, origin string) {
				t.Helper()
				page, err := SavedPage(home, workspace, false, 10, "")
				requireOK(t, err)
				if len(page.Sessions) != 1 || page.Sessions[0].ID != id || page.Sessions[0].Origin != origin || page.Sessions[0].Workspace != workspace || page.Sessions[0].Turns != 2 {
					t.Fatalf("unexpected catalog %+v", page)
				}
			}
			check(saved, original)
			repo := saved
			if mode == "bulk" {
				report, err := ConvertLegacySessions(home)
				requireOK(t, err)
				if report.Converted != 1 {
					t.Fatal(report)
				}
				check(saved, saved)
			} else if mode == "rebind" {
				repo = workspaceDir(t)
			}
			s, err := OpenID(home, repo, id)
			requireOK(t, err)
			if !s.InOriginalWorkspace(saved) || s.InOriginalWorkspace(original) || filepath.Base(filepath.Dir(s.TranscriptPath())) != repositoryKey(saved) {
				t.Errorf("converted session stored at %s", s.TranscriptPath())
			}
			requireOK(t, s.Close())
			check(repo, saved)
			s, err = OpenWorkspaceID(home, repo, id)
			requireOK(t, err)
			requireOK(t, s.Close())
			detail, err := Inspect(home, repo, id, 0)
			requireOK(t, err)
			if len(detail.History) != 2 {
				t.Fatalf("lost turns: %+v", detail)
			}
		})
	}
}

func TestInlineCatalogAndForkMetadata(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "InlineMoved1"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	data := `{"schema_version":2,"id":"InlineMoved1","created_at_ms":1,"updated_at_ms":2,"workspace_root":` + strconv.Quote(repo) + `,"conversation_language":"ja","history_len":1,"title":"ignored","context_history_start":0,"history":[{"kind":"assistant","user":{"text":"hi","images":[]},"assistant":"hello"}]}`
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), []byte(data), 0600))
	page, err := SavedPage(root, repo, false, 10, "")
	requireOK(t, err)
	raw, err := json.Marshal(page)
	requireOK(t, err)
	if !bytes.Contains(raw, []byte(`"origin_workspace_root":null`)) || !bytes.Contains(raw, []byte(`"title":"Untitled session"`)) {
		t.Error(string(raw))
	}
	if len(page.Sessions) != 1 {
		t.Fatal(page)
	}
	raw, err = json.Marshal(page.Sessions[0].JSONFields("session_summary"))
	requireOK(t, err)
	if !bytes.Contains(raw, []byte(`"origin_workspace_root":null`)) || !bytes.Contains(raw, []byte(`"kind":"session_summary"`)) {
		t.Fatal(string(raw))
	}
	report, err := ConvertLegacySessions(root)
	requireOK(t, err)
	if report.Converted != 1 {
		t.Fatal(report)
	}
	fork, err := ForkID(root, repo, id)
	requireOK(t, err)
	page, err = SavedPage(root, repo, false, 10, "")
	requireOK(t, err)
	if len(page.Sessions) != 2 {
		t.Fatal(page)
	}
	for _, row := range page.Sessions {
		title, language := "hi", "ja"
		if row.ID == fork.ForkID {
			title, language = "hi (fork)", "und"
		}
		if row.Title != title || row.Language != language || row.Origin != repo {
			t.Errorf("unexpected summary %+v", row)
		}
	}
}
