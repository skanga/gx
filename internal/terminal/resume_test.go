package terminal

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestExplicitResumeThenQuitPreservesLatestActivity(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	conversation := func(text string) string {
		t.Helper()
		s, err := session.Open(root, repo, false)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.Append(model.Message{Role: "user", Content: text}); err != nil {
			t.Fatal(err)
		}
		if err = s.Close(); err != nil {
			t.Fatal(err)
		}
		return s.ID()
	}
	// Activity timestamps can tie. Browse whichever session is actually older.
	first := conversation("first 👩‍💻")
	second := conversation("second 👩‍💻")
	latest, err := session.LatestSummary(root, repo)
	if err != nil {
		t.Fatal(err)
	}
	title := "first 👩‍💻"
	if latest.ID == first {
		first, second = second, first
		title = "second 👩‍💻"
	}
	placeholder, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	term := &Terminal{raw: true, Storage: root, Repo: repo, Agent: &agent.Agent{Session: placeholder}, Out: &output}
	if quit, _ := term.command("/resume " + first + " extra"); quit || term.Agent.Session != placeholder || output.String() != "Unknown command. Try /help.\r\n" {
		t.Fatalf("malformed resume changed sessions or lacked a diagnostic: %q", output.String())
	}
	output.Reset()
	if quit, _ := term.command("/resume " + first); quit || term.Agent.Session.ID() != first {
		t.Fatal("did not switch sessions")
	}
	if !strings.HasPrefix(output.String(), "\x1b[0m\x1b[2J\x1b[3J\x1b[H* session resumed: "+title+"\r\n") {
		t.Fatalf("old scrollback was not cleared before replay: %q", output.String())
	}
	if quit, _ := term.command("/quit"); !quit {
		t.Fatal("quit ignored")
	}
	if err = term.Agent.Session.Close(); err != nil {
		t.Fatal(err)
	}
	resumed, err := session.Open(root, repo, true)
	if err != nil {
		t.Fatal(err)
	}
	defer resumed.Close()
	if resumed.ID() != second {
		t.Fatal("browsing reordered sessions", resumed.ID())
	}
}

func TestResumedTitlePreservesJoinedEmojiAndEscapesTerminalControls(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	if _, _, err := s.Rename("Repair 👩‍💻 \u009b31m"); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	term := &Terminal{Agent: &agent.Agent{Session: s}, Out: &output}
	term.showSessionNotice("resumed")
	if got := output.String(); got != "* session resumed: Repair 👩‍💻 \\u{009b}31m\n" {
		t.Fatalf("resume notice: %q", got)
	}
}

func TestFailedResumePreservesTargetConnection(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	target, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := target.SetModel("codex", "original"); err != nil {
		t.Fatal(err)
	}
	if err := target.Append(model.Message{Role: "user", Content: "saved prompt"}); err != nil {
		t.Fatal(err)
	}
	current := session.NewEphemeral(repo)
	client := &provider.Client{Protocol: "chat", Model: "active"}
	joinErr := errors.New("could not join subagent")
	term := &Terminal{
		Agent:            &agent.Agent{Session: current, Provider: client},
		ExplicitProvider: "chat", Model: "active", profileModel: "active",
		joinForSessionSwitch: func() (int, error) { return 0, joinErr },
	}
	if err := term.switchSession(target); !errors.Is(err, joinErr) {
		t.Fatalf("switch returned %v", err)
	}
	if term.Agent.Session != current || term.Agent.Provider != client || term.Model != "active" {
		t.Fatal("failed switch replaced the active session or model")
	}
	reopened, err := session.OpenID(root, repo, target.ID())
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.SavedConnection() != "codex" || reopened.SavedModel("codex") != "original" {
		t.Fatal("failed switch changed the saved provider or model")
	}
}

func TestResumeAcrossProvidersKeepsLaunchOverrides(t *testing.T) {
	repo, root := t.TempDir(), t.TempDir()
	chat := &provider.Client{Protocol: "chat"}
	codex := &provider.Client{Protocol: "codex"}
	fast, ultra := true, false
	var out bytes.Buffer
	term := &Terminal{
		Storage: root, Repo: repo, Out: &out,
		Agent: &agent.Agent{Session: session.NewEphemeral(repo), Provider: chat, Workspace: &workspace.Workspace{Root: repo}},
		Model: "run-only", launchModel: "run-only", FastOverride: &fast, UltrafastOverride: &ultra,
		ProviderNames: []string{"chat", "codex"},
		NewProvider:   func(name string) *provider.Client { return &provider.Client{Protocol: name} },
	}
	term.LaunchDefaults.Effort = "high"
	defer func() { term.Agent.Session.Close() }()
	for _, target := range []*provider.Client{codex, chat} {
		next := session.NewEphemeral(repo)
		saved := target.Protocol + "-saved"
		if err := next.SetModel(target.SessionConnectionID(), saved); err != nil {
			t.Fatal(err)
		}
		if err := term.switchSession(next); err != nil {
			t.Fatal(err)
		}
		client := term.Agent.Provider.(*provider.Client)
		if client.Protocol != target.Protocol || client.SelectedModel() != "run-only" || term.Model != "run-only" {
			t.Fatalf("resumed %s with %s", client.Protocol, client.SelectedModel())
		}
		if !client.FastMode() || client.UltrafastMode() || client.ReasoningEffort() != "high" {
			t.Fatal("lost launch speed or effort")
		}
		if term.durableStartupModel(client) != saved || client.SavedModel(next) != saved {
			t.Fatal("launch model replaced the saved choice")
		}
	}
}
