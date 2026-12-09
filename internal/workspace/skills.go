package workspace

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/profile"
	"gx/internal/safepath"
)

type Skill struct {
	Name               string `json:"name"`
	Description        string `json:"description,omitempty"`
	Path               string `json:"path"`
	MenuSource         string `json:"-"`
	MenuDescription    string `json:"-"`
	ModName            string `json:"mod,omitempty"`
	location           string
	candidate, primary string
	identity           os.FileInfo
}

// MenuGroup orders equally ranked matches without changing discovery precedence.
func (s Skill) MenuGroup() int {
	switch s.MenuSource {
	case "global .gx":
		return 0
	case "workspace .gx", "workspace .fx", "workspace skills/":
		return 1
	}
	if s.ModName != "" {
		return 2
	}
	return 3
}

// workspaceSkillParents follows fx's nearest-first discovery. Inside the
// user's home, the home directory itself is reserved for global roots.
// Elsewhere, only a containing Git checkout grants ancestor scope.
func workspaceSkillParents(root, home string) []string {
	var parents []string
	var foundRepo bool
	repoDepth := 1
	for dir := root; ; dir = filepath.Dir(dir) {
		if dir == home {
			return parents
		}
		parents = append(parents, dir)
		if !foundRepo && isGitRoot(dir) {
			repoDepth = len(parents)
			foundRepo = true
		}
		if filepath.Dir(dir) == dir {
			return parents[:repoDepth]
		}
	}
}

func isGitRoot(dir string) bool {
	info, err := os.Lstat(filepath.Join(dir, ".git"))
	return err == nil && (info.IsDir() || info.Mode().IsRegular())
}

type skillRoot struct{ path, authority, modName, label string }

func (w *Workspace) skillRoots(modRoots []profile.ModSkillRoot) []skillRoot {
	home, _ := os.UserHomeDir()
	if home != "" {
		home, _ = filepath.EvalSymlinks(home)
	}
	var roots []skillRoot
	for _, parent := range workspaceSkillParents(w.Root, home) {
		for _, name := range []string{".gx/skills", ".fx/skills", "skills", ".opencode/skills", ".codex/skills", ".claude/skills", ".agents/skills", ".claw/skills"} {
			label := strings.TrimSuffix(name, "/skills")
			if name == "skills" {
				label = "skills/"
			}
			roots = append(roots, skillRoot{path: filepath.Join(parent, name), authority: parent, label: "workspace " + label})
		}
	}
	// The CLI stores managed data alongside its Codex credential.
	roots = append(roots, skillRoot{path: filepath.Join(filepath.Dir(w.authPath), "skills"), label: "global .gx"})
	for _, mod := range modRoots {
		roots = append(roots, skillRoot{path: mod.Path, modName: mod.Name, label: "mod " + mod.Name})
	}
	if home != "" {
		for _, name := range []string{".config/opencode/skills", ".codex/skills", ".claude/skills", ".agents/skills", ".claw/skills"} {
			roots = append(roots, skillRoot{path: filepath.Join(home, name), authority: home, label: "global " + filepath.Base(filepath.Dir(name))})
		}
	}
	return roots
}

// Resolve links only into the discovery scope or an explicit user authority.
// The managed profile root has no authority and therefore admits no links.
func (w *Workspace) skillPath(logical string, root skillRoot) (string, bool) {
	target, err := filepath.EvalSymlinks(logical)
	if err != nil {
		return "", false
	}
	if root.authority == "" {
		return target, target == logical
	}
	inside := func(base string) bool {
		rel, err := filepath.Rel(base, target)
		return err == nil && (rel == "." || filepath.IsLocal(rel))
	}
	if inside(root.authority) {
		return target, true
	}
	for _, base := range w.skillAuthorities {
		if inside(base) {
			return target, true
		}
	}
	return "", false
}

func (w *Workspace) SkillCatalog() []Skill {
	skills, _ := w.DiscoverSkills()
	return skills
}

