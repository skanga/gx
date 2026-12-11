package workspace

import (
	"cmp"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"gx/internal/model"
)

func (w *Workspace) TurnContext(ctx context.Context, selection model.TurnSelection, mode string, questionUI bool) string {
	var b strings.Builder
	field := func(key, value string) { fmt.Fprintf(&b, "%s: %s\n", key, model.ContextScalar(value)) }
	b.WriteString("<fx-turn-context>\n")
	field("workspace_root", w.Root)
	field("current_directory", w.Root)
	field("operating_system", hostOperatingSystem())
	shell := os.Getenv("COMSPEC")
	if runtime.GOOS != "windows" {
		resolved, err := loginShell(ctx)
		if err == nil {
			shell = resolved
		} else {
			shell = os.Getenv("SHELL")
		}
	}
	field("shell_path", cmp.Or(shell, "(unknown)"))
	field("date_utc", time.Now().UTC().Format(time.DateOnly))
	if selection.Model != "" {
		field("model", selection.Model)
	}
	field("provider", selection.Provider)
	field("effort", cmp.Or(selection.Effort, "auto"))
	fmt.Fprintf(&b, "fast_mode: %t\nultrafast_mode: %t\n", selection.Fast, selection.Ultrafast)
	home, _ := os.UserHomeDir()
	field("home_directory", cmp.Or(home, "(unknown)"))
	branch, worktree, repo := turnGitInfo(w.Root)
	if branch != "" {
		field("git_branch", branch)
	}
	field("git_worktree", worktree)
	if repo != "" {
		field("github_repo", repo)
		field("repo_name", filepath.Base(repo))
		field("github_host", "github.com")
	}
	b.WriteString("</fx-turn-context>")
	if !questionUI {
		b.WriteString("\nRuntime context: this is a noninteractive run with no question UI. When a user-owned decision remains after inspection, stop and state the blocker and the options in plain text, without recommending one.")
	}
	if access := w.AccessContext(); access != "" {
		b.WriteString("\n\n" + access)
	}
	b.WriteString("\n\nRuntime context: permission mode is ")
	b.WriteString(model.ContextScalar(mode))
	b.WriteByte('.')
	switch mode {
	case "ask":
		b.WriteString(" Sensitive tool calls may need user approval unless configured rules or session grants decide them.")
	case "auto":
		b.WriteString(" Routine actions can proceed automatically. Actions left for safety review require clearance for that exact action. A caution holds the action for this turn. Choose a materially different safe action or explain why no safe path remains. If review is unavailable, an interactive terminal or editor may ask you for approval. For a held action, follow the tool result’s retry advice.")
	case "full-access":
		b.WriteString(" Ordinary permission prompts are disabled. Argument validation, limits, and operating-system permissions still apply.")
	}
	if questionUI {
		b.WriteString("\n\nRuntime context: after changing files, verify with focused checks for the touched paths first. Avoid broad or expensive checks unless those paths or the user call for them. Tests under tests/evals can be deterministic. Keep exact verification evidence in the final summary.")
	}
	return b.String()
}

// AccessContext describes the directories authorized in this workspace snapshot.
func (w *Workspace) AccessContext() string {
	if len(w.AdditionalDirectories) == 0 {
		return ""
	}
	var note strings.Builder
	note.WriteString("Runtime context: the following additional directories are access-authorized for this run. Relative paths still resolve from the primary workspace. These directories do not contribute AGENTS.md or other project instructions.")
	for _, path := range w.AdditionalDirectories {
		note.WriteString("\n- " + model.ContextScalar(path))
	}
	return note.String()
}

func gitMetadata(path string, limit int64) string {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return ""
	}
	f, err := os.OpenFile(path, os.O_RDONLY|gitMetadataFlags, 0)
	if err != nil {
		return ""
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil || !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return ""
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || int64(len(b)) > limit {
		return ""
	}
	return string(b)
}

func gitLocation(base, path string) string {
	if filepath.IsAbs(path) {
		return path
	}
	return filepath.Join(base, path)
}

