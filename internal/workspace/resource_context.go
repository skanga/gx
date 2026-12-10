package workspace

import (
	"cmp"
	"maps"
	"net/url"
	"path/filepath"
	"slices"
	"strings"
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
	var editor, omissions ruleOmissions
	var notes []string
	for _, path := range imagePaths {
		if filepath.IsAbs(path) {
			w.collectResourceFolders(path, distances)
		}
	}
	for _, uri := range uris {
		if w.collectResourceFolders(localResourcePath(uri), distances) {
			continue
		}
		editor.add(uri, uri, unsafeRuleTarget, "use an absolute local target")
	}
	omissions.mergeEditor(&editor)
	candidates := slices.Collect(maps.Keys(distances))
	depth := func(path string) int { return strings.Count(path, string(filepath.Separator)) }
	slices.SortFunc(candidates, func(a, b string) int {
		return cmp.Or(cmp.Compare(distances[a], distances[b]), cmp.Compare(depth(b), depth(a)), strings.Compare(a, b))
	})
	scoped, markers, err := w.collectInstructionBlocks(candidates, rules, true, &omissions)
	if err != nil {
		return "", err
	}
	if rules == nil && scoped != "" {
		notes = append(notes, scoped)
	}
	if markers != "" {
		notes = append(notes, markers)
	}
	return strings.Join(append(notes, omissions.render(w.ContextNotice)...), "\n\n"), nil
}
