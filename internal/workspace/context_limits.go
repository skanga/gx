package workspace

import (
	"bufio"
	"cmp"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/safepath"
)

const emergencyContextBytes = 64 << 20
const instructionFile = "project_instruction_file_bytes"
const instructionTotal = "project_instructions_total_bytes"
const skillDescription = "skill_description_bytes"
const skillCatalog = "skill_catalog_bytes"
const skillChunk = "skill_chunk_bytes"
const skillFile = "skill_file_bytes"

type contextLimit struct {
	bytes  int
	source string
}

type ContextLimits map[string]contextLimit

// Apply overrides only the specified keys.
func (limits *ContextLimits) Apply(overrides ContextLimits) {
	if len(overrides) == 0 {
		return
	}
	if *limits == nil {
		*limits = ContextLimits{}
	}
	maps.Copy(*limits, overrides)
}

func (limits *ContextLimits) Set(spec string) error {
	key, value, ok := strings.Cut(spec, "=")
	key, value = strings.TrimSpace(key), strings.TrimSpace(value)
	if !ok || key == "" || value == "" {
		return errors.New("expected context limit name=bytes|off")
	}
	return limits.set(key, value, "command line")
}

func (limits *ContextLimits) set(key, value, source string) error {
	switch key {
	case instructionFile, instructionTotal, skillDescription, skillCatalog, skillChunk, skillFile, "mcp_server_instructions_bytes", "mcp_selected_schema_bytes", "mcp_search_result_bytes", "mcp_description_bytes", "image_adapter_output_bytes":
	default:
		return fmt.Errorf("unknown context limit %q", key)
	}
	n := uint64(emergencyContextBytes)
	if !strings.EqualFold(value, "off") {
		var err error
		n, err = strconv.ParseUint(value, 10, 64)
		if err != nil {
			return fmt.Errorf("invalid context limit %q", value)
		}
	}
	if *limits == nil {
		*limits = ContextLimits{}
	}
	(*limits)[key] = contextLimit{int(min(n, emergencyContextBytes)), source}
	return nil
}

func (limits ContextLimits) Resolve(key string, defaultBytes int) (int, string) {
	if n, ok := limits[key]; ok {
		return n.bytes, n.source
	}
	return defaultBytes, "compiled default"
}

// Profile limits belong to the user. A repository cannot change them via .gx.json.
func loadProfileLimits(layers []profile.SettingsLayer) (ContextLimits, error) {
	var limits ContextLimits
	for _, layer := range layers {
		for key, raw := range layer.Limits {
			value := string(raw)
			if raw[0] == '"' {
				if err := json.Unmarshal(raw, &value); err != nil {
					return nil, err
				}
			}
			if err := limits.set(key, value, layer.Origin+" settings"); err != nil {
				return nil, fmt.Errorf("%s: %s context_limits.%s: %w", profile.SettingsFile, layer.Origin, key, err)
			}
		}
	}
	return limits, nil
}