func (w *Workspace) DiscoverSkills() ([]Skill, []string) {
	skills, diagnostics, release := w.DiscoverSkillsPinned()
	defer release()
	return skills, diagnostics.Messages
}

type SkillDiagnostics struct {
	Messages          []string
	skippedCandidates int
	incompleteRoots   int
}

func (d SkillDiagnostics) MenuWarning() string {
	if d.skippedCandidates == 0 && d.incompleteRoots == 0 {
		return ""
	}
	missing := "0"
	if d.incompleteRoots > 0 {
		missing = "unknown"
	}
	return fmt.Sprintf("<skill_discovery_warning skipped_candidate_count=\"%d\" incomplete_root_count=\"%d\" missing_from_incomplete_roots=\"%s\" />\n", d.skippedCandidates, d.incompleteRoots, missing)
}

// DiscoverSkillsPinned keeps mod files readable for the lifetime of a turn.
func (w *Workspace) DiscoverSkillsPinned() ([]Skill, SkillDiagnostics, func()) {
	modPaths, release := profile.PinModSkillRoots(filepath.Dir(w.authPath))
	var diagnostics SkillDiagnostics
	warn := func(path string) {
		diagnostics.Messages = append(diagnostics.Messages, fmt.Sprintf("Linked skill path %q is unavailable. Check the link or authorize its external location with skill_symlink_authorities.", path))
	}
	skills := []Skill{}
	seen := map[string]bool{}
	for _, root := range w.skillRoots(modPaths) {
		dir, ok := w.skillPath(root.path, root)
		if !ok {
			if info, err := os.Lstat(root.path); err == nil && info.Mode()&os.ModeSymlink != 0 {
				warn(root.path)
				diagnostics.incompleteRoots++
			}
			continue
		}
		f, err := safepath.Open(dir, true)
		var entries []os.DirEntry
		if err == nil {
			entries, err = f.ReadDir(-1)
			f.Close()
		}
		if err != nil {
			if !os.IsNotExist(err) {
				diagnostics.incompleteRoots++
				diagnostics.Messages = append(diagnostics.Messages, fmt.Sprintf("Unable to read skill root %q.", root.path))
			}
			continue
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
		for _, entry := range entries {
			if !entry.IsDir() && entry.Type()&os.ModeSymlink == 0 {
				continue
			}
			logical := filepath.Join(root.path, entry.Name())
			candidate, ok := w.skillPath(logical, root)
			if !ok && entry.Type()&os.ModeSymlink != 0 {
				warn(logical)
				diagnostics.skippedCandidates++
			}
			if !ok || seen[candidate] {
				continue
			}
			primary, ok := w.skillPath(filepath.Join(candidate, "SKILL.md"), root)
			if !ok {
				if info, err := os.Lstat(filepath.Join(candidate, "SKILL.md")); err == nil && info.Mode()&os.ModeSymlink != 0 {
					warn(filepath.Join(logical, "SKILL.md"))
					diagnostics.skippedCandidates++
				}
				continue
			}
			name, description, summary, identity := w.skillMetadata(primary, entry.Name())
			if name == "" {
				diagnostics.skippedCandidates++
				continue
			}
			seen[candidate] = true
			location, _ := w.relative(filepath.Join(logical, "SKILL.md"))
			skills = append(skills, Skill{Name: name, Description: description, Path: location, ModName: root.modName, MenuSource: root.label, MenuDescription: summary, candidate: candidate, primary: primary, identity: identity})
		}
	}
	assignSkillLocations(skills)
	return skills, diagnostics, release
}

// Scope the root indexes to the ordered catalog. Relative workspace paths
// keep equivalent worktrees interoperable, as in fx's catalog_namespace.
func assignSkillLocations(skills []Skill) {
	hash := sha256.New()
	hash.Write([]byte("fx-skill-locations"))
	roots := make(map[string]int)
	seen := make(map[[2]string]bool)
	for _, s := range skills {
		key := [2]string{s.Name, s.Description}
		if seen[key] {
			continue
		}
		seen[key] = true
		dir := filepath.Dir(s.Path)
		root := filepath.Dir(dir)
		if _, ok := roots[root]; !ok {
			roots[root] = len(roots)
		}
		for _, value := range []string{s.Name, filepath.ToSlash(dir)} {
			hash.Write(binary.LittleEndian.AppendUint64(nil, uint64(len(value))))
			hash.Write([]byte(value))
		}
	}
	namespace := binary.LittleEndian.Uint64(hash.Sum(nil))
	for i, s := range skills {
		skills[i].location = ""
		dir := filepath.Dir(s.Path)
		if index, ok := roots[filepath.Dir(dir)]; ok {
			leaf := escapeSkillLeaf(filepath.Base(dir))
			skills[i].location = fmt.Sprintf("skill:%016x:%d/%s", namespace, index, leaf)
		}
	}
}

func escapeSkillLeaf(leaf string) string {
	return strings.ReplaceAll(url.QueryEscape(leaf), "+", "%20")
}

func (s Skill) modelLocation() string {
	if s.location != "" {
		return s.location
	}
	return s.Path
}

func (w *Workspace) skillMetadata(path, fallback string) (string, string, string, os.FileInfo) {
	f, err := safepath.Open(path, false)
	if err != nil {
		return "", "", "", nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", "", "", nil
	}
	private, err := w.credential()
	if err != nil || private.matches(path, info) {
		return "", "", "", nil
	}
	const limit = 64 << 10
	lines := bufio.NewScanner(io.LimitReader(f, limit+1))
	if !lines.Scan() || lines.Text() != "---" {
		if lines.Err() == nil && validSkillDirectoryName(fallback) {
			return fallback, "", "", info
		}
		return "", "", "", nil
	}
	var name, description, firstLine string
	var literal bool
	var inDescription, blockDescription, closed bool
	for lines.Scan() {
		line := lines.Text()
		if line == "---" {
			closed = true
			break
		}
		if !utf8.ValidString(line) {
			return "", "", "", nil
		}
		if strings.HasPrefix(line, " ") {
			if inDescription {
				if !blockDescription && strings.Contains(line, ": ") {
					return "", "", "", nil
				}
				if literal && firstLine == "" {
					firstLine = strings.TrimSpace(line)
				}
				description = strings.TrimSpace(description + " " + strings.TrimSpace(line))
			}
			continue
		}
		key, value, _ := strings.Cut(line, ":")
		value = strings.TrimSpace(value)
		if len(value) >= 2 && (value[0] == '"' || value[0] == '\'') && value[0] == value[len(value)-1] {
			value = value[1 : len(value)-1]
		}
		inDescription = key == "description"
		blockDescription = false
		switch key {
		case "name":
			name = value
		case "description":
			firstLine = ""
			literal = value == "|" || value == "|-"
			description = value
			switch value {
			case ">", ">-", "|", "|-":
				blockDescription = true
				description = ""
			}
		}
	}
	if !closed || len(name) > 256 || strings.IndexFunc(name+description, unicode.IsControl) >= 0 {
		return "", "", "", nil
	}
	if firstLine == "" {
		firstLine = description
	}
	return name, description, firstLine, info
}

const skillHeader = "\nAvailable skills in discovery order (use toolbox open with the selected location):\n["

func distinctMenuSkills(all []Skill) []Skill {
	seen := map[[2]string]bool{}
	skills := make([]Skill, 0, len(all))
	for _, s := range all {
		key := [2]string{s.Name, s.Description}
		if !seen[key] {
			seen[key] = true
			skills = append(skills, s)
		}
	}
	return skills
}

func (w *Workspace) skillListBudget(window uint32) (int, bool) {
	if catalog, ok := w.ContextLimits[skillCatalog]; ok {
		return catalog.bytes, false
	}
	if window > 0 {
		return int(min(uint64(emergencyContextBytes), 4*max(uint64(1), uint64(window)*2/100))), false
	}
	return 8000, true
}

// Model-visible catalog. The terminal picker still has every discovered
// skill. Fit identities first, then share remaining space across descriptions.
func (w *Workspace) SkillInstructions(window uint32, all []Skill) string {
	skills := distinctMenuSkills(all)
	if len(skills) == 0 {
		return ""
	}
	limit, characters := w.skillListBudget(window)
	cost := func(s string) int {
		if characters {
			return utf8.RuneCountInString(s)
		}
		return len(s)
	}
	type row struct {
		prefix, description string
		end                 int
	}
	var rows []row
	available := limit - cost(skillHeader) - 1
	marker := ""
	for i, skill := range skills {
		name, _ := json.Marshal(skill.Name)
		path, _ := json.Marshal(skill.modelLocation())
		prefix := fmt.Sprintf(`{"name":%s,"location":%s,"description":"`, name, path)
		if i > 0 {
			prefix = "," + prefix
		}
		remaining := available - cost(prefix) - 2
		// Keep a count when the next identity cannot fit. A catalog smaller
		// than its header can still report the number of omitted skills.
		if remaining < 0 {
			break
		}
		desc := w.promptDescription(skill.Description)
		encoded, _ := json.Marshal(desc)
		escaped := string(encoded[1 : len(encoded)-1])
		if n, ok := w.ContextLimits[skillDescription]; ok && len(escaped) > n.bytes {
			end := 0
			for end < len(escaped) {
				size := jsonScalarBytes(escaped[end:])
				if end+size > n.bytes {
					break
				}
				end += size
			}
			escaped = escaped[:end]
		}
		rows = append(rows, row{prefix: prefix, description: escaped})
		available = remaining
	}
	if len(rows) < len(skills) {
		for {
			marker = fmt.Sprintf("\nOmitted skills: %d.", len(skills)-len(rows))
			if available >= cost(marker) {
				available -= cost(marker)
				break
			}
			if len(rows) == 0 {
				if cost(marker) <= limit {
					return marker
				}
				return ""
			}
			last := rows[len(rows)-1]
			available += cost(last.prefix) + 2
			rows = rows[:len(rows)-1]
		}
	}
	active := make([]int, len(rows))
	for i := range active {
		active[i] = i
	}
	for available > 0 && len(active) > 0 {
		next := active[:0]
		for _, i := range active {
			r := &rows[i]
			rest := r.description[r.end:]
			if rest == "" {
				continue
			}
			size := jsonScalarBytes(rest)
			n := cost(rest[:size])
			if n > available {
				continue
			}
			r.end += size
			available -= n
			if r.end < len(r.description) {
				next = append(next, i)
			}
		}
		active = next
	}
	var b strings.Builder
	b.WriteString(skillHeader)
	for _, r := range rows {
		b.WriteString(r.prefix)
		b.WriteString(r.description[:r.end])
		b.WriteString(`"}`)
	}
	b.WriteByte(']')
	b.WriteString(marker)
	return b.String()
}

func (w *Workspace) promptDescription(s string) string {
	if limit, ok := w.ContextLimits[skillDescription]; ok {
		n := limit.bytes
		if len(s) <= n {
			return s
		}
		for n > 0 && !utf8.RuneStart(s[n]) {
			n--
		}
		return s[:n]
	}
	if utf8.RuneCountInString(s) <= 200 {
		return s
	}
	end := 0
	for range 197 {
		_, size := utf8.DecodeRuneInString(s[end:])
		end += size
	}
	if strings.IndexByte(asciiSpaces, s[end]) < 0 {
		if last := strings.LastIndexAny(s[:end], asciiSpaces); last >= end/2 {
			end = last
		}
	}
	return strings.TrimRight(s[:end], asciiSpaces+",;:") + "..."
}

func jsonScalarBytes(s string) int {
	if s[0] == '\\' {
		if s[1] == 'u' {
			return 6
		}
		return 2
	}
	_, n := utf8.DecodeRuneInString(s)
	return n
}
