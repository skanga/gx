package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"gx/internal/filetree"
	"gx/internal/model"
)

const findPageSize = 100
const candidateLimit = 100000

type findInput struct {
	Pattern    *string `json:"pattern"`
	Path       string  `json:"path"`
	Mode       string  `json:"mode"`
	Include    *string `json:"include"`
	IgnoreCase bool    `json:"case_insensitive"`
	Limit      int     `json:"head_limit"`
	Offset     int     `json:"offset"`
	Context    int     `json:"context_lines"`
}

func parseFind(call model.Call) (*findInput, error) {
	p := findInput{Mode: "matches", Limit: findPageSize}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call.Arguments), &fields); err != nil {
		return nil, err
	}
	for k, v := range fields {
		switch k {
		case "pattern", "path", "mode":
		case "include", "case_insensitive", "head_limit", "offset", "context_lines":
			if call.Name == "glob_files" {
				return nil, fmt.Errorf("unknown argument %q for glob_files", k)
			}
			if string(v) == "null" && (k == "head_limit" || k == "offset" || k == "context_lines") {
				return nil, fmt.Errorf("%s must be an integer", k)
			}
		default:
			return nil, fmt.Errorf("unknown argument %q for %s", k, call.Name)
		}
	}
	if err := json.Unmarshal([]byte(call.Arguments), &p); err != nil {
		return nil, err
	}
	if p.Pattern == nil {
		return nil, fmt.Errorf("%s requires string field %q", call.Name, "pattern")
	}
	switch p.Mode {
	case "count", "matches":
	case "files_with_matches":
		if call.Name == "glob_files" {
			return nil, fmt.Errorf("glob_files mode must be matches or count")
		}
	default:
		return nil, fmt.Errorf("invalid %s mode %q", call.Name, p.Mode)
	}
	if p.Offset < 0 || p.Limit < 1 || p.Context < 0 {
		return nil, fmt.Errorf("head_limit must be positive and offset and context_lines must be non-negative")
	}
	if call.Name == "glob_files" && len(*p.Pattern) > 4096 || p.Include != nil && len(*p.Include) > 4096 {
		return nil, fmt.Errorf("glob patterns must be at most 4096 bytes")
	}
	p.Limit = min(p.Limit, findPageSize)
	p.Context = min(p.Context, 5)
	return &p, nil
}

// fx matches bytes within path components. Only a whole ** component crosses a slash.
func matchName(pattern, name string) bool {
	i, j, star, retry := 0, 0, -1, 0
	for j < len(name) {
		if i < len(pattern) && pattern[i] == '*' {
			star = i
			i++
			retry = j
			continue
		}
		if i < len(pattern) && (pattern[i] == '?' || pattern[i] == name[j]) {
			i++
			j++
			continue
		}
		if star < 0 {
			return false
		}
		retry++
		j = retry
		i = star + 1
	}
	return strings.Trim(pattern[i:], "*") == ""
}

func matchFile(pattern, name string) bool {
	if !strings.Contains(pattern, "/") {
		return matchName(pattern, filepath.Base(name))
	}
	parts := strings.Split(filepath.ToSlash(name), "/")
	reachable := make([]bool, len(parts)+1)
	reachable[0] = true
	for _, p := range strings.Split(strings.TrimSuffix(pattern, "/"), "/") {
		if p == "**" {
			for i := range parts {
				reachable[i+1] = reachable[i+1] || reachable[i]
			}
		} else {
			for i := len(parts) - 1; i >= 0; i-- {
				reachable[i+1] = reachable[i] && matchName(p, parts[i])
			}
			reachable[0] = false
		}
	}
	return reachable[len(parts)]
}

func hasHiddenFolder(path string) bool {
	parts := strings.Split(filepath.ToSlash(path), "/")
	for _, p := range parts[:len(parts)-1] {
		if strings.HasPrefix(p, ".") && p != "." && p != ".." {
			return true
		}
	}
	return false
}

func findSafe(s string, keepTab bool) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == '\t' && keepTab:
			b.WriteRune(r)
		case r < 32 || r == 127:
			fmt.Fprintf(&b, "\\x%02x", r)
		case unicode.IsControl(r) || unicode.In(r, unicode.Cf):
			fmt.Fprintf(&b, "\\u{%04x}", r)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

