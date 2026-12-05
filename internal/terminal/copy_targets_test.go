package terminal

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"
)

// These cases preserve the expected bytes from fx's copy_targets tests.
func TestCopyTargets(t *testing.T) {
	var cases []struct {
		Case, Reply string
		Count       int
		Want        map[string]struct{ Name, Text *string }
	}
	b, err := os.ReadFile("testdata/copy_targets.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(b, &cases); err != nil {
		t.Fatal(err)
	}
	for _, c := range cases {
		t.Run(c.Case, func(t *testing.T) {
			targets := copyTargets([]string{c.Reply})
			if c.Count != 0 && len(targets) != c.Count {
				t.Errorf("got %d targets, want %d", len(targets), c.Count)
			}
			for key, w := range c.Want {
				index, err := strconv.Atoi(key)
				if err != nil {
					index = -1
					for i, target := range targets {
						if target.name == key {
							index = i
							break
						}
					}
				}
				if index < 0 || index >= len(targets) {
					t.Errorf("missing %s", key)
					continue
				}
				got := targets[index]
				if w.Name != nil && got.name != *w.Name {
					t.Errorf("%s name %q want %q", key, got.name, *w.Name)
				}
				if w.Text != nil && got.text != *w.Text {
					t.Errorf("%s text %q want %q", key, got.text, *w.Text)
				}
			}
		})
	}
}

func TestCopyTargetLimitsAndOrdering(t *testing.T) {
	targets := copyTargets([]string{"# Latest", "# Older", "# Latest"})
	if len(targets) != 4 || targets[0] != (copyTarget{"all", "# Latest"}) || targets[1].name != "heading_latest" || targets[2].name != "heading_older" || targets[3].name != "heading_latest_2" {
		t.Fatalf("unexpected order or duplicate names: %v", targets)
	}
	targets = copyTargets([]string{strings.Repeat("# repeated\n", 1100)})
	if len(targets) != 1000 || targets[999].name != "heading_repeated_999" {
		t.Fatalf("unexpected target limit: %d, last %s", len(targets), targets[len(targets)-1].name)
	}
}