// Validate all input while retaining only the configured UTF-8 prefix.
func (w *Workspace) instructionBlock(file, sourcePath, rel string, rule *ScopedRule, attachment bool) (text, marker string, err error) {
	limit, source := w.ContextLimits.Resolve(instructionFile, 64<<10)
	readError := func(err error) (string, string, error) {
		if attachment {
			return "", w.instructionOmission(sourcePath, rel, "unreadable rule file", "make the rule file readable UTF-8"), nil
		}
		return "", "", err
	}
	f, err := safepath.Open(file, false)
	if err != nil {
		return readError(err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return readError(err)
	}
	private, err := w.credential()
	if err != nil {
		return readError(err)
	}
	if !info.Mode().IsRegular() {
		return readError(errNotRegular)
	}
	if private.matches(file, info) {
		return readError(errPrivateFile)
	}
	if info.Size() > emergencyContextBytes {
		return "", w.instructionOmission(sourcePath, rel, "oversized rule file", fmt.Sprintf("keep the rule file smaller than %d bytes", emergencyContextBytes)), nil
	}
	content, hasContent, err := boundedFileText(f, info, limit)
	if err != nil {
		return readError(err)
	}
	if !hasContent {
		return "", "", nil
	}
	if w.AllowInstruction != nil {
		allow, err := w.AllowInstruction(sourcePath, info)
		if err != nil {
			return "", "", err
		}
		if !allow {
			return "", w.instructionOmission(sourcePath, rel, "a hook left it out", "check the hook that left it out"), nil
		}
	}
	observed := int(info.Size())

	if observed > limit {
		marker = fmt.Sprintf("\n<context_limit name=\"%s\" action=\"truncated\" source_file=\"%s\" observed_bytes=\"%d\" effective_bytes=\"%d\" source=\"%s\" override=\"--context-limit %s=BYTES|off\" />", instructionFile, model.ContextScalar(filepath.ToSlash(rel)), observed, limit, source, instructionFile)
		if w.ContextNotice != nil {
			w.ContextNotice(fmt.Sprintf("[context] project instruction file \"%s\" truncated: observed=%d bytes effective=%d bytes source=%s; override with --context-limit %s=BYTES|off", model.ContextScalar(sourcePath), observed, limit, source, instructionFile))
		}
	}
	if rule != nil {
		size, mtime, ctime, inode := instructionFileMetadata(f, info)
		// fx stores this native-endian Wyhash as an exactly representable JSON number.
		var data [32]byte
		for i, v := range []uint64{size, mtime, ctime, inode} {
			binary.NativeEndian.PutUint64(data[i*8:], v)
		}
		*rule = ScopedRule{Source: model.NoteSource{Path: sourcePath, Stamp: (toolboxWyhash(data[:]) & ((1 << 53) - 1)) | 1}, Relative: filepath.ToSlash(rel), Content: model.EscapeCarriedTags(strings.Trim(content, " \t\r\n"))}
	}
	return fmt.Sprintf("\n[%s]\n%s\n", model.ContextScalar(filepath.ToSlash(rel)), model.EscapeCarriedTags(content)), marker, nil
}

func (w *Workspace) instructionOmission(path, rel, reason, repair string) string {
	if w.ContextNotice != nil {
		w.ContextNotice(fmt.Sprintf("[context] project instructions action=omitted reason=%s source=\"%s\"; repair=%s", reason, model.ContextScalar(path), repair))
	}
	return fmt.Sprintf("<project-rules-omitted from=\"%s\" reason=\"%s\" />", model.ContextScalar(filepath.ToSlash(rel)), reason)
}

type ScopedRule struct {
	Source            model.NoteSource
	Relative, Content string
}

// A project rule may link to another regular file within its own folder.
func linkedInstruction(file, extraAuthority string) (string, os.FileInfo, bool) {
	resolved, err := filepath.EvalSymlinks(file)
	if err != nil {
		return "", nil, false
	}
	if _, inside := relativeTo(filepath.Dir(file), resolved); !inside {
		if extraAuthority == "" {
			return "", nil, false
		}
		if _, allowed := relativeTo(extraAuthority, resolved); !allowed {
			return "", nil, false
		}
	}
	info, err := os.Lstat(resolved)
	if err != nil || !info.Mode().IsRegular() {
		return "", nil, false
	}
	return resolved, info, true
}

func (w *Workspace) collectInstructionBlocks(dirs []string, scoped *[]ScopedRule, attachment bool) (string, string, error) {
	type instruction struct {
		file, block string
		bytes       int
		rule        ScopedRule
	}
	total, source := w.ContextLimits.Resolve(instructionTotal, 128<<10)
	var files []instruction
	var omitted, markers []string
	applicable := 0
	for visit := range dirs {
		dir := dirs[visit]
		if !attachment {
			// Tool targets have a single ancestor chain, ordered from its root.
			dir = dirs[len(dirs)-1-visit]
		}
		file := filepath.Join(dir, "AGENTS.md")
		info, err := os.Lstat(file)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			if attachment || scoped != nil {
				markers = append(markers, w.instructionOmission(file, file, "unreadable rule file", "make the rule file readable UTF-8"))
				continue
			}
			return "", "", err
		}
		resolved := file
		if info.Mode()&os.ModeSymlink != 0 {
			var ok bool
			resolved, info, ok = linkedInstruction(file, "")
			if !ok {
				markers = append(markers, w.instructionOmission(file, file, "symlinked rule file", "replace the symlink with a regular file"))
				continue
			}
		}
		if !info.Mode().IsRegular() && (attachment || scoped != nil) {
			markers = append(markers, w.instructionOmission(file, file, "non-regular rule file", "replace the source with a regular file"))
			continue
		}
		if info.Size() == 0 && info.Mode().IsRegular() {
			continue
		}
		rel, _ := w.relative(file)
		entry := instruction{file: file}
		var rule *ScopedRule
		if scoped != nil && dir != w.Root {
			rule = &entry.rule
		}
		block, marker, err := w.instructionBlock(resolved, file, rel, rule, attachment || scoped != nil)
		if err != nil {
			return "", "", err
		}
		// Only readable, nonblank rules accepted by the hook consume a slot.
		if block != "" && dir != w.Root {
			applicable++
			if applicable > 32 {
				markers = append(markers, w.instructionOmission(file, rel, "selection cap", "reduce applicable AGENTS.md files"))
				continue
			}
		}
		if marker != "" {
			markers = append(markers, strings.TrimSpace(marker))
		}
		if block != "" {
			entry.bytes = len(block)
			if entry.bytes <= total {
				entry.block = block
			} else {
				entry.rule = ScopedRule{}
			}
			files = append(files, entry)
		}
	}
	depth := func(path string) int { return strings.Count(path, string(filepath.Separator)) }
	slices.SortFunc(files, func(a, b instruction) int {
		return cmp.Or(cmp.Compare(depth(a.file), depth(b.file)), strings.Compare(a.file, b.file))
	})
	used, observed := 0, 0
	blocks := make([]string, len(files))
	for visit := range files {
		i := visit - 1
		if visit == 0 {
			i = len(files) - 1
		}
		entry := &files[i]
		observed += entry.bytes
		if entry.bytes > total-used {
			entry.rule = ScopedRule{}
			omitted = append(omitted, model.ContextScalar(entry.file))
			continue
		}
		blocks[i] = entry.block
		used += entry.bytes
	}

	result := strings.TrimSpace(strings.Join(blocks, ""))
	if len(omitted) > 0 {
		marker := fmt.Sprintf("<context_limit name=\"%s\" action=\"omitted\" omitted_count=\"%d\" observed_bytes=\"%d\" effective_bytes=\"%d\" source=\"%s\" override=\"--context-limit %s=BYTES|off\" />", instructionTotal, len(omitted), observed, total, source, instructionTotal)
		markers = append(markers, marker)
		if w.ContextNotice != nil {
			w.ContextNotice(fmt.Sprintf("[context] project instructions omitted %d source(s) (%s): observed=%d bytes effective=%d bytes source=%s; override with --context-limit %s=BYTES|off", len(omitted), strings.Join(omitted, ", "), observed, total, source, instructionTotal))
		}
	}
	for _, entry := range files {
		if entry.rule.Source.Path != "" {
			*scoped = append(*scoped, entry.rule)
		}
	}
	return result, strings.Join(markers, "\n\n"), nil
}

