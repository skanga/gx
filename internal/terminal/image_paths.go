package terminal

import (
	"errors"
	"os"
	"strings"
	"syscall"

	"gx/internal/attachment"
	"gx/internal/model"
)

type imagePathEdit struct {
	start, end int
	image      model.Image
}

func pathSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\r' || r == '\n'
}

// Read one shell-style path token, leaving sentence punctuation in the prompt.
func imageTokenEnd(text []rune, start int) (end, pathEnd int) {
	var quote rune
	end, pathEnd = start, start
	for end < len(text) {
		r := text[end]
		if quote == 0 && pathSpace(r) {
			break
		}
		end++
		switch {
		case r == '\\' && end < len(text):
			end++
		case quote != 0:
			if r == quote {
				quote = 0
			}
		case r == '"' || r == '\'':
			quote = r
		case strings.ContainsRune(",.;:!?", r):
			continue
		}
		pathEnd = end
	}
	return end, pathEnd
}

func inlineImagePath(token []rune) string {
	if len(token) > 0 && token[0] == '@' {
		token = token[1:]
		if len(token) > 0 && token[0] == '"' {
			// A canonical file mention ends at its closing quote. Punctuation was
			// already removed by imageTokenEnd.
			i := 1
			for ; i < len(token); i++ {
				if token[i] == '\\' {
					i++
					continue
				}
				if token[i] == '"' || token[i] == '\n' || token[i] == '\t' || token[i] == '\r' {
					break
				}
			}
			if i != len(token)-1 || token[i] != '"' {
				return ""
			}
		}
		if len(token) > 0 && token[0] == '@' {
			return ""
		}
	}
	if len(token) > 1 && (token[0] == '"' || token[0] == '\'') && token[len(token)-1] == token[0] {
		token = token[1 : len(token)-1]
	}
	// An escaped dot is filename data, not the extension delimiter.
	dot := -1
	for i := 0; i < len(token); i++ {
		if token[i] == '\\' && i+1 < len(token) {
			i++
			continue
		}
		if token[i] == '.' {
			dot = i
		}
	}
	if dot < 0 || len(token)-dot > 5 {
		return ""
	}
	switch strings.ToLower(string(token[dot:])) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp":
	default:
		return ""
	}
	var path strings.Builder
	for i := 0; i < len(token); i++ {
		if token[i] == '\\' && i+1 < len(token) {
			i++
		}
		path.WriteRune(token[i])
	}
	return path.String()
}

func captureImagePaths(root string, text []rune, blocks []pasteBlock, paste bool) ([]imagePathEdit, bool, error) {
	var edits []imagePathEdit
	var notice error
	var matched bool
	block := 0
	for i := 0; i < len(text); {
		if pathSpace(text[i]) {
			i++
			continue
		}
		start := i
		end, pathEnd := imageTokenEnd(text, i)
		i = end
		for block < len(blocks) && blocks[block].end <= start {
			block++
		}
		if block < len(blocks) && blocks[block].start < end {
			continue
		}
		path := inlineImagePath(text[start:pathEnd])
		if path == "" {
			continue
		}
		matched = true
		img, err := attachment.LoadImagePath(root, path)
		if err != nil {
			if os.IsNotExist(err) || errors.Is(err, attachment.ErrUnsupportedImage) || errors.Is(err, attachment.ErrNotRegularImage) || errors.Is(err, syscall.ENOTDIR) || errors.Is(err, syscall.ENAMETOOLONG) {
				continue
			}
			if paste {
				notice = err
				continue
			}
			return nil, matched, err
		}
		edits = append(edits, imagePathEdit{start, pathEnd, img})
	}
	return edits, matched, notice
}

func firstCommand(text string) string {
	text = strings.TrimLeft(text, " \t\r\n")
	if !strings.HasPrefix(text, "/") {
		return ""
	}
	if i := strings.IndexAny(text, " \t\r\n"); i >= 0 {
		text = text[:i]
	}
	return canonicalSlashName(text)
}

func isSlashCommand(text string) bool {
	name := firstCommand(text)
	if name == "" {
		return false
	}
	for _, cmd := range slashCommands {
		if cmd.name == name {
			return true
		}
	}
	return false
}

func slashNameEndsAtNewline(text string) bool {
	text = strings.TrimLeft(text, " \t\r\n")
	end := strings.IndexAny(text, " \t\r\n")
	return end >= 0 && (text[end] == '\r' || text[end] == '\n') && isSlashCommand(text[:end])
}

// An unrecognized slash followed by prose or another path component belongs
// to the prompt. An undismissed, bare command name gets a local diagnostic.
func routeSlashCommand(text string, dismissed bool) bool {
	text = strings.TrimLeft(text, " \t\r\n")
	return isSlashCommand(text) || !dismissed && strings.HasPrefix(text, "/") &&
		!strings.ContainsAny(text[1:], "/ \t\r\n")
}

func (c *composer) pasteWithImagePaths(root, text string) error {
	draftPrefix := strings.Trim(string(c.text), " \t")
	bareCommand := (draftPrefix == "/image" || draftPrefix == "/img") && c.cursor == len(c.text)
	if (!bareCommand && isSlashCommand(draftPrefix)) || (firstCommand(text) != "/image" && isSlashCommand(text)) {
		c.insertPaste(text, true)
		return nil
	}
	runes := []rune(text)
	edits, matched, err := captureImagePaths(root, runes, nil, true)
	if len(edits) == 0 {
		c.insertPaste(text, !matched)
		return err
	}
	var replacement []rune
	var blocks []pasteBlock
	at := 0
	if len(c.text) == 0 {
		prefix := strings.Trim(string(runes[:edits[0].start]), " \t")
		if prefix == "/image" || prefix == "/img" {
			at = edits[0].start
		}
	}
	for i, e := range edits {
		replacement = append(replacement, runes[at:e.start]...)
		label, b := imageBlock(c.lastImageID+i+1, &edits[i].image)
		b.start = len(replacement)
		replacement = append(replacement, label...)
		b.end = len(replacement)
		blocks = append(blocks, b)
		at = e.end
	}
	replacement = append(replacement, runes[at:]...)
	start, end := c.selectedRange()
	if bareCommand {
		start = 0
	}
	c.replaceWithPastes(start, end, replacement, start+len(replacement), blocks)
	return err
}

func (c *composer) promoteTypedImagePaths(root string) error {
	edits, _, err := captureImagePaths(root, c.text, c.pastes, false)
	if err != nil || len(edits) == 0 {
		return err
	}
	// Check the full edit before updating any spans or allocating marker IDs.
	size := len(c.expandedDraft())
	first := c.lastImageID + 1
	for i, e := range edits {
		_, b := imageBlock(first+i, &edits[i].image)
		size += len(b.text) - len(string(c.text[e.start:e.end]))
	}
	if size > pasteLimit {
		return errors.New(pasteLimitNotice)
	}
	for i := len(edits) - 1; i >= 0; i-- {
		e := edits[i]
		label, b := imageBlock(first+i, &edits[i].image)
		c.applyEdit(e.start, e.end, label, e.start+len(label), []pasteBlock{b})
	}
	c.edits = editHistory{}
	return nil
}
