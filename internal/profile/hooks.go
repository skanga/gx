package profile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

const HooksTrustFile = "hooks-trust.json"

type Hook struct {
	ID            string   `json:"id"`
	Event         string   `json:"event"`
	Matcher       *string  `json:"matcher"`
	Command       string   `json:"command"`
	Layer         string   `json:"layer"`
	File          string   `json:"file"`
	Status        string   `json:"status"`
	Argv          []string `json:"-"`
	TimeoutMS     int      `json:"-"`
	OnFailure     string   `json:"-"`
	NeedsApproval bool     `json:"-"`
	pattern       *regexp.Regexp
}
type HookApproval struct {
	Workspace string `json:"workspace,omitempty"`
	Path      string `json:"path"`
	Digest    string `json:"hooks_sha256"`
}
type disabledHook struct {
	Workspace string `json:"workspace"`
	ID        string `json:"id"`
}
type hookTrust struct {
	Trusted  []json.RawMessage `json:"trusted"`
	Disabled []disabledHook    `json:"disabled"`
	Version  int               `json:"version"`
	Folders  []string          `json:"folders"`
	Approved []HookApproval    `json:"approved"`
}
type HookInventory struct {
	Enabled        bool     `json:"enabled"`
	Workspace      string   `json:"workspace"`
	Refused        bool     `json:"trust_refused"`
	Hooks          []Hook   `json:"hooks"`
	Problems       []string `json:"problems"`
	claudeSettings bool
	folderRefused  bool
	TrustChanged   bool `json:"-"`
	FolderTrusted  bool `json:"-"`
	sourceHooks    []Hook
	files          []HookApproval
	trust          hookTrust
}

