package terminal

import (
	"reflect"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/workspace"
)

func TestFilledMessageWrapsWordsInsideBothEdges(t *testing.T) {
	const fill = "\x1b[48;5;236m"
	rows := userMessageRows("abcdefghi klmnopqrstuv", "┃", fill, 24)
	want := []string{
		"┃" + fill + " \x1b[1mabcdefghi            \x1b[0m",
		"┃" + fill + " \x1b[1mklmnopqrstuv         \x1b[0m",
	}
	if !reflect.DeepEqual(rows, want) {
		t.Fatalf("rows = %q, want %q", rows, want)
	}
}

func TestSkillBindingOffsetsAcrossPasteAndImage(t *testing.T) {
	var c composer
	c.insertPaste(strings.Repeat("λ", 1001), true)
	c.insertImage(&model.Image{Name: "x.png"})
	c.insertPaste(" $review and $review", false)
	start := len(c.text) - len([]rune("$review"))
	c.bound = []boundSkill{{start: start, skill: workspace.Skill{Name: "review", Path: "/chosen/SKILL.md"}}}
	line, images := c.projectDraft(nil)
	spans := c.skillSpans(line)
	if len(spans) != 1 || spans[0].Start != strings.LastIndex(line, "$review") {
		t.Fatalf("incorrect spans %v", spans)
	}
	c.remember(line)
	c.edit(up)
	if got := c.selectedSkills(); len(got) != 1 || got[0].Path != spans[0].Path {
		t.Fatalf("recalled binding %v", got)
	}
	var restored composer
	restored.restoreMessage(model.Message{Content: line, Images: images, SkillSpans: spans})
	if got := restored.skillSpans(line); !reflect.DeepEqual(got, spans) {
		t.Fatalf("restored %v, want %v", got, spans)
	}
}