var githubOrigin = regexp.MustCompile(`^(?:https://github\.com/|git@github\.com:|ssh://git@github\.com/)([[:alnum:]_.-]+)/([[:alnum:]_.-]+)$`)

func turnGitInfo(root string) (branch, worktree, repo string) {
	deadline := time.Now().Add(50 * time.Millisecond)
	dir := filepath.Join(root, ".git")
	info, err := os.Lstat(dir)
	if err != nil || (!info.IsDir() && !info.Mode().IsRegular()) {
		return "", "unknown", ""
	}
	if target, ok := strings.CutPrefix(strings.TrimSpace(gitMetadata(dir, 4096)), "gitdir:"); ok {
		dir = gitLocation(root, strings.TrimSpace(target))
	}
	head := strings.TrimSpace(gitMetadata(filepath.Join(dir, "HEAD"), 4096))
	if head == "" {
		return "", "unknown", ""
	}
	if ref, ok := strings.CutPrefix(head, "ref:"); ok {
		branch = strings.TrimPrefix(strings.TrimSpace(ref), "refs/heads/")
	} else {
		branch = "detached:" + head[:min(len(head), 12)]
	}
	common := dir
	if rel := strings.TrimSpace(gitMetadata(filepath.Join(dir, "commondir"), 4096)); rel != "" {
		common = gitLocation(dir, rel)
	}
	var origin bool
	for _, line := range strings.Split(gitMetadata(filepath.Join(common, "config"), 16<<10), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "[") {
			origin = strings.Join(strings.Fields(line), " ") == `[remote "origin"]`
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !origin || !ok || strings.TrimSpace(key) != "url" {
			continue
		}
		match := githubOrigin.FindStringSubmatch(strings.TrimSuffix(strings.TrimSpace(value), ".git"))
		if len(match) == 3 && match[1] != "." && match[1] != ".." && match[2] != "." && match[2] != ".." {
			repo = match[1] + "/" + match[2]
		}
		break
	}
	return branch, trackedWorktreeState(root, dir, deadline), repo
}

// A small index can prove a tracked file changed. Matching entries cannot
// establish a clean worktree, since staged changes and untracked files may exist.
func trackedWorktreeState(root, dir string, deadline time.Time) string {
	for _, name := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply", "index.lock"} {
		_, err := os.Lstat(filepath.Join(dir, name))
		if os.IsNotExist(err) {
			continue
		}
		if err != nil || name == "index.lock" {
			return "unknown"
		}
		return "dirty"
	}
	data := []byte(gitMetadata(filepath.Join(dir, "index"), 16<<10))
	u32 := binary.BigEndian.Uint32
	if len(data) < 12 || string(data[:4]) != "DIRC" || u32(data[4:]) < 2 || u32(data[4:]) > 3 || u32(data[8:]) > 32 {
		return "unknown"
	}
	count := u32(data[8:])
	data = data[12:]
	for range count {
		if len(data) < 63 || time.Now().After(deadline) {
			return "unknown"
		}
		flags := binary.BigEndian.Uint16(data[60:])
		if flags&0x3000 != 0 {
			return "dirty"
		}
		if flags&0x4000 != 0 || u32(data[24:])&0170000 != 0100000 {
			return "unknown"
		}
		path, _, ok := strings.Cut(string(data[62:]), "\x00")
		if !ok || !filepath.IsLocal(path) || filepath.ToSlash(filepath.Clean(path)) != path || path == "." {
			return "unknown"
		}
		if n := int(flags & 0xfff); n != 0xfff && n != len(path) {
			return "unknown"
		}
		size := (63 + len(path) + 7) &^ 7
		if size > len(data) {
			return "unknown"
		}
		info, err := os.Lstat(filepath.Join(root, path))
		if os.IsNotExist(err) {
			return "dirty"
		}
		if err != nil {
			return "unknown"
		}
		if !info.Mode().IsRegular() || info.Size() != int64(u32(data[36:])) || info.ModTime().Unix() != int64(u32(data[8:])) || info.ModTime().Nanosecond() != int(u32(data[12:])) {
			return "dirty"
		}
		data = data[size:]
	}
	return "unknown"
}
