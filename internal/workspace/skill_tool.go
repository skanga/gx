package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"

	"gx/internal/safepath"
)

type skillRead struct {
	skill            Skill
	resource         string
	resourceIdentity os.FileInfo
	legacy           bool
	offset           int
	currentWarning   string
}

// Name-only calls and retries using a newly advertised catalog need current
// discovery. Locations from the turn's original catalog retain that binding.
func advertisedSkillLocation(location string, catalog []Skill) bool {
	if !strings.HasPrefix(location, "skill:") {
		return false
	}
	normalized, err := canonicalSkillLocation(location, catalog)
	if err != nil {
		return false
	}
	for _, s := range catalog {
		if s.location == normalized {
			return true
		}
	}
	return false
}

// Canonicalize only the opaque selector. Never interpret its decoded leaf as
// a filesystem path; resolution is an exact lookup in the discovered catalog.
func canonicalSkillLocation(location string, catalog []Skill) (string, error) {
	invalid := errors.New("invalid skill location")
	ns, rest, ok := strings.Cut(strings.TrimPrefix(location, "skill:"), ":")
	namespace, err := strconv.ParseUint(ns, 16, 64)
	if !ok || len(ns) != 16 || err != nil {
		return "", invalid
	}
	prefix := fmt.Sprintf("skill:%016x:", namespace)
	if len(catalog) == 0 || !strings.HasPrefix(catalog[0].location, prefix) {
		return "", errors.New("stale skill location; select a location from the current catalog")
	}
	index, encoded, ok := strings.Cut(rest, "/")
	root, err := strconv.ParseUint(index, 10, 64)
	if !ok || err != nil {
		return "", invalid
	}
	leaf, err := url.PathUnescape(encoded)
	if err != nil || leaf == "" || leaf == "." || leaf == ".." || strings.ContainsAny(leaf, "/\\\x00") || !utf8.ValidString(leaf) {
		return "", invalid
	}
	return fmt.Sprintf("%s%d/%s", prefix, root, escapeSkillLeaf(leaf)), nil
}

func (w *Workspace) prepareSkill(call model.Call, catalog []Skill) (*Action, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call.Arguments), &fields); err != nil {
		return nil, err
	}
	args := make(map[string]string)
	for _, key := range []string{"name", "location", "resource"} {
		if raw, ok := fields[key]; ok {
			var value *string
			if err := json.Unmarshal(raw, &value); err != nil || value == nil {
				return nil, fmt.Errorf("skill field %q must be a string", key)
			}
			args[key] = *value
		}
	}
	_, named := args["name"]
	location, located := args["location"]
	if !named && !located {
		return nil, errors.New("skill requires an advertised location")
	}
	read := &skillRead{resource: "SKILL.md", legacy: named}
	if raw, ok := fields["offset"]; ok {
		var offset *int
		if err := json.Unmarshal(raw, &offset); err != nil || offset == nil || !named || *offset < 0 {
			return nil, errors.New("skill offset requires a named skill and a non-negative integer")
		}
		read.offset = *offset
	}
	if args["resource"] != "" {
		read.resource = args["resource"]
	}
	if !fs.ValidPath(read.resource) || read.resource == "." || strings.ContainsAny(read.resource, "\\:") || !filepath.IsLocal(filepath.FromSlash(read.resource)) {
		return nil, errors.New("invalid skill resource path")
	}
	// Resolve opaque locations against the catalog advertised for this turn.
	// Named and filesystem references can also load newly installed skills.
	var summary string
	if !advertisedSkillLocation(location, catalog) {
		var diagnostics SkillDiagnostics
		var release func()
		catalog, diagnostics, release = w.DiscoverSkillsPinned()
		defer release()
		summary = diagnostics.Summary()
	} else if len(catalog) > 0 {
		summary = catalog[0].discoveryNotice
	}
	budget := w.MaxToolResultBytes
	if summary != "" {
		budget -= min(budget, uint64(len(discoveryMarker)))
	}
	action, err := w.resolveSkillRead(call, read, catalog, args, budget)
	if read.currentWarning != "" {
		summary = read.currentWarning
	}
	if err != nil && summary != "" {
		_, err = w.attachSkillWarning(summary, w.MaxToolResultBytes, "", err)
	}
	return action, err
}

func (w *Workspace) resolveSkillRead(call model.Call, read *skillRead, catalog []Skill, args map[string]string, budget uint64) (*Action, error) {
	name, named := args["name"]
	location, located := args["location"]
	if strings.HasPrefix(location, "skill:") {
		var err error
		location, err = canonicalSkillLocation(location, catalog)
		if err != nil {
			return nil, err
		}
	}
	var matches []Skill
	for _, skill := range catalog {
		if located && skill.Path != location && skill.modelLocation() != location {
			continue
		}
		if named && skill.Name != name {
			if located {
				return nil, skillLookupError(name, location, true, budget)
			}
			continue
		}
		matches = append(matches, skill)
	}
	if len(matches) > 1 {
		return nil, ambiguousSkillError(name, matches, budget)
	}
	if len(matches) == 0 {
		return nil, skillLookupError(name, location, false, budget)
	}
	read.skill = matches[0]
	return w.prepareSkillRead(call, read, budget)
}