func (a *Action) findFiles(ctx context.Context) (string, error) {
	root := a.Target
	info, err := os.Stat(root)
	if err != nil {
		return "", err
	}
	p := a.find
	pattern := *p.Pattern
	glob := a.Call.Name == "glob_files"
	var paths []string
	var report filetree.Report
	capped := false
	if info.IsDir() {
		if glob {
			// A literal folder prefix explicitly selects an otherwise skipped directory.
			prefix := pattern
			if k := strings.IndexAny(prefix, "*?[{"); k >= 0 {
				prefix = prefix[:k]
			}
			if k := strings.LastIndexByte(prefix, '/'); k >= 0 {
				base := filepath.FromSlash(prefix[:k])
				if filepath.IsLocal(base) {
					candidate := filepath.Join(root, base)
					resolved, err := filepath.EvalSymlinks(candidate)
					if err == nil && resolved == candidate {
						if st, err := os.Stat(candidate); err == nil && st.IsDir() {
							root = candidate
							pattern = pattern[k+1:]
						}
					}
				}
			}
		}
		ok := filetree.Scan(ctx, root, a.workspace.Root, &report, func(rel string, dir bool) bool {
			if !dir {
				if len(paths) == candidateLimit {
					capped = true
					return false
				}
				paths = append(paths, rel)
			}
			return true
		})
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if errors.Is(report.RootError, os.ErrPermission) {
			return "", report.RootError
		}
		if !ok {
			report.Unreadable = true
		}
		slices.Sort(paths)
	} else {
		paths = []string{filepath.Base(root)}
		root = filepath.Dir(root)
	}
	private, err := a.workspace.credential()
	if err != nil {
		return "", err
	}
	rootName, _ := a.workspace.relative(root)
	hidden := hasHiddenFolder(rootName+"/") || glob && hasHiddenFolder(*p.Pattern) || !glob && report.Repository
	var matches []string
	var grep grepResults
	count := 0
	for _, rel := range paths {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if !hidden && hasHiddenFolder(rel) {
			continue
		}
		path := filepath.Join(root, filepath.FromSlash(rel))
		name, _ := a.workspace.relative(path)
		matchPath := rel
		if !info.IsDir() && !glob {
			matchPath = name
		}
		if glob && !matchFile(pattern, rel) || !glob && p.Include != nil && !matchFile(*p.Include, matchPath) {
			continue
		}
		st, err := os.Lstat(path)
		if err == nil && st.Mode()&os.ModeSymlink != 0 {
			resolved, resolveErr := filepath.EvalSymlinks(path)
			if resolveErr != nil {
				continue
			}
			if _, inside := relativeTo(root, resolved); !inside {
				continue
			}
			path = resolved
			st, err = os.Lstat(path)
		}
		if err != nil || !st.Mode().IsRegular() || private.matches(path, st) {
			continue
		}
		if glob {
			count++
			if p.Mode != "count" {
				if count > findPageSize {
					break
				}
				matches = append(matches, findSafe(name, false))
			}
		} else {
			err = grep.scan(ctx, p, path, findSafe(name, false), private)
			if info.IsDir() && errors.Is(err, os.ErrPermission) {
				report.Unreadable = true
				continue
			}
			if err != nil {
				return "", err
			}
			if grep.capped {
				break
			}
		}
	}
	var b strings.Builder
	label := findSafe(*p.Pattern, false)
	if !glob {
		grep.write(&b, p, label)
	} else if p.Mode == "count" {
		fmt.Fprintf(&b, "[glob] count %d matches for %s\n", count, label)
	} else if count == 0 {
		fmt.Fprintf(&b, "[glob] no matches for %s\n", label)
	} else {
		fmt.Fprintf(&b, "[glob] %d matches for %s\n", len(matches), label)
		for _, m := range matches {
			fmt.Fprintf(&b, " - %s\n", m)
		}
		if count > findPageSize {
			fmt.Fprintf(&b, "... truncated to first %d matches\n", findPageSize)
		}
	}
	if capped {
		fmt.Fprintf(&b, "... candidate list may be incomplete; candidate cap %d reached before all files were discovered\n", candidateLimit)
	} else if report.Unreadable {
		b.WriteString("... candidate list may be incomplete; some folders or git files could not be read\n")
	}
	if report.Overlong > 0 {
		word := "paths"
		if report.Overlong == 1 {
			word = "path"
		}
		fmt.Fprintf(&b, "... skipped %d overlong candidate %s\n", report.Overlong, word)
	}
	if len(report.Skipped) > 0 {
		var names []string
		n := 0
		for key, v := range report.Skipped {
			names = append(names, key)
			n += v
		}
		slices.Sort(names)
		word := "entries"
		if n == 1 {
			word = "entry"
		}
		fmt.Fprintf(&b, "... skipped %d %s named %s outside a git repository; pass path to search one\n", n, word, strings.Join(names, ", "))
	}
	return b.String(), nil
}
