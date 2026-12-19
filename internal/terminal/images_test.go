package terminal

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/syntax"
)

func TestPendingImages(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a b.bin"), []byte("GIF89a"), 0600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	term := Terminal{Repo: root, Out: &out}
	term.command(`/image "a b.bin"`)
	term.command("/images")
	if len(term.images) != 1 || !strings.Contains(out.String(), "a b.bin (image/gif)") {
		t.Fatal(out.String())
	}
	term.command("/image missing")
	if len(term.images) != 1 {
		t.Fatal("failed attachment changed the draft")
	}
	term.command("/images clear")
	if len(term.images) != 0 {
		t.Fatal("clear retained attachments")
	}
}

func TestClipboardImageEdits(t *testing.T) {
	var c composer
	img := model.Image{Name: "pixel.png", MediaType: "image/png", Base64: "cG5n"}
	c.insertImage(&img)
	c.insertPaste(" literal [Image #1]", false)
	if got := c.expandedDraft(); got != "[Image #2] literal [Image #1]" {
		t.Fatal(got)
	}
	c.edit(home)
	c.edit(del)
	if len(c.draftImages()) != 0 || c.expandedDraft() != " literal [Image #1]" {
		t.Fatal(c.expandedDraft())
	}
	c.edit(31)
	if got := c.draftImages(); len(got) != 1 || got[0].Base64 != img.Base64 || got[0].ID != 2 {
		t.Fatal(got)
	}
	c.edit(end)
	c.edit(21)
	c.edit(25)
	c.edit(25)
	if got := c.expandedDraft(); got != "[Image #2] literal [Image #1][Image #3] literal [Image #1]" {
		t.Fatal(got)
	}
	if got := c.draftImages(); len(got) != 2 || got[0].Base64 != img.Base64 || got[0].ID != 2 || got[1].Base64 != img.Base64 || got[1].ID != 3 {
		t.Fatal(got)
	}
	c.remember(c.expandedDraft())
	c.edit(up)
	if got := c.expandedDraft(); got != "[Image #4] literal [Image #1][Image #5] literal [Image #1]" {
		t.Fatal(got)
	}
	if len(c.draftImages()) != 2 {
		t.Fatal("history lost image attachments")
	}
}

func TestRestoringEditableImageMessage(t *testing.T) {
	m := model.Message{Content: "雪 [Image #9] [Image #1]", Images: []model.Image{{Name: "other.gif"}, {ID: 9, Name: "registered.png"}}}
	var c composer
	pending := c.restoreMessage(m)
	if len(pending) != 1 || pending[0].Name != "other.gif" || string(c.text) != "雪 [Image 9] [Image #1]" {
		t.Fatal(pending, string(c.text))
	}
	c.cursor = 2
	c.edit(del)
	if len(c.draftImages()) != 0 || c.expandedDraft() != "雪  [Image #1]" {
		t.Fatal(c.expandedDraft())
	}
}

func TestInlineImagePathSyntax(t *testing.T) {
	for _, tc := range []struct{ input, path, suffix string }{
		{`/tmp/photo.png,`, `/tmp/photo.png`, ","},
		{`@~/Desktop/test.png`, `~/Desktop/test.png`, ""},
		{`@"/tmp/quoted image.webp"?!`, `/tmp/quoted image.webp`, "?!"},
		{`'photo with spaces.JPG'.`, `photo with spaces.JPG`, "."},
		{`photo\ image.jpeg`, "photo image.jpeg", ""},
		{`@"a\\b\"c.gif"`, `a\b"c.gif`, ""},
		{`@@photo.png`, "", ""},
		{`"photo.png,"`, "", ""},
		{`photo.png\,`, "", ""},
		{`@"photo.png"other.png`, "", ""},
		{`@"photo.png`, "", ""},
		{`@"a\.png"`, "", ""},
	} {
		text := []rune(tc.input)
		end, pathEnd := imageTokenEnd(text, 0)
		if path := inlineImagePath(text[:pathEnd]); path != tc.path || string(text[pathEnd:end]) != tc.suffix {
			t.Errorf("%q: path %q suffix %q", tc.input, path, string(text[pathEnd:end]))
		}
	}
}