func (w *Workspace) prepareSkillRead(call model.Call, read *skillRead, budget uint64) (*Action, error) {
	main := read.skill.Path
	if !filepath.IsAbs(main) {
		main = filepath.Join(w.Root, main)
	}
	// Reopen the advertised primary before preparing this action. Editors often
	// replace the inode on save. Keep the new identity pinned through execution.
	primary, err := filepath.EvalSymlinks(main)
	if err != nil || primary != read.skill.primary {
		return nil, skillLookupError(read.skill.Name, read.skill.modelLocation(), false, budget)
	}
	name, _, _, info, cause := w.skillMetadata(primary, filepath.Base(filepath.Dir(main)))
	if cause != "" || name != read.skill.Name {
		if cause != "" {
			item := SkillDiagnostic{Path: filepath.Dir(main), ModName: read.skill.ModName, Cause: cause}
			diagnostics := SkillDiagnostics{Items: slices.Concat(read.skill.diagnostics, []SkillDiagnostic{item})}
			read.currentWarning = diagnostics.Summary()
			if read.skill.discoveryNotice == "" {
				budget -= min(budget, uint64(len(discoveryMarker)))
			}
		}
		return nil, skillLookupError(read.skill.Name, read.skill.modelLocation(), cause == "", budget)
	}
	read.skill.identity = info
	raw := filepath.Join(filepath.Dir(main), filepath.FromSlash(read.resource))
	target := read.skill.primary
	if read.resource != "SKILL.md" {
		target = filepath.Join(read.skill.candidate, filepath.FromSlash(read.resource))
	}
	current, err := filepath.EvalSymlinks(raw)
	if err != nil || current != target {
		return nil, errors.New("linked or changed skill resource is unavailable")
	}
	read.resourceIdentity, err = os.Lstat(target)
	if err != nil {
		return nil, err
	}
	if !read.resourceIdentity.Mode().IsRegular() {
		return nil, errors.New("skill resource must be a regular file")
	}
	if err := w.checkFile(target); err != nil {
		return nil, err
	}
	return &Action{Call: call, Target: target, rawPath: raw, Routine: true, workspace: w, skill: read}, nil
}

func (a *Action) loadSkill(maxResult uint64) (string, error) {
	summary := a.skill.skill.discoveryNotice
	if summary == "" {
		return a.readSkillContent(maxResult)
	}
	budget := maxResult - min(uint64(len(discoveryMarker)), maxResult)
	body, err := a.readSkillContent(budget)
	return a.workspace.attachSkillWarning(summary, maxResult, body, err)
}

const discoveryMarker = "<skill_discovery_warning details=\"context_notice\" />\n"

func IsSkillContent(result string) bool {
	return strings.HasPrefix(strings.TrimPrefix(result, discoveryMarker), "<skill_content ")
}

func (w *Workspace) attachSkillWarning(summary string, maxResult uint64, body string, err error) (string, error) {
	prefix := discoveryMarker[:min(uint64(len(discoveryMarker)), maxResult)]
	remaining := maxResult - uint64(len(prefix))
	if w.SkillDiagnostic != nil {
		w.SkillDiagnostic(summary)
	}
	if err != nil {
		body = err.Error()
	}
	if uint64(len(body)) > remaining {
		end := int(remaining)
		for end > 0 && !utf8.RuneStart(body[end]) {
			end--
		}
		body = body[:end]
	}
	if err != nil {
		return "", errors.New(prefix + body)
	}
	return prefix + body, nil
}

