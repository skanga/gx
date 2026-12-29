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
)

func TestInspectSessionCLI(t *testing.T) {
	profile, repo, other := t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{repo, other} {
		if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	s, err := session.Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	appendMessage := func(role, text string) {
		t.Helper()
		if err := s.Append(model.Message{Role: role, Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{"one", "two", "three"} {
		appendMessage("user", text)
		appendMessage("assistant", "answer "+text)
	}
	appendMessage("user", "ongoing")
	files, err := filepath.Glob(filepath.Join(profile, "sessions", "*", s.ID()+".json"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	before, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	command := func(dir string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "session"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile)
		b, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatal(err, string(b))
		}
		return string(b)
	}
	var detail session.Detail
	raw := command(other, "--id="+s.ID(), "--tail=2", "--json")
	if err = json.Unmarshal([]byte(raw), &detail); err != nil || detail.Total != 3 || detail.First != 2 || len(detail.History) != 2 || detail.History[0].User.Text != "two" || detail.History[1].Assistant == nil || *detail.History[1].Assistant != "answer three" {
		t.Fatal(raw, err)
	}
	text := command(repo, "last", "--tail", "1")
	if !strings.Contains(text, "[turn 3]\n[user]\nthree\n[assistant]\nanswer three") || strings.Contains(text, "ongoing") {
		t.Fatal(text)
	}
	if raw := command(repo, "last", "--json"); !strings.Contains(raw, `"kind":"session_summary"`) {
		t.Fatal(raw)
	}
	after, err := os.ReadFile(files[0])
	if err != nil || string(after) != string(before) {
		t.Fatal("inspection changed snapshot", err)
	}
	calls := []model.Call{{ID: "earlier", Name: "read_file"}, {ID: "held", Name: "shell"}}
	if err = s.Append(model.Message{Role: "assistant", Calls: calls}); err != nil {
		t.Fatal(err)
	}
	if err = s.Start(calls[0], "allowed"); err != nil {
		t.Fatal(err)
	}
	if err = s.Finish("earlier", "completed", "one\r\ntwo\tthree\x1b[2J\n", nil); err != nil {
		t.Fatal(err)
	}
	if err = s.Start(calls[1], "allowed"); err != nil {
		t.Fatal(err)
	}
	if err = s.MarkInterrupted(""); err != nil {
		t.Fatal(err)
	}
	raw = command(repo, s.ID(), "--tail", "1", "--json")
	if !strings.Contains(raw, `"assistant":null`) || !strings.Contains(raw, `"tool_call":{"id":"held","name":"shell"`) || !strings.Contains(raw, `"completed_tool_names":["read_file"]`) {
		t.Fatal(raw)
	}
	text = command(repo, s.ID(), "--tail", "1")
	for _, want := range []string{"one\ntwo\tthree\\x1b[2J\n", "[interrupted]\ntool_call_id: held\ntool_name: shell\ncompleted_tools: read_file\n"} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
}

func TestSessionForkCLI(t *testing.T) {
	profile, repo, other := t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{repo, other} {
		if err := os.Mkdir(filepath.Join(dir, ".git"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	s, err := session.Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	child, err := s.OpenChild("helper")
	if err != nil {
		t.Fatal(err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}

	for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "finished"}, {Role: "user", Content: "pending"}} {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	run := func(dir string, status int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "session", "fork"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile, "GX_PROVIDER=unavailable")
		var stdout, stderr strings.Builder
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status {
			t.Fatalf("%v: %s %s", args, stdout.String(), stderr.String())
		}
		if stdout.Len() > 0 && stderr.Len() > 0 {
			t.Fatalf("unexpected stderr %s", stderr.String())
		}
		if stdout.Len() == 0 {
			return stderr.String()
		}
		return stdout.String()
	}
	var fork session.ForkResult
	out := run(other, 0, "--id="+s.ID(), "--json")
	if json.Unmarshal([]byte(out), &fork) != nil || fork.SourceID != s.ID() || fork.ForkID == s.ID() || fork.Turns != 1 || fork.CopiedAgents != 1 {
		t.Fatal(out)
	}
	resumed, err := session.OpenID(profile, repo, fork.ForkID)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if got := resumed.Messages(); len(got) != 2 || got[1].Content != "finished" {
		t.Fatal(got)
	}
	for _, tc := range []struct {
		args []string
		exit int
		code string
	}{
		{[]string{"missing-session", "--json"}, 1, "SessionNotFound"},
		{[]string{"last/reviewer", "--json"}, 1, "InvalidSessionId"},
		{[]string{"--id", "..", "--json"}, 1, "InvalidSessionId"},
		{[]string{"--id", ".hidden", "--json"}, 1, "InvalidSessionId"},
		{[]string{"--id", "a.b", "--json"}, 1, "SessionNotFound"},
		{[]string{"--id", strings.Repeat("a", 256), "--json"}, 1, "InvalidSessionId"},
		{[]string{"--id", "v2", "--json"}, 1, "SessionNotFound"},
		{[]string{"last", "--json"}, 1, "NoSavedSessions"},
		{[]string{"--id", "last", "--json"}, 1, "SessionNotFound"},
		{[]string{"id", "--tail", "5", "--json"}, 2, "InvalidSessionForkArgs"},
	} {
		out := run(other, tc.exit, tc.args...)
		var failure struct{ Kind, Code, Error string }
		if json.Unmarshal([]byte(out), &failure) != nil || failure.Kind != "session" || failure.Code != tc.code || failure.Error == "" {
			t.Fatal(out)
		}
	}
	if got := run(repo, 2); !strings.Contains(got, "session fork <last|id>|--id <id> [--json]") {
		t.Fatal(got)
	}
	if got := run(repo, 0, "last"); !strings.Contains(got, "history_turns: 1\ncopied_agents: 1\nresume: gx --resume ") {
		t.Fatal(got)
	}
	if err := s.Append(model.Message{Role: "tool", Content: "image", ToolImageHandle: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "assistant", Content: "done"}); err != nil {
		t.Fatal(err)
	}
	if got := run(repo, 0, s.ID()); !strings.Contains(got, "warning: some side files could not be copied\nresume: gx --resume ") {
		t.Fatal(got)
	}
}

func TestDashSessionID(t *testing.T) {
	const id = "-_u88j00skyI"
	for _, args := range [][]string{{id, "--json"}, {"--json", id}, {"--id", id, "--json"}, {"--json", "--", id}} {
		target, err := parseSessionTarget(args)
		if err != nil || target.id != id || !target.asJSON {
			t.Fatalf("%q: %+v %v", args, target, err)
		}
	}
	if _, err := parseSessionTarget([]string{"--jsno"}); err == nil {
		t.Fatal("accepted a misspelled long option")
	}
	if _, err := sessionArgs([]string{id}, "sessions"); err == nil {
		t.Fatal("accepted an unknown flag for session listing")
	}
}

func TestSessionArgumentErrors(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "unused-profile")
	cases := []struct {
		args    []string
		message string
	}{
		{[]string{"session", "last", "--tail", "0"}, "--tail takes a whole number from 1 to 1000, not 0"},
		{[]string{"session", "last", "--tail=1001"}, "--tail takes a whole number from 1 to 1000, not 1001"},
		{[]string{"session", "last", "--tail", "abc"}, "--tail takes a whole number from 1 to 1000, not abc"},
		{[]string{"session", "last", "--tail", "-1"}, "--tail takes a whole number from 1 to 1000, not -1"},
		{[]string{"session", "last", "--id=other"}, "invalid arguments"},
		{[]string{"sessions", "--limit=5", "--live"}, "--live lists every live session, so it takes no --limit"},
		{[]string{"sessions", "--live", "--cursor", "v1:1:example-session"}, "--live lists every live session, so it takes no --cursor"},
		{[]string{"sessions", "convert", "--all"}, "invalid arguments"},
		{[]string{"sessions", "convert", "--limit=0"}, "--limit takes a whole number from 1 to 100, not 0"},
		{[]string{"sessions", "convert", "--limt"}, "unknown flag --limt (did you mean --limit?)"},
		{[]string{"sessions", "--limit=abc"}, "--limit takes a whole number from 1 to 100, not abc"},
		{[]string{"sessions", "--cursor=bad"}, "invalid arguments"},
		{[]string{"sessions", "--cursor=v1:+1:example"}, "invalid arguments"},
		{[]string{"sessions", "--cursor=bad", "--cursor=v1:1:a"}, "invalid arguments"},
		{[]string{"sessions", "--live", "--cursor=v1:1:a", "--limit=2"}, "--live lists every live session, so it takes no --cursor"},
		{[]string{"sessions", "--limit=0", "--unknown"}, "unknown flag --unknown"},
		{[]string{"sessions", "--limit=0", "--all=x"}, "--all doesn't take a value"},
		{[]string{"sessions", "--cursor=bad", "--limit=0"}, "--limit takes a whole number from 1 to 100, not 0"},
		{[]string{"sessions", "--limit=1\t2"}, "--limit takes a whole number from 1 to 100, not 1\\x092"},
		{[]string{"session", "last", "--tail=1\u202e"}, "--tail takes a whole number from 1 to 1000, not 1\\u{202e}"},
	}
	for _, tc := range cases {
		for _, jsonOutput := range []bool{false, true} {
			args := append([]string{"-test.run=^TestAskProcess$", "--"}, tc.args...)
			if jsonOutput {
				args = append(args, "--json")
			}
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = append(os.Environ(), "GX_HOME="+profile, "GX_ASK_CHILD=1")
			var out, diag strings.Builder
			cmd.Stdout = &out
			cmd.Stderr = &diag
			cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != 2 {
				t.Fatalf("%v: %v, %s %s", args, cmd.ProcessState, out.String(), diag.String())
			}
			if !jsonOutput {
				if out.Len() != 0 || diag.Len() == 0 || tc.message != "invalid arguments" && !strings.Contains(diag.String(), tc.message) {
					t.Fatalf("%v: %s %s", args, out.String(), diag.String())
				}
				continue
			}
			code := "InvalidSessionDetailArgs"
			if tc.args[0] == "sessions" {
				code = "InvalidLocalSurfaceArgs"
			}
			var got struct{ Kind, Code, Error string }
			if diag.Len() != 0 || json.Unmarshal([]byte(out.String()), &got) != nil || got.Kind != tc.args[0] || got.Code != code || got.Error != tc.message {
				t.Fatalf("%v: %s %s", args, out.String(), diag.String())
			}
		}
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("unexpected profile: %v", err)
	}
}

func TestInspectNamedChildCLI(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	parent, err := session.Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	var id string
	for _, answer := range []string{"first reply", "second reply"} {
		child, err := parent.OpenChild("reviewer")
		if err != nil {
			t.Fatal(err)
		}
		if id != "" && id != child.ID() {
			t.Fatal("child changed across turns")
		}
		id = child.ID()
		for _, m := range []model.Message{{Role: "user", Content: "review"}, {Role: "assistant", Content: answer}} {
			if err := child.Append(m); err != nil {
				t.Fatal(err)
			}
		}
		if err := child.Close(); err != nil {
			t.Fatal(err)
		}
	}
	address := parent.ID() + "/reviewer"
	check := func(args ...string) (string, error) {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "session"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile)
		b, err := cmd.CombinedOutput()
		return string(b), err
	}
	raw, err := check(address, "--tail", "1", "--json")
	var d session.Detail
	if err != nil || json.Unmarshal([]byte(raw), &d) != nil || d.Address != address || d.ID != id || d.Total != 2 || d.First != 2 || len(d.History) != 1 || d.History[0].Assistant == nil || *d.History[0].Assistant != "second reply" {
		t.Fatal(raw, err)
	}
	raw, err = check("--id", address, "--tail", "1")
	if err != nil || !strings.Contains(raw, "[session] "+id+"\naddress: "+address+"\n") || strings.Contains(raw, "first reply") {
		t.Fatal(raw, err)
	}
	if got, err := check(parent.ID() + "/nobody"); err == nil || got != "gx session: session "+parent.ID()+" has no agent named nobody; its agents: reviewer\n" {
		t.Fatal(got, err)
	}
	for _, tc := range []struct{ target, code, reason string }{
		{id, "SessionNotFound", "record not found"},
		{parent.ID() + "/missing", "AgentNotFound", "its agents: reviewer"},
		{address + "/helper", "AgentNotFound", "it has no agents"},
		{address + "/X", "InvalidAgentAddress", "X is not an agent name"},
		{address + "/bad\x1b\n\u202e", "InvalidAgentAddress", `bad\x1b\x0a\u{202e} is not an agent name`},
		{address + "//b/c/d", "InvalidAgentAddress", "empty agent name"},
		{address + "/X/b/c/d", "InvalidAgentAddress", "X is not an agent name"},
		{address + "/b/c/d/X", "InvalidAgentAddress", "more than 4 agents deep"},
		{parent.ID() + "//missing", "InvalidAgentAddress", "empty agent name"},
		{"/reviewer", "InvalidSessionId", "invalid session id"},
		{parent.ID() + "/a/b/c/d/e", "InvalidAgentAddress", "more than 4 agents deep"},
	} {
		raw, err := check(tc.target, "--json")
		var problem struct{ Code, Error string }
		if err == nil || json.Unmarshal([]byte(raw), &problem) != nil || problem.Code != tc.code || !strings.Contains(problem.Error, tc.reason) {
			t.Errorf("%s: %v %s", tc.target, err, raw)
		}
	}
	child, err := parent.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	grandchild, err := child.OpenChild("helper")
	if err != nil {
		t.Fatal(err)
	}
	defer grandchild.Close()
	if got, err := check(address+"/helper", "--json"); err != nil || !strings.Contains(got, grandchild.ID()) {
		t.Fatal(got, err)
	}

}

func TestInteractiveForkChildChoice(t *testing.T) {
	for _, answer := range []string{"", "n"} {
		t.Run("answer="+answer, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			src, err := session.Open(root, repo, false)
			if err != nil {
				t.Fatal(err)
			}
			child, err := src.OpenChild("reviewer")
			if err != nil {
				t.Fatal(err)
			}
			if err := child.SetChildWork("review", "failed"); err != nil {
				t.Fatal(err)
			}
			lost, err := src.OpenChild("missing")
			if err != nil {
				t.Fatal(err)
			}
			if err := lost.SetChildWork("review", "lost"); err != nil {
				t.Fatal(err)
			}
			for _, text := range []string{"first", "second"} {
				for _, m := range []model.Message{{Role: "user", Content: text}, {Role: "assistant", Content: "ok"}} {
					if err := src.Append(m); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := child.SetChildWork("", "completed"); err != nil {
				t.Fatal(err)
			}
			if err := lost.SetChildWork("", "completed"); err != nil {
				t.Fatal(err)
			}
			child.Close()
			lost.Close()
			src.Close()
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "--resume", src.ID())
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_HOME="+root, "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_API_KEY=fixture", "GX_TEST_NO_HTTP=1")
			cmd.Stdin = strings.NewReader("/fork\n2\n" + answer + "\n/quit\n")
			out, err := cmd.CombinedOutput()
			if err != nil || strings.Count(string(out), "Bring 1 subagent into the fork?") != 1 || !strings.Contains(string(out), "\nResume the original session with:\ngx --resume "+src.ID()+"\n\n") {
				t.Fatalf("%v: %s", err, out)
			}
			ids, err := session.List(root, repo)
			if err != nil || len(ids) != 2 {
				t.Fatal(ids, err)
			}
			for _, id := range ids {
				s, err := session.OpenID(root, repo, id)
				if err != nil {
					t.Fatal(err)
				}
				has := s.HasChild("reviewer")
				if id != src.ID() && s.HasChild("missing") {
					t.Fatal("fork copied a child that was lost at the selected prompt")
				}
				if has {
					work, err := s.SavedChildWork("reviewer")
					want := "failed"
					if id == src.ID() {
						want = "completed"
					}
					if err != nil || work.Outcome != want {
						t.Fatalf("child outcome = %q, want %q (error %v)", work.Outcome, want, err)
					}
				}
				s.Close()
				if has != (answer == "" || id == src.ID()) {
					t.Fatalf("source=%v, answer=%q, has child=%v", id == src.ID(), answer, has)
				}
			}
		})
	}
}

func TestSessionStoreDirectoryLinks(t *testing.T) {
	base := t.TempDir()
	dest := filepath.Join(base, "dest")
	if err := os.Mkdir(dest, 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, code string }{
		{"profile", "DurablePathUnsafe"}, {"parent", "InvalidSessionFormat"}, {"catalog", "DurablePathUnsafe"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile := filepath.Join(t.TempDir(), "profile")
			link := profile
			switch tc.name {
			case "parent":
				profile = filepath.Join(link, "profile")
			case "catalog":
				if err := os.Mkdir(profile, 0700); err != nil {
					t.Fatal(err)
				}
				link = filepath.Join(profile, "sessions")
			}
			if err := os.Symlink(dest, link); err != nil {
				t.Skip(err)
			}
			for _, args := range [][]string{{"sessions"}, {"sessions", "--live"}, {"session", "last"}, {"session", "missing"}, {"session", "fork", "xx/y"}, {"session", "recover", "missing"}} {
				argv := append([]string{"-test.run=^TestAskProcess$", "--"}, args...)
				cmd := exec.Command(os.Args[0], append(argv, "--json")...)
				cmd.Env = append(os.Environ(), "GX_HOME="+profile, "GX_ASK_CHILD=1")
				var out, diag strings.Builder
				cmd.Stdout, cmd.Stderr = &out, &diag
				err := cmd.Run()
				var got struct{ Kind, Code string }
				if err == nil || cmd.ProcessState.ExitCode() != 1 || diag.Len() != 0 || json.Unmarshal([]byte(out.String()), &got) != nil || got.Kind != args[0] || got.Code != tc.code {
					t.Fatalf("%v: %v %s%s", args, err, out.String(), diag.String())
				}
			}
		})
	}
}

func TestSessionReadDiagnostics(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(args []string, want string, status int) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root, "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_API_KEY=fixture", "GX_TEST_NO_HTTP=1")
		cmd.Dir = repo
		b, err := cmd.CombinedOutput()
		if err == nil || cmd.ProcessState.ExitCode() != status || string(b) != want {
			t.Fatalf("%v: %v %q, want %q", args, err, b, want)
		}
	}
	run([]string{"session", "last"}, "gx session: no saved sessions for this workspace\n", 1)
	run([]string{"--resume", "last"}, "gx: no saved sessions for this workspace.\n", 1)
	run([]string{"session", "resume", "missing"}, "gx: saved session not found.\n", 1)
	run([]string{"session", "last", "--tail=0"}, "gx session: --tail takes a whole number from 1 to 1000, not 0\nusage: "+sessionUsage+"\n", 2)
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Append(model.Message{Role: "user", Content: "hello"}); err != nil {
		t.Fatal(err)
	}
	run([]string{"--resume", s.ID()}, "gx: another gx process may be using this session (running or suspended); check other terminals or run jobs, then use fg or quit that process\n", 1)
	s.Close()
	files, err := filepath.Glob(filepath.Join(root, "sessions", "*", s.ID()+".json"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	data, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(files[0], append(data, []byte("{}")...), 0600); err != nil {
		t.Fatal(err)
	}
	run([]string{"session", s.ID()}, "gx session: record is corrupt; run `gx doctor` for recovery guidance\n", 1)
	run([]string{"--resume", s.ID()}, "gx: saved session is unreadable. Run `gx doctor`; if it is recoverable, use `gx session recover <id>`.\n", 1)
	var state map[string]any
	if err = json.Unmarshal(data, &state); err != nil {
		t.Fatal(err)
	}
	state["Version"] = 2
	data, err = json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(files[0], data, 0600); err != nil {
		t.Fatal(err)
	}
	run([]string{"session", s.ID()}, "gx session: record uses an unsupported session version\n", 1)
	run([]string{"session", "fork", s.ID()}, "gx session: record uses an unsupported session version\n", 1)
	run([]string{"session", "recover", s.ID()}, "gx session: record uses an unsupported session version\n", 1)
	run([]string{"--resume", s.ID()}, "gx: saved session uses an unsupported version and cannot be resumed by this gx build.\n", 1)
}

func TestRecoveryCopiesVerifiedToolImages(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	source, err := session.Open(root, repo, false)
	check(err)
	defer source.Close()
	call := model.Call{ID: "read", Name: "read_file", Arguments: `{"path":"one.gif"}`}
	img := model.Image{Name: "one.gif", MediaType: "image/gif", Base64: "R0lGODlhAQABAA=="}
	check(source.Append(model.Message{Role: "user", Content: "describe the image"}))
	check(source.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
	check(source.Start(call, "approved"))
	check(source.FinishRead(call.ID, "completed", "attached", true, &img))
	check(source.Append(model.Message{Role: "assistant", Content: "done"}))
	check(source.Close())
	files, err := filepath.Glob(filepath.Join(root, "sessions", "*", source.ID()+".json"))
	check(err)
	if len(files) != 1 {
		t.Fatal(files)
	}
	data, err := os.ReadFile(files[0])
	check(err)
	damaged := append(data, []byte("broken tail")...)
	check(os.WriteFile(files[0], damaged, 0600))
	images, err := filepath.Glob(filepath.Join(root, "session-files", source.ID(), "images", "*"))
	check(err)
	if len(images) != 1 {
		t.Fatal(images)
	}
	for _, condition := range []string{"intact", "changed", "missing"} {
		status, exit := "recovered", 0
		switch condition {
		case "changed":
			check(os.WriteFile(images[0], []byte("changed"), 0600))
		case "missing":
			check(os.Remove(images[0]))
		}
		if condition != "intact" {
			status, exit = "recovered_with_unverified_artifacts", 1
		}
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "session", "recover", source.ID(), "--json")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root)
		var stdout, stderr strings.Builder
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		err := cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exit || stderr.Len() != 0 {
			t.Fatalf("%s: %v %s%s", condition, err, stdout.String(), stderr.String())
		}
		var result session.RecoveryResult
		check(json.Unmarshal([]byte(stdout.String()), &result))
		if result.Status != status || result.Turns != 1 || result.SourceID != source.ID() || result.RecoveredID == source.ID() {
			t.Fatal(result)
		}
		dst, err := session.OpenID(root, repo, result.RecoveredID)
		check(err)
		msg := dst.ContextMessages()[2]
		check(dst.Close())
		if condition == "intact" {
			if len(msg.Images) != 1 || msg.Images[0].Base64 != img.Base64 {
				t.Fatal(msg)
			}
		} else if len(msg.Images) != 0 || !strings.Contains(msg.Content, "Stored tool image unavailable") {
			t.Fatal(msg)
		}
	}
	after, err := os.ReadFile(files[0])
	check(err)
	if string(after) != string(damaged) {
		t.Fatal("recovery changed source history")
	}
}

func TestSessionCommandHelp(t *testing.T) {
	for _, args := range [][]string{
		{"session", "--help"}, {"session", "resume", "-h"}, {"session", "fork", "--help"},
		{"session", "recover", "-h"}, {"sessions", "--help"}, {"sessions", "ls", "-h"},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		want := []string{"Inspect, resume, fork, or recover saved sessions", "session resume [last|<id>|<folder>]", "gx session <id>/<agent>", "--tail <1-1000>"}
		if args[0] == "sessions" {
			want = []string{"List saved sessions for the current workspace", "List saved sessions (default)", "--cursor <cursor>", "--live"}
		}
		for _, phrase := range want {
			if err != nil || !strings.Contains(string(out), phrase) {
				t.Fatalf("%v: %v, missing %q in %s", args, err, phrase, out)
			}
		}
	}
}

func TestInspectLegacyTextSession(t *testing.T) {
	const id = "IerT7Kltrcr8"
	root := t.TempDir()
	folder := filepath.Join(root, "sessions", id)
	if err := os.MkdirAll(folder, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"session.json", "events.jsonl"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "testdata", "legacy-session", "sessions", id, name))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(folder, name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	read := func(args ...string) session.Detail {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "session", "--id", id, "--json"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root)
		data, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, data)
		}
		var d session.Detail
		if err := json.Unmarshal(data, &d); err != nil {
			t.Fatal(err)
		}
		return d
	}
	d := read()
	if d.ID != id || d.Language != "und-Latn" || d.Created != 1792257546118 || d.Updated != d.Created || d.Total != 2 || len(d.History) != 2 {
		t.Fatal(d)
	}
	first := d.History[0]
	if first.User.Text != "CONV_FIRST" || first.Assistant == nil || *first.Assistant != "CONV_FIRST_ANSWER" || first.Execution == nil || first.Execution.SchemaVersion != 3 {
		t.Fatal(first)
	}
	d = read("--tail", "1")
	if d.Total != 2 || d.First != 2 || len(d.History) != 1 || d.History[0].Kind != "interrupted" || d.History[0].Assistant == nil || *d.History[0].Assistant != "CONV_PARTIAL" {
		t.Fatal(d)
	}
	logPath := filepath.Join(folder, "events.jsonl")
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	// fx publishes only newline-terminated records, even when the final
	// object is already complete JSON.
	if err = os.WriteFile(logPath, []byte(strings.TrimSuffix(string(data), "\n")), 0600); err != nil {
		t.Fatal(err)
	}
	if got := read(); got.Total != 1 || got.History[0].User.Text != "CONV_FIRST" {
		t.Fatal(got)
	}
}