func TestImageCommandPasteIsOneEdit(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "a.png"), []byte("\x89PNG\r\n\x1a\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ draft, paste string }{
		{"", "/image a.png, describe"},
		{"/img ", "a.png, describe"},
	} {
		var c composer
		c.setDraft(tc.draft)
		if err := c.pasteWithImagePaths(root, tc.paste); err != nil {
			t.Fatal(err)
		}
		if got := c.expandedDraft(); got != "[Image #1], describe" || len(c.draftImages()) != 1 {
			t.Fatal(got)
		}
		c.edit(31)
		if string(c.text) != tc.draft || len(c.draftImages()) != 0 {
			t.Fatal("undo lost the original draft")
		}
	}
}

func TestRecoveredPromptRestoresDraftAndBindsImageOnce(t *testing.T) {
	var c composer
	c.remember("earlier entry")
	c.setDraft("my draft")
	c.edit(up)
	c.appendRecoveredPrompt(model.Message{Content: "look [Image #9] literal [Image #9]", Images: []model.Image{{ID: 9, Name: "one"}, {ID: 10, Name: "two"}}})
	c.appendRecoveredPrompt(model.Message{Content: "next"})
	text, images := c.projectDraft(nil)
	if text != "my draft\n\nlook [Image #1] literal [Image #9] [Image #2]\n\nnext" || len(images) != 2 || images[0].Name != "one" || images[1].Name != "two" {
		t.Fatalf("%q %+v", text, images)
	}
}

func TestImageCommandNotices(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "bad.png"), []byte("plain"), 0600); err != nil {
		t.Fatal(err)
	}
	term := Terminal{Repo: root}
	for cmd, want := range map[string]string{"/image missing.png": "image file not found", "/img bad.png": "unsupported image type", "/image .": "failed to attach image: NotRegularFile", "/images other": "no pending images"} {
		if got := term.imageCommand(cmd, &term.images); got != want || len(term.images) > 0 {
			t.Errorf("%s: %q, want %q", cmd, got, want)
		}
	}
}

func TestImageLinksInDraftAndTranscript(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(root, "\\") {
		t.Skip("file links require slash paths")
	}
	path := filepath.Join(root, "photo #1.png")
	if err := os.WriteFile(path, []byte("image"), 0600); err != nil {
		t.Fatal(err)
	}
	im := model.Image{ID: 1, LocalPath: path}
	var c composer
	c.set("[Image 1] ")
	c.insertImage(&im)
	draft := c.draftLiteral(0, len(c.text))
	if !strings.HasPrefix(draft, "[Image 1] \x1b]8;;file://") || !strings.HasSuffix(draft, "/photo%20%231.png\x1b\\[Image 1]"+closeBlockLink) || blockWidth(draft) != 19 {
		t.Fatalf("draft %q", draft)
	}
	list := agentList{selected: "child", drafts: map[string]*composer{"child": &c}}
	footer := list.footer(24, 32, agent.ActivityNote{}, false)
	clipPanelLines(footer, 32)
	if got := footer[len(footer)-1]; got != "> "+draft {
		t.Fatalf("child draft %q", got)
	}
	if got := clipPanelText(draft, 13); blockWidth(got) != 13 || !strings.HasSuffix(got, "[Im"+closeBlockLink) {
		t.Fatalf("clipped link %q", got)
	}
	labels := imageLabels([]model.Image{{ID: 1, Name: path}})
	render := func() string { return userPromptText("[Image #2] [Image #1]", nil, labels, syntax.Palette{}, "") }
	if got := render(); got != "[Image #2] "+strings.TrimPrefix(draft, "[Image 1] ") {
		t.Fatalf("resume %q", got)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := render(); got != "[Image #2] [Image 1]" {
		t.Fatalf("missing %q", got)
	}
}
