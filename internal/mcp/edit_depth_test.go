package mcp

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditDepth(t *testing.T) {
	for _, levels := range []int{63, 64, 256, 300, 400000} {
		t.Run(fmt.Sprint(levels), func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			path := filepath.Join(home, "mcp.json")
			data := `{"text":"escaped \"` + strings.Repeat("[", 100) + `","notes":` + strings.Repeat("[", levels) + strings.Repeat("]", levels) + `,"mcpServers":{"old":{"command":"true"}}}`
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			servers, issues, err := Inventory(home, repo)
			if err != nil || len(issues) != 0 || len(servers) != 1 || servers[0].Name != "old" {
				t.Fatal(servers, issues, err)
			}
			run := func(args ...string) error {
				return Command(context.Background(), home, repo, args, io.Discard, io.Discard)
			}
			for _, args := range [][]string{{"add", "web", "--", "true"}, {"remove", "--global", "old"}} {
				err := run(args...)
				if levels == 63 {
					if err != nil {
						t.Fatal(err)
					}
					continue
				}
				if err == nil || !strings.Contains(err.Error(), "the file is nested more than 64 levels deep; flatten it by hand first") {
					t.Fatal(args, err)
				}
				if got, err := os.ReadFile(path); err != nil || string(got) != data {
					t.Fatal("refused edit changed file", err)
				}
			}
			if err := run("add", "--project", "proj", "--", "true"); err != nil {
				t.Fatal(err)
			}
			if err := run("remove", "proj"); err != nil {
				t.Fatal(err)
			}
		})
	}
}