func (a *Action) readSkillContent(maxResult uint64) (string, error) {
	read := a.skill
	main, err := a.workspace.resolve(read.skill.Path)
	if err != nil || main != read.skill.primary {
		return "", errors.New("selected skill changed; refresh its location")
	}
	current, err := filepath.EvalSymlinks(a.rawPath)
	if err != nil || current != a.Target {
		return "", errors.New("selected resource changed; refresh its location")
	}
	info, err := os.Lstat(main)
	expected := read.skill.identity
	if err != nil || !os.SameFile(info, expected) || info.Size() != expected.Size() || !info.ModTime().Equal(expected.ModTime()) {
		return "", errors.New("selected skill changed; refresh its location")
	}
	f, err := safepath.Open(a.Target, false)
	if err != nil {
		return "", err
	}
	defer f.Close()
	resourceInfo, err := f.Stat()
	if err != nil {
		return "", err
	}
	if !os.SameFile(read.resourceIdentity, resourceInfo) || !resourceInfo.Mode().IsRegular() || read.resource == "SKILL.md" && !os.SameFile(expected, resourceInfo) {
		return "", errors.New("invalid or changed skill file")
	}
	private, err := a.workspace.credential()
	if err != nil {
		return "", err
	}
	if private.matches(a.Target, resourceInfo) {
		return "", errPrivateFile
	}
	fileLimit, fileSource := a.workspace.ContextLimits.Resolve(skillFile, 1<<20)
	chunkLimit, chunkSource := a.workspace.ContextLimits.Resolve(skillChunk, 20<<10)
	body, _, err := boundedFileText(f, resourceInfo, fileLimit)
	if err != nil {
		return "", err
	}
	observed := resourceInfo.Size()
	name, resource := model.ContextScalar(read.skill.Name), model.ContextScalar(read.resource)
	notify := a.workspace.ContextNotice
	blocked := func(marker string) error {
		if notify != nil {
			notify(marker)
		}
		return errors.New(marker)
	}
	fileBlocked := fmt.Sprintf(`<context_limit name="skill_file_bytes" action="blocked_remainder" observed_bytes="%d" effective_bytes="%d" source="%s" resource="%s" override="--context-limit skill_file_bytes=BYTES|off" />`, observed, fileLimit, fileSource, resource)
	chunkBlocked := func(offset int) error {
		return blocked(fmt.Sprintf(`<context_limit name="skill_chunk_bytes" action="blocked" skill="%s" resource="%s" observed_bytes="%d" effective_bytes="%d" source="%s" offset="%d" override="--context-limit skill_chunk_bytes=BYTES|off" />`, name, resource, len(body)-offset, chunkLimit, chunkSource, offset))
	}
	if read.resource != "SKILL.md" {
		currentName, _, _, identity, _ := a.workspace.skillMetadata(main, filepath.Base(filepath.Dir(read.skill.Path)))
		if currentName != read.skill.Name || identity == nil || !os.SameFile(expected, identity) || identity.Size() != expected.Size() || !identity.ModTime().Equal(expected.ModTime()) {
			return "", errors.New("selected skill changed; refresh its location")
		}
	}
	if !read.legacy {
		if int64(len(body)) < observed {
			return "", blocked(fileBlocked)
		}
		if read.resource == "SKILL.md" {
			currentName, _, valid := readSkillMetadata(strings.NewReader(body), filepath.Base(filepath.Dir(read.skill.Path)))
			if !valid || currentName != read.skill.Name {
				return "", errors.New("selected skill changed; refresh its location")
			}
		}
		if _, configured := a.workspace.ContextLimits[skillChunk]; configured && len(body) > chunkLimit {
			return "", chunkBlocked(0)
		}
		result := fmt.Sprintf("<skill_content name=\"%s\" location=\"%s\" resource=\"%s\" complete=\"true\">\n%s\n</skill_content>", name, model.ContextScalar(read.skill.modelLocation()), resource, body)
		if uint64(len(result)) > maxResult {
			return "", errors.New("complete skill exceeds max_tool_result_bytes")
		}
		return result, nil
	}
	limit := min(len(body), fileLimit)
	if read.offset > limit || (read.offset < len(body) && !utf8.RuneStart(body[read.offset])) {
		return "", errors.New("skill offset must be at a valid UTF-8 boundary within the selected resource")
	}
	end := min(limit, read.offset+chunkLimit)
	if end < len(body) {
		for end > read.offset && !utf8.RuneStart(body[end]) {
			end--
		}
		if newline := strings.LastIndexByte(body[read.offset:end], '\n'); newline >= 0 {
			end = read.offset + newline + 1
		}
	}
	notice := ""
	if end < len(body) {
		if end == read.offset {
			return "", chunkBlocked(read.offset)
		}
		if notify != nil {
			notify(fmt.Sprintf("[context] skill resource \"%s/%s\" truncated: observed=%d bytes effective=%d bytes source=%s; continue with offset=%d or override with --context-limit skill_chunk_bytes=BYTES|off", name, resource, len(body)-read.offset, chunkLimit, chunkSource, end))
		}
		notice = fmt.Sprintf("\n<context_limit name=\"skill_chunk_bytes\" action=\"truncated\" observed_bytes=\"%d\" effective_bytes=\"%d\" source=\"%s\" next_offset=\"%d\" override=\"--context-limit skill_chunk_bytes=BYTES|off\" />", len(body)-read.offset, chunkLimit, chunkSource, end)
	}
	if end == len(body) && int64(end) < observed {
		if end == read.offset {
			return "", blocked(fileBlocked)
		}
		if notify != nil {
			notify(fmt.Sprintf("[context] skill resource \"%s/%s\" remainder blocked: observed=%d bytes effective=%d bytes source=%s; override with --context-limit skill_file_bytes=BYTES|off", name, resource, observed, fileLimit, fileSource))
		}
		notice = "\n" + fileBlocked
	}
	return fmt.Sprintf("<skill_content name=\"%s\" resource=\"%s\" offset=\"%d\" next_offset=\"%d\">\n%s%s\n</skill_content>", name, resource, read.offset, end, body[read.offset:end], notice), nil
}