// Validate the resource through the safety ceiling and retain a line-safe
// prefix. The lookahead completes a UTF-8 sequence crossing that ceiling.
func boundedFileText(f *os.File, info os.FileInfo, limit int) (string, bool, error) {
	reader := bufio.NewReader(io.LimitReader(f, emergencyContextBytes+utf8.UTFMax-1))
	var body strings.Builder
	observed := 0
	hasContent := false
	for int64(observed) < info.Size() && observed < emergencyContextBytes {
		r, size, err := reader.ReadRune()
		if err != nil {
			return "", false, err
		}
		if r == 0 || r == utf8.RuneError && size == 1 {
			return "", false, fmt.Errorf("%s contains binary data", f.Name())
		}
		if r != ' ' && r != '\t' && r != '\r' && r != '\n' {
			hasContent = true
		}
		observed += size
		if observed <= limit {
			body.WriteRune(r)
		}
	}
	final, err := f.Stat()
	if err != nil {
		return "", false, err
	}
	if final.Size() != info.Size() || !final.ModTime().Equal(info.ModTime()) {
		return "", false, fmt.Errorf("%s changed during read", f.Name())
	}
	prefix := body.String()
	if int64(len(prefix)) < info.Size() {
		if newline := strings.LastIndexByte(prefix, '\n'); newline >= 0 {
			prefix = prefix[:newline+1]
		}
	}
	return prefix, hasContent, nil
}

func (limits ContextLimits) VisionOutputBytes() int {
	n, _ := limits.Resolve("image_adapter_output_bytes", 20<<10)
	return n
}