var hookID = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,128}$`)
var plainHookArg = regexp.MustCompile(`^[a-zA-Z0-9_./:=+@%-]+$`)

var hookNames = regexp.MustCompile(`^[A-Za-z0-9_|]+$`)
var hookEvents = strings.Fields("SessionStart SessionEnd UserPromptSubmit InstructionsLoaded PreModelRequest PostModelRequest PreToolUse PermissionRequest PermissionDenied PostToolUse PostToolUseFailure PostToolBatch Stop StopFailure Interrupt SubagentStart SubagentStop PreCompact PostCompact Notification ConfigChange PreModelSwitch PostModelSwitch")

func HookEvents() []string { return slices.Clone(hookEvents) }

func (h Hook) Matches(value string) bool {
	if h.Matcher == nil || *h.Matcher == "*" {
		return true
	}
	if h.pattern != nil {
		return h.pattern.MatchString(value)
	}
	return value != "" && slices.Contains(strings.Split(*h.Matcher, "|"), value)
}
func parseHook(event, matcher string, raw json.RawMessage) (Hook, [32]byte, error) {
	var v struct {
		ID           *string
		Type         string
		Command      json.RawMessage
		Args         []string
		Timeout      *float64
		OnFailure    string `json:"on_failure"`
		CamelFailure string `json:"onFailure"`
	}
	var h Hook
	var hash [32]byte
	if err := json.Unmarshal(raw, &v); err != nil {
		return h, hash, err
	}
	if v.Type != "command" {
		return h, hash, fmt.Errorf("type must be command")
	}
	h.Event = event
	if matcher != "" {
		h.Matcher = &matcher
		if len(matcher) > 1024 {
			return h, hash, errors.New("matcher is longer than 1024 bytes")
		}
		if matcher != "*" && !hookNames.MatchString(matcher) {
			pattern, err := regexp.Compile(matcher)
			if err != nil {
				return h, hash, err
			}
			h.pattern = pattern
		}
	}
	fields := []string{event, matcher}
	var shell string
	if err := json.Unmarshal(v.Command, &shell); err == nil && shell != "" {
		if v.Args == nil {
			h.Command = shell
			fields = append(fields, "shell", shell)
		} else {
			h.Argv = append([]string{shell}, v.Args...)
		}
	} else if v.Args != nil || json.Unmarshal(v.Command, &h.Argv) != nil || len(h.Argv) == 0 || h.Argv[0] == "" {
		return h, hash, errors.New("invalid hook command")
	}
	if h.Argv != nil {
		fields = append(fields, "argv")
		fields = append(fields, h.Argv...)
		quoted := slices.Clone(h.Argv)
		for i, arg := range quoted {
			if !plainHookArg.MatchString(arg) {
				quoted[i] = "'" + strings.ReplaceAll(arg, "'", "'\\''") + "'"
			}
		}
		h.Command = strings.Join(quoted, " ")
	}
	for _, f := range fields {
		if strings.ContainsRune(f, 0) {
			return h, hash, errors.New("NUL in hook definition")
		}
	}
	h.TimeoutMS = 60000
	if v.Timeout != nil {
		if *v.Timeout <= 0 {
			return h, hash, errors.New("timeout must be positive")
		}
		h.TimeoutMS = int(max(1, min(600000, math.Round(*v.Timeout*1000))))
	}
	h.OnFailure = "proceed"
	for _, f := range []string{v.OnFailure, v.CamelFailure} {
		switch f {
		case "", "continue", "proceed":
		case "block":
			h.OnFailure = "block"
		default:
			return h, hash, errors.New("invalid on_failure")
		}
	}
	if v.OnFailure != "" && v.CamelFailure != "" && (v.OnFailure == "block") != (v.CamelFailure == "block") {
		return h, hash, errors.New("conflicting on_failure settings")
	}
	fields = append(fields, strconv.Itoa(h.TimeoutMS), h.OnFailure)
	hash = sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	h.ID = hex.EncodeToString(hash[:6])
	if v.ID != nil {
		if !hookID.MatchString(*v.ID) {
			return h, hash, errors.New("invalid hook id")
		}
		h.ID = *v.ID
	}
	return h, hash, nil
}

func readHookFile(path string, private bool) ([]byte, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	real, err = filepath.Abs(real)
	if err != nil {
		return nil, err
	}
	f, err := safepath.Open(real, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() || private && runtime.GOOS != "windows" && st.Mode().Perm()&0022 != 0 {
		return nil, fmt.Errorf("unsafe hook file %s", path)
	}
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if len(data) > 1<<20 {
		return nil, errors.New("hook file exceeds 1 MiB")
	}
	return data, err
}

// HookActivation supplies a one-run preference while preserving live profile
// reads when the caller has no override.
type HookActivation struct{ Override *bool }

func HooksEnabled(root string) (bool, error) {
	return (HookActivation{}).Enabled(root)
}

func (h HookActivation) Enabled(root string) (bool, error) {
	if h.Override != nil {
		return *h.Override, nil
	}
	var settings struct{ Experimental struct{ Hooks bool } }
	data, err := readHookFile(filepath.Join(root, SettingsFile), false)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	err = json.Unmarshal(data, &settings)
	return settings.Experimental.Hooks, err
}

func (list *HookInventory) readFile(path, layer string) error {
	var doc struct {
		Workspaces     json.RawMessage
		Hooks          json.RawMessage
		ClaudeSettings json.RawMessage `json:"claude_settings"`
	}
	data, err := readHookFile(path, layer == "profile")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if err = json.Unmarshal(data, &doc); err != nil {
		return err
	}
	if len(doc.ClaudeSettings) != 0 {
		switch layer {
		case "profile":
			switch string(doc.ClaudeSettings) {
			case "true":
				list.claudeSettings = true
			case "false":
			default:
				list.Problems = append(list.Problems, path+": claude_settings must be true or false")
			}
		case "project":
			list.Problems = append(list.Problems, path+": claude_settings is read only from the profile hook file")
		}
	}
	seen := map[string]bool{}
	list.readEvents(path, layer, "hooks", doc.Hooks, seen)
	if doc.Workspaces == nil {
		return nil
	}
	if layer != "profile" {
		if layer == "project" {
			list.Problems = append(list.Problems, path+": workspaces is read only from the profile hook file")
		}
		return nil
	}
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(doc.Workspaces, &entries); err != nil || entries == nil {
		return errors.New("workspaces must be an object")
	}
	raw, ok := entries[list.Workspace]
	if !ok {
		return nil
	}
	var entry map[string]json.RawMessage
	if err := json.Unmarshal(raw, &entry); err != nil || entry == nil {
		return errors.New("a workspace must be an object")
	}
	list.readEvents(path, "workspace", fmt.Sprintf("workspaces[%q].hooks", list.Workspace), entry["hooks"], seen)
	return nil
}

func (list *HookInventory) readEvents(path, layer, prefix string, events json.RawMessage, seen map[string]bool) {
	if len(events) == 0 {
		return
	}
	start := len(list.Hooks)
	dec := json.NewDecoder(bytes.NewReader(events))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		list.Problems = append(list.Problems, path+": "+prefix+" must be an object")
		return
	}
	digest := sha256.New()
	for dec.More() {
		token, err := dec.Token()
		if err != nil {
			list.Problems = append(list.Problems, path+": "+err.Error())
			return
		}
		event := token.(string)
		var groups []struct {
			Matcher string
			Hooks   []json.RawMessage
		}
		var eventData json.RawMessage
		if err := dec.Decode(&eventData); err != nil {
			list.Problems = append(list.Problems, path+": "+err.Error())
			return
		}
		if !slices.Contains(hookEvents, event) {
			list.Problems = append(list.Problems, path+": unknown event "+event)
			continue
		}
		if err := json.Unmarshal(eventData, &groups); err != nil {
			list.Problems = append(list.Problems, path+": "+event+" must be a list of hook groups")
			continue
		}
		for gi, group := range groups {
			switch event {
			case "UserPromptSubmit", "PreModelRequest", "PostModelRequest", "PostToolBatch", "Stop", "StopFailure", "Interrupt", "SubagentStart", "SubagentStop", "PreModelSwitch", "PostModelSwitch":
				if group.Matcher != "" && group.Matcher != "*" {
					list.Problems = append(list.Problems, path+": "+event+" has no matcher")
					group.Matcher = ""
				}
			}
			for hi, raw := range group.Hooks {
				where := fmt.Sprintf("%s %s.%s[%d].hooks[%d]", path, prefix, event, gi, hi)
				if len(seen) >= 256 {
					list.Problems = append(list.Problems, "more than 256 hooks in "+path)
					break
				}
				h, hash, err := parseHook(event, group.Matcher, raw)
				if err != nil {
					list.Problems = append(list.Problems, where+": "+err.Error())
					continue
				}
				if seen[h.ID] {
					list.Problems = append(list.Problems, where+": duplicate hook id "+h.ID)
					continue
				}
				seen[h.ID] = true
				h.File, h.Layer = path, layer
				list.Hooks = append(list.Hooks, h)
				digest.Write(binary.LittleEndian.AppendUint64(nil, uint64(len(h.ID))))
				digest.Write([]byte(h.ID))
				digest.Write(hash[:])
			}
		}
	}
	if len(list.Hooks) == start {
		return
	}
	file := HookApproval{Path: path, Digest: hex.EncodeToString(digest.Sum(nil))}
	if layer == "workspace" {
		file.Workspace = list.Workspace
	}
	list.files = append(list.files, file)
	state := "waiting"
	if !projectHookLayer(layer) || !list.folderRefused && list.FolderTrusted {
		for _, a := range list.trust.Approved {
			if file.sameSource(a) {
				state = "changed"
				if file == a {
					state = "trusted"
				}
				break
			}
		}
	}
	for i := start; i < len(list.Hooks); i++ {
		h := &list.Hooks[i]
		h.NeedsApproval = state != "trusted"
		h.Status = state
		if slices.Contains(list.trust.Disabled, disabledHook{list.Workspace, h.ID}) {
			h.Status = "disabled"
		}
	}
}

func (a HookApproval) sameSource(b HookApproval) bool {
	return a.Path == b.Path && a.Workspace == b.Workspace
}

// FolderTrustRefused checks a resolved workspace before granting whole-folder trust.
func FolderTrustRefused(root, workspace string) bool {
	home, _ := os.UserHomeDir()
	if real, e := filepath.EvalSymlinks(home); e == nil {
		home = real
	}
	realRoot, e := filepath.EvalSymlinks(root)
	if e != nil {
		realRoot = root
	}
	inside := func(parent, child string) bool {
		rel, e := filepath.Rel(parent, child)
		return e == nil && filepath.IsLocal(rel)
	}
	return filepath.Dir(workspace) == workspace || inside(realRoot, workspace) || home != "" && home != workspace && inside(workspace, home)
}

func sameHookPath(a, b string) bool {
	if a == b {
		return true
	}
	realA, err := filepath.EvalSymlinks(a)
	if err != nil {
		return false
	}
	realB, err := filepath.EvalSymlinks(b)
	return err == nil && realA == realB
}

func projectHookLayer(layer string) bool { return layer == "project" || layer == "claude_project" }

func LoadHooks(root, workspace string) (HookInventory, error) {
	return (HookActivation{}).Load(root, workspace)
}

func (h HookActivation) Load(root, workspace string) (HookInventory, error) {
	result := HookInventory{Hooks: []Hook{}, Problems: []string{}, trust: hookTrust{Version: 1, Trusted: []json.RawMessage{}, Disabled: []disabledHook{}, Folders: []string{}, Approved: []HookApproval{}}}
	var err error
	workspace, err = filepath.EvalSymlinks(workspace)
	if err != nil {
		return result, err
	}
	result.Workspace = workspace
	if root == "" {
		return result, errors.New("missing profile root")
	}
	result.folderRefused = FolderTrustRefused(root, workspace)
	result.Enabled, err = h.Enabled(root)
	if err != nil {
		return result, err
	}
	if data, e := readHookFile(filepath.Join(root, HooksTrustFile), true); e == nil {
		result.trust.Version = 0
		if err := json.Unmarshal(data, &result.trust); err != nil || result.trust.Version != 1 {
			result.Refused = true
		}
	} else if !errors.Is(e, os.ErrNotExist) {
		result.Refused = true
	}
	if result.Refused {
		result.Problems = append(result.Problems, filepath.Join(root, HooksTrustFile)+": the trust file was refused")
		result.trust = hookTrust{}
	}
	result.FolderTrusted = slices.Contains(result.trust.Folders, workspace)
	loadSource := func(path, layer string) {
		if err := result.readFile(path, layer); err != nil {
			result.Problems = append(result.Problems, path+": "+err.Error())
		}
	}
	profilePath := filepath.Join(root, "hooks.json")
	projectPath := filepath.Join(workspace, ".gx", "hooks.json")
	loadSource(profilePath, "profile")
	if !sameHookPath(profilePath, projectPath) {
		loadSource(projectPath, "project")
	}
	if result.claudeSettings {
		if home, err := os.UserHomeDir(); err == nil {
			userPath := filepath.Join(home, ".claude", "settings.json")
			loadSource(userPath, "claude_user")
			for _, name := range []string{"settings.json", "settings.local.json"} {
				path := filepath.Join(workspace, ".claude", name)
				if !sameHookPath(path, userPath) {
					loadSource(path, "claude_project")
				}
			}
		}
	}

	// Trust reviews cover every command in each source. Execution and lookup use
	// the first definition of each ID in source order.
	result.sourceHooks = result.Hooks
	result.Hooks = make([]Hook, 0, len(result.sourceHooks))
	owners := make(map[string]string, len(result.sourceHooks))
	for _, hook := range result.sourceHooks {
		if first, ok := owners[hook.ID]; ok {
			result.Problems = append(result.Problems, fmt.Sprintf("%s: id %q is also used in %s; this hook is skipped", hook.File, hook.ID, first))
			continue
		}
		owners[hook.ID] = hook.File
		result.Hooks = append(result.Hooks, hook)
	}

	return result, nil
}

// DecisionDigest changes when a hook file, trust decision, or enabled handler changes.
func (list *HookInventory) DecisionDigest(event string) [32]byte {
	h := sha256.New()
	for _, file := range list.files {
		fmt.Fprintf(h, "%s\x00%s\x00", file.Path, file.Digest)
	}
	for _, hook := range list.Hooks {
		if hook.Event == event {
			fmt.Fprintf(h, "%s\x00%s\x00", hook.ID, hook.Status)
		}
	}
	var digest [32]byte
	h.Sum(digest[:0])
	return digest
}

type HookCommandError struct{ Code, Message string }

func (e *HookCommandError) Error() string { return e.Message }

func requireHookPerson(verb string) error {
	if os.Getenv("AI_AGENT") == "gx" {
		return &HookCommandError{"TrustNeedsPerson", fmt.Sprintf("gx hook %s needs a person, so it does not run inside gx's own agent.", verb)}
	}
	return nil
}

func editHookTrust(ctx context.Context, root, workspace string, edit func(*HookInventory) (bool, error)) (HookInventory, error) {
	var empty HookInventory
	if err := os.MkdirAll(root, 0700); err != nil {
		return empty, err
	}
	path := filepath.Join(root, HooksTrustFile)
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return empty, err
	}
	defer lock.Close()
	list, err := LoadHooks(root, workspace)
	if err != nil {
		return list, err
	}
	if list.Refused {
		return list, &HookCommandError{"TrustFileRefused", "The trust file was refused: gx could not read it"}
	}
	changed, err := edit(&list)
	if err != nil || !changed {
		return list, err
	}
	data, err := json.Marshal(list.trust)
	if err != nil {
		return list, err
	}
	return list, replaceFile(path, data)
}

func SetHookDisabled(ctx context.Context, root, workspace, id string, disabled bool) error {
	if disabled {
		if err := requireHookPerson("disable"); err != nil {
			return err
		}
	}
	_, err := editHookTrust(ctx, root, workspace, func(list *HookInventory) (bool, error) {
		key := disabledHook{list.Workspace, id}
		exists := slices.Contains(list.trust.Disabled, key)
		if !slices.ContainsFunc(list.Hooks, func(h Hook) bool { return h.ID == id }) && (disabled || !exists) {
			return false, &HookCommandError{"UnknownHook", fmt.Sprintf("No hook with id %q for this workspace.", id)}
		}
		if exists == disabled {
			return false, nil
		}
		if disabled {
			list.trust.Disabled = append(list.trust.Disabled, key)
		} else {
			list.trust.Disabled = slices.DeleteFunc(list.trust.Disabled, func(d disabledHook) bool { return d == key })
		}
		return true, nil
	})
	return err
}

// ChangeHookTrust serializes updates from separate gx processes and approves exactly the parsed file contents.
func ChangeHookTrust(ctx context.Context, root, workspace string, approve bool) (HookInventory, error) {
	verb := "trust"
	if !approve {
		verb = "untrust"
	}
	if err := requireHookPerson(verb); err != nil {
		return HookInventory{}, err
	}
	return editHookTrust(ctx, root, workspace, func(list *HookInventory) (bool, error) {
		if approve && list.folderRefused {
			return false, &HookCommandError{"FolderRefused", fmt.Sprintf("cannot trust %s as a workspace folder", workspace)}
		}
		store := &list.trust
		if approve {
			if slices.ContainsFunc(list.sourceHooks, func(h Hook) bool { return projectHookLayer(h.Layer) }) && !list.FolderTrusted {
				list.TrustChanged = true
				store.Folders = append(store.Folders, list.Workspace)
			}
			for _, a := range list.files {
				if slices.Contains(store.Approved, a) {
					continue
				}
				list.TrustChanged = true
				store.Approved = slices.DeleteFunc(store.Approved, func(old HookApproval) bool { return old.sameSource(a) })
				store.Approved = append(store.Approved, a)
			}
		} else {
			before := len(store.Folders) + len(store.Approved)
			store.Folders = slices.DeleteFunc(store.Folders, func(p string) bool { return p == list.Workspace })
			store.Approved = slices.DeleteFunc(store.Approved, func(a HookApproval) bool {
				return a.Path == filepath.Join(list.Workspace, ".gx", "hooks.json") ||
					a.Path == filepath.Join(list.Workspace, ".claude", "settings.json") ||
					a.Path == filepath.Join(list.Workspace, ".claude", "settings.local.json")
			})
			list.TrustChanged = len(store.Folders)+len(store.Approved) != before
		}
		return list.TrustChanged, nil
	})
}

// FolderHookReview holds the file digests and commands shown by /trust.
type FolderHookReview struct {
	Workspace   string
	Hooks       []Hook
	files       []HookApproval
	trustFolder bool
}

func (list HookInventory) FolderReview() FolderHookReview {
	review := FolderHookReview{Workspace: list.Workspace}
	for _, hook := range list.sourceHooks {
		if !hook.NeedsApproval {
			continue
		}
		review.Hooks = append(review.Hooks, hook)
		if projectHookLayer(hook.Layer) && !list.FolderTrusted {
			review.trustFolder = true
		}
	}
	for _, file := range list.files {
		if slices.ContainsFunc(review.Hooks, func(h Hook) bool { return h.File == file.Path && (h.Layer == "workspace") == (file.Workspace != "") }) {
			review.files = append(review.files, file)
		}
	}
	return review
}

func (review FolderHookReview) Confirm(ctx context.Context, root string) error {
	if err := requireHookPerson("trust"); err != nil {
		return err
	}
	_, err := editHookTrust(ctx, root, review.Workspace, func(list *HookInventory) (bool, error) {
		if list.folderRefused || list.Workspace != review.Workspace {
			return false, errors.New("cannot trust this folder")
		}
		for _, file := range review.files {
			if !slices.Contains(list.files, file) {
				return false, errors.New("The hooks changed since /trust listed them. Run /trust to review them again.")
			}
		}
		changed := false
		if review.trustFolder && !list.FolderTrusted {
			list.trust.Folders = append(list.trust.Folders, list.Workspace)
			changed = true
		}
		for _, file := range review.files {
			if slices.Contains(list.trust.Approved, file) {
				continue
			}
			list.trust.Approved = slices.DeleteFunc(list.trust.Approved, func(old HookApproval) bool { return old.sameSource(file) })
			list.trust.Approved = append(list.trust.Approved, file)
			changed = true
		}
		return changed, nil
	})
	return err
}
