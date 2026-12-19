package terminal

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/syntax"
	"gx/internal/workspace"
)

// Port the break cases from fx's info_panel_presentation.zig.
func TestStatusValueWrap(t *testing.T) {
	for _, tc := range []struct {
		value string
		width int
		want  []string
	}{
		{"aaaa  bbbb", 5, []string{"aaaa", "bbbb"}},
		{"aaaa   bbbb", 6, []string{"aaaa", "bbbb"}},
		{"aaaaa  bbbb", 5, []string{"aaaaa", "bbbb"}},
		{"aaaa   ", 5, []string{"aaaa"}},
		{"   bbbbbbbb", 5, []string{"  ", "bbbbb", "bbb"}},
		{"/tmp/aaaa/  bbbb", 10, []string{"/tmp/aaaa/", "bbbb"}},
		{"界  bb", 1, []string{"界", "b", "b"}},
		{"aaaa  bbbb  cccc  dddd  eeee", 11, []string{"aaaa  bbbb", "cccc  dddd", "eeee"}},
		{"aaaa   bbbb   cccc   dddd", 12, []string{"aaaa   bbbb", "cccc   dddd"}},
	} {
		var got []string
		for rest := tc.value; rest != ""; {
			line, next := statusBreak(rest, tc.width)
			if len(next) >= len(rest) {
				t.Fatalf("no progress at %q", rest)
			}
			got = append(got, line)
			rest = next
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q: got %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestStatusPanelColumns(t *testing.T) {
	fields := []statusField{{"Model", "fixture"}, {"Workspace", "/tmp/aaaa/bbbb"}}
	rows := statusPanelRows(fields, 23, syntax.Palette{})
	if !slices.Equal(rows, []string{"  Model      fixture", "  Workspace  /tmp/aaaa/", "             bbbb"}) {
		t.Fatalf("%q", rows)
	}
	fields = append(fields, statusField{"Auth", "account\x1b[31m界\n👩‍💻"})
	for width := 2; width <= 80; width++ {
		rows := statusPanelRows(fields, width, syntax.Palette{})
		for _, line := range rows {
			if strings.ContainsAny(line, "\n\x1b") || blockWidth(line) > width {
				t.Fatalf("width %d: %q", width, line)
			}
		}
		if !strings.Contains(strings.Join(rows, ""), "👩‍💻") {
			t.Fatalf("lost grapheme at %d: %q", width, rows)
		}
	}
}

func TestStatusPanelLiveSessionAndCachedSettings(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	t.Setenv("GX_HOME", root)
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	term := Terminal{Repo: repo, Storage: root, Model: "first", Agent: &agent.Agent{
		Session: s, Workspace: &workspace.Workspace{Root: repo}, Mode: "ask",
		Provider: &provider.Client{Protocol: "gateway"},
	}}
	path := filepath.Join(root, "settings.json")
	if err := os.WriteFile(path, []byte(`{"credential_source":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	panel := term.openStatusPanel()
	before := panel()
	if before[0].value != s.ID()+" · not saved yet" || before[2].label != "Settings" || !strings.Contains(before[2].value, "couldn't be read") {
		t.Fatalf("before: %q", before)
	}
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	term.Model = "second"
	if err := s.BeginTurn(model.Message{Role: "user", Content: "first"}, "", false); err != nil {
		t.Fatal(err)
	}
	after := panel()
	if after[0].value != s.ID()+" · saved" || after[1].value != "second" || after[2] != before[2] || !slices.Contains(after, statusField{"Turns", "1"}) {
		t.Fatalf("after: %q", after)
	}
	reopened := term.openStatusPanel()
	if rows := reopened(); rows[2].label != "Auth" {
		t.Fatalf("reopened: %q", rows)
	}
}
