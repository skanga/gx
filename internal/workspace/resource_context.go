package workspace

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

func localResourcePath(raw string) string {
	uri, err := url.Parse(raw)
	if err != nil || uri.Scheme != "file" || uri.Host != "" || uri.User != nil || strings.ContainsAny(raw, "?#") || strings.ContainsRune(uri.Path, 0) {
		return ""
	}
	path := filepath.FromSlash(uri.Path)
	if filepath.Separator == '\\' && len(path) > 2 && path[0] == '\\' && filepath.VolumeName(path[1:]) != "" {
		path = path[1:]
	}
	if !filepath.IsAbs(path) || slices.Contains(strings.Split(path, string(filepath.Separator)), "..") {
		return ""
	}
	return path
}

// collectResourceFolders records each ancestor's shortest distance to an
// attachment. An absolute file outside the workspace has no applicable rules.
func (w *Workspace) collectResourceFolders(path string, distances map[string]int) bool {
	if path == "" {
		return false
	}
	dir, err := w.resolve(filepath.Dir(path))
	if err != nil {
		return false
	}
	if _, inside := w.relative(dir); !inside {
		return true
	}
	for distance := 0; dir != w.Root; distance++ {
		if old, ok := distances[dir]; ok && old <= distance {
			break
		}
		distances[dir] = distance
		dir = filepath.Dir(dir)
	}
	return true
}

// ResourceInstructions selects folder rules for editor attachments. The editor
// supplies the attachment text. Only AGENTS.md files are opened here.
func (w *Workspace) ResourceInstructions(uris []string) (string, error) {
	return w.resourceInstructions(uris, nil, nil)
}

// AttachmentRules returns the local rule files and any omissions for this prompt.
// Image paths come from local file selection. Editor source references are opaque.
func (w *Workspace) AttachmentRules(uris, imagePaths []string) ([]ScopedRule, string, error) {
	var rules []ScopedRule
	notices, err := w.resourceInstructions(uris, imagePaths, &rules)
	return rules, notices, err
}

func (w *Workspace) resourceInstructions(uris, imagePaths []string, rules *[]ScopedRule) (string, error) {
	if w.OmitInstructions {
		return "", nil
	}
	distances := make(map[string]int)
	omissions := make(map[string]bool)
	var notes []string
	overflow := sha256.New()
	extra := 0
	notice := func(text string) {
		if w.ContextNotice != nil {
			w.ContextNotice(text)
		}
	}
	for _, path := range imagePaths {
		if filepath.IsAbs(path) {
			w.collectResourceFolders(path, distances)
		}
	}
	for _, uri := range uris {
		if w.collectResourceFolders(localResourcePath(uri), distances) {
			continue
		}
		if omissions[uri] {
			continue
		}
		if len(omissions) == 32 {
			extra++
			overflow.Write([]byte("fx.context.omission-record\x00\x02"))
			overflow.Write(binary.BigEndian.AppendUint64(nil, uint64(len(uri))))
			overflow.Write([]byte(uri))
			continue
		}
		omissions[uri] = true
		source := uri
		var attrs, detail string
		if len(uri) > 256 {
			n := 256
			for !utf8.RuneStart(uri[n]) {
				n--
			}
			source = uri[:n] + "..."
			digest := sha256.Sum256([]byte(uri))
			attrs = fmt.Sprintf(" source_bytes=\"%d\" source_sha256=\"%x\"", len(uri), digest[:12])
			detail = fmt.Sprintf(" source_bytes=%d source_sha256=%x", len(uri), digest[:12])
		}
		source = model.ContextScalar(source)
		notes = append(notes, fmt.Sprintf("<project-rules-omitted from=\"%s\"%s reason=\"unsafe target\" />", source, attrs))
		notice(fmt.Sprintf("[context] project instructions action=omitted reason=unsafe target source=\"%s\"%s; repair=use an absolute local target", source, detail))
	}
	if extra > 0 {
		// fx merges the editor's overflow digest into the project context
		// digest, including counts for the ten omission reasons.
		digest := sha256.New()
		digest.Write([]byte("fx.context.omission-summary\x00"))
		digest.Write(binary.BigEndian.AppendUint64(nil, uint64(extra)))
		const unsafeTargetReason = 2
		var counts [10]uint64
		counts[unsafeTargetReason] = uint64(extra)
		for _, count := range counts {
			digest.Write(binary.BigEndian.AppendUint64(nil, count))
		}
		digest.Write(overflow.Sum(nil))
		sum := digest.Sum(nil)[:12]
		notes = append(notes, fmt.Sprintf("<project-rules-omitted-summary omitted_count=\"%d\" reasons=\"unsafe target:%d\" records_sha256=\"%x\" />", extra, extra, sum))
		notice(fmt.Sprintf("[context] project instructions action=omitted summary: %d additional records; reasons=\"unsafe target:%d\" records_sha256=%x; repair=review the listed omission reasons", extra, extra, sum))
	}
	var candidates []string
	depth := func(path string) int { return strings.Count(path, string(filepath.Separator)) }
	for _, dir := range slices.Sorted(maps.Keys(distances)) {
		file := filepath.Join(dir, "AGENTS.md")
		info, err := os.Lstat(file)
		if os.IsNotExist(err) {
			continue
		}
		reason, repair := "", ""
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			var ok bool
			_, info, ok = linkedInstruction(file, "")
			if !ok {
				notes = append(notes, w.instructionOmission(file, file, "symlinked rule file", "replace the symlink with a regular file"))
				continue
			}
		}
		switch {
		case err != nil:
			reason, repair = "unreadable rule file", "make the rule file readable UTF-8"
		case !info.Mode().IsRegular():
			reason, repair = "non-regular rule file", "replace the source with a regular file"
		case info.Size() == 0:
			continue
		case info.Size() > emergencyContextBytes:
			reason, repair = "oversized rule file", fmt.Sprintf("keep the rule file smaller than %d bytes", emergencyContextBytes)
		}
		if reason != "" {
			notes = append(notes, w.instructionOmission(file, file, reason, repair))
			continue
		}
		candidates = append(candidates, dir)
	}
	slices.SortFunc(candidates, func(a, b string) int {
		return cmp.Or(cmp.Compare(distances[a], distances[b]), cmp.Compare(depth(b), depth(a)), strings.Compare(a, b))
	})
	selected := candidates[:min(len(candidates), 32)]
	for _, dir := range candidates[len(selected):] {
		file := filepath.Join(dir, "AGENTS.md")
		notes = append(notes, w.instructionOmission(file, file, "selection cap", "reduce applicable AGENTS.md files"))
	}
	slices.SortFunc(selected, func(a, b string) int { return cmp.Or(cmp.Compare(depth(a), depth(b)), strings.Compare(a, b)) })
	scoped, markers, err := w.collectInstructionBlocks(selected, rules, true)
	if err != nil {
		return "", err
	}
	if rules == nil && scoped != "" {
		notes = append(notes, scoped)
	}
	if markers != "" {
		notes = append(notes, markers)
	}
	return strings.Join(notes, "\n\n"), nil
}