func TestInspectInterruptedSessionText(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	for _, update := range []string{"", "private runtime update"} {
		if err := s.BeginTurn(model.Message{Role: "user", Content: "fix tests", RuntimeUpdate: update}, "", false); err != nil {
			t.Fatal(err)
		}
		if err := s.RecordModelCall(model.CallRecord{Purpose: "turn", Outcome: "failed", Failure: "offline"}, nil); err != nil {
			t.Fatal(err)
		}
		if err := s.MarkInterrupted(""); err != nil {
			t.Fatal(err)
		}
	}
	var out strings.Builder
	if err := inspectSession(root, repo, sessionTarget{id: s.ID(), tail: 2}, &out); err != nil {
		t.Fatal(err)
	}
	const want = `
[turn 1]
[user]
fix tests
[interrupted]
tool: (none)

[turn 2]
[user]
fix tests
[execution]
[interrupted]
tool: (none)
`
	if !strings.HasSuffix(out.String(), want) {
		t.Fatal(out.String())
	}
}

func TestLegacySessionReadGuidance(t *testing.T) {
	const id = "IerT7Kltrcr8"
	for _, tc := range []struct{ file, contents, reason string }{
		{"session.json", "{", "session.json is not valid JSON"},
		{"session.json", "{}", "session.json can't be read in any format this fx knows (InvalidSessionFormat)"},
		{"session.json", `{"schema_version":99}`, "session.json can't be read in any format this fx knows (UnsupportedSessionSchema)"},
		{"permissions.json", "broken", "permissions.json can't be read (InvalidPermissionState)"},
	} {
		root := t.TempDir()
		dir := filepath.Join(root, "sessions", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if tc.file != "session.json" {
			header, err := os.ReadFile(filepath.Join("..", "..", "testdata", "legacy-session", "sessions", id, "session.json"))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "session.json"), header, 0600); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, tc.file), []byte(tc.contents), 0600); err != nil {
			t.Fatal(err)
		}
		want := "session " + id + " can't be read: " + tc.reason + "; run `gx doctor`"
		for _, asJSON := range []bool{false, true} {
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "session", id)
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+root)
			if asJSON {
				cmd.Args = append(cmd.Args, "--json")
			}
			var stderr strings.Builder
			cmd.Stderr = &stderr
			data, err := cmd.Output()
			if err == nil || cmd.ProcessState.ExitCode() != 1 {
				t.Fatalf("%s: %v %s", tc.file, err, data)
			}
			if asJSON {
				var got struct{ Kind, Code, Error string }
				if json.Unmarshal(data, &got) != nil || got.Kind != "session" || got.Code != "InvalidSessionFormat" || got.Error != want || stderr.Len() != 0 {
					t.Fatalf("%s: %s %s", tc.file, data, &stderr)
				}
			} else if len(data) != 0 || stderr.String() != "gx session: "+want+"\n" {
				t.Fatalf("%s: %s %s", tc.file, data, &stderr)
			}
		}
	}
}
