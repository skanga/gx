package profile

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"gx/internal/jsonwire"
)

// Preserve key order for event dispatch, source digests, and diagnostics.
type hookObject struct {
	keys   []string
	fields map[string]any
}

func readHookValue(dec *json.Decoder) (any, error) {
	token, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch token {
	case json.Delim('{'):
		obj := hookObject{fields: map[string]any{}}
		for dec.More() {
			token, err := dec.Token()
			if err != nil {
				return nil, err
			}
			key := token.(string)
			if _, exists := obj.fields[key]; exists {
				return nil, errors.New("not valid JSON: DuplicateField")
			}
			value, err := readHookValue(dec)
			if err != nil {
				return nil, err
			}
			obj.keys = append(obj.keys, key)
			obj.fields[key] = value
		}
		_, err = dec.Token()
		return obj, err
	case json.Delim('['):
		var items []any
		for dec.More() {
			item, err := readHookValue(dec)
			if err != nil {
				return nil, err
			}
			items = append(items, item)
		}
		_, err = dec.Token()
		return items, err
	default:
		return token, nil
	}
}

type hookFileParser struct {
	list   *HookInventory
	path   string
	native bool
	seen   map[string]bool
	capped bool
}

func (p *hookFileParser) problem(where, message string) { p.list.problem(p.path, where, message) }

func (p *hookFileParser) unknown(obj hookObject, prefix string, known ...string) {
	if !p.native {
		return
	}
	for _, key := range obj.keys {
		if !slices.Contains(known, key) {
			p.problem(prefix+key, fmt.Sprintf("unknown key %q", key))
		}
	}
}

func (list *HookInventory) readFile(path, layer string) error {
	data, err := readHookFile(path, layer == "profile")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !jsonwire.Valid(data) {
		var raw json.RawMessage
		if err := json.Unmarshal(data, &raw); err != nil && err.Error() == "unexpected end of JSON input" {
			return errors.New("not valid JSON: UnexpectedEndOfInput")
		}
		return errors.New("not valid JSON: SyntaxError")
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	value, err := readHookValue(dec)
	if err != nil {
		return err
	}
	doc, ok := value.(hookObject)
	if !ok {
		return errors.New("the file must hold a JSON object")
	}
	p := hookFileParser{list: list, path: path, native: layer == "profile" || layer == "project", seen: map[string]bool{}}
	if events, ok := doc.fields["hooks"]; ok {
		p.events(events, layer, "hooks")
	}
	if workspaces, ok := doc.fields["workspaces"]; ok {
		p.workspace(workspaces, layer)
	}
	if value, ok := doc.fields["claude_settings"]; ok {
		switch layer {
		case "profile":
			enabled, ok := value.(bool)
			if !ok {
				p.problem("claude_settings", "claude_settings must be true or false")
			} else {
				list.claudeSettings = enabled
			}
		case "project":
			p.problem("claude_settings", "claude_settings is read only from the profile hook file")
		}
	}
	p.unknown(doc, "", "hooks", "workspaces", "claude_settings", "$schema")
	return nil
}

func (p *hookFileParser) workspace(value any, layer string) {
	if layer != "profile" {
		if p.native {
			p.problem("workspaces", "workspaces is read only from the profile hook file")
		}
		return
	}
	entries, ok := value.(hookObject)
	if !ok {
		p.problem("workspaces", "workspaces must be an object")
		return
	}
	raw, ok := entries.fields[p.list.Workspace]
	if !ok {
		return
	}
	entry, ok := raw.(hookObject)
	if !ok {
		p.problem("workspaces", "a workspace must be an object")
		return
	}
	prefix := fmt.Sprintf("workspaces[%q].", p.list.Workspace)
	if events, ok := entry.fields["hooks"]; ok {
		p.events(events, "workspace", prefix+"hooks")
	}
	p.unknown(entry, prefix, "hooks")
}

func (p *hookFileParser) events(value any, layer, prefix string) {
	events, ok := value.(hookObject)
	if !ok {
		p.problem(prefix, "hooks must be an object")
		return
	}
	start := len(p.list.Hooks)
	digest := sha256.New()
	for _, event := range events.keys {
		where := prefix + "." + event
		if !slices.Contains(hookEvents, event) {
			p.problem(where, fmt.Sprintf("unknown event %q", event))
			continue
		}
		groups, ok := events.fields[event].([]any)
		if !ok {
			p.problem(where, event+" must be a list")
			continue
		}
		for gi, value := range groups {
			groupPath := fmt.Sprintf("%s[%d]", where, gi)
			template, handlers := p.group(value, event, layer, groupPath)
			for hi, raw := range handlers {
				template.where = fmt.Sprintf("%s.hooks[%d]", groupPath, hi)
				if len(p.seen) >= 256 {
					if !p.capped {
						p.problem(template.where, "this file has more than 256 hooks; gx reads the first 256")
						p.capped = true
					}
					break
				}
				h, hash, err := p.handler(raw, template)
				if err != nil {
					p.problem(template.where, err.Error())
					continue
				}
				if p.seen[h.ID] {
					p.problem(h.where, fmt.Sprintf("id %q is used twice; this hook is skipped", h.ID))
					continue
				}
				p.seen[h.ID] = true
				p.list.Hooks = append(p.list.Hooks, h)
				digest.Write(binary.LittleEndian.AppendUint64(nil, uint64(len(h.ID))))
				digest.Write([]byte(h.ID))
				digest.Write(hash[:])
			}
		}
	}
	p.list.applyHookSource(p.path, layer, hex.EncodeToString(digest.Sum(nil)), start)
}

func (p *hookFileParser) group(value any, event, layer, where string) (Hook, []any) {
	h := Hook{Event: event, Layer: layer, File: p.path}
	obj, ok := value.(hookObject)
	if !ok {
		p.problem(where, "a hook group must be an object")
		return h, nil
	}
	if raw, ok := obj.fields["matcher"]; ok {
		matcher, ok := raw.(string)
		if !ok {
			p.problem(where, "matcher must be a string")
			return h, nil
		}
		switch event {
		case "UserPromptSubmit", "PreModelRequest", "PostModelRequest", "PostToolBatch", "Stop", "StopFailure", "Interrupt", "SubagentStart", "SubagentStop", "PreModelSwitch", "PostModelSwitch":
			if matcher != "" && matcher != "*" {
				p.problem(where, event+" has no matcher; this matcher is ignored")
				matcher = ""
			}
		}
		if len(matcher) > 1024 {
			p.problem(where, "matcher is longer than 1024 bytes")
			return h, nil
		}
		if matcher != "" {
			h.Matcher = &matcher
			if matcher != "*" && !hookNames.MatchString(matcher) {
				pattern, err := regexp.Compile(matcher)
				if err != nil {
					p.problem(where, fmt.Sprintf("matcher %q is not valid", matcher))
					return h, nil
				}
				h.pattern = pattern
			} else if strings.Trim(matcher, "|") == "" {
				p.problem(where, fmt.Sprintf("matcher %q is not valid", matcher))
				return h, nil
			}
		}
	}
	handlers, ok := obj.fields["hooks"].([]any)
	if !ok {
		p.problem(where, `a hook group needs a "hooks" list`)
		return h, nil
	}
	p.unknown(obj, where+".", "matcher", "hooks")
	return h, handlers
}

func hookStrings(value any, emptyOK bool) ([]string, bool) {
	list, ok := value.([]any)
	if !ok {
		return nil, false
	}
	result := make([]string, len(list))
	for i, item := range list {
		s, ok := item.(string)
		if !ok || s == "" && !emptyOK {
			return nil, false
		}
		result[i] = s
	}
	return result, true
}

func (p *hookFileParser) handler(raw any, h Hook) (Hook, [32]byte, error) {
	var hash [32]byte
	obj, ok := raw.(hookObject)
	if !ok {
		return h, hash, errors.New("a hook must be an object")
	}
	v := obj.fields
	kind, _ := v["type"].(string)
	switch kind {
	case "command":
	case "http", "prompt", "agent", "mcp_tool":
		return h, hash, fmt.Errorf("type %q is not supported yet", kind)
	default:
		return h, hash, errors.New(`type must be "command"`)
	}
	shell, isShell := v["command"].(string)
	if isShell && shell != "" {
		h.Command = shell
	} else {
		argv, ok := hookStrings(v["command"], false)
		if !ok || len(argv) == 0 {
			return h, hash, errors.New("command must be a non-empty string or a list of strings")
		}
		h.Argv = argv
	}
	if value, exists := v["args"]; exists {
		args, ok := hookStrings(value, true)
		if !ok {
			return h, hash, errors.New("args must be a list of strings")
		}
		if !isShell {
			return h, hash, errors.New("args needs a command string")
		}
		h.Argv = append([]string{shell}, args...)
	}
	matcher := ""
	if h.Matcher != nil {
		matcher = *h.Matcher
	}
	fields := []string{h.Event, matcher}
	if h.Argv == nil {
		fields = append(fields, "shell", shell)
	} else {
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
	for _, field := range fields {
		if strings.ContainsRune(field, 0) {
			return h, hash, errors.New("NUL in hook definition")
		}
	}
	h.TimeoutMS = 60000
	if value, exists := v["timeout"]; exists {
		n, ok := value.(json.Number)
		seconds, err := n.Float64()
		if !ok || err != nil || seconds <= 0 {
			return h, hash, errors.New("timeout must be a number of seconds above 0")
		}
		ms := math.Round(seconds * 1000)
		if ms > 600000 {
			p.problem(h.where, "timeout is above 600 seconds; gx uses 600")
		}
		h.TimeoutMS = int(max(1, min(600000, ms)))
	}
	for _, key := range []string{"on_failure", "onFailure"} {
		raw, ok := v[key]
		if !ok {
			continue
		}
		decision, _ := raw.(string)
		switch decision {
		case "continue", "proceed":
			decision = "proceed"
		case "block":
		default:
			return h, hash, errors.New(`on_failure must be "block" or "continue"`)
		}
		if h.OnFailure != "" && h.OnFailure != decision {
			return h, hash, errors.New("on_failure and onFailure disagree")
		}
		h.OnFailure = decision
	}
	if h.OnFailure == "" {
		h.OnFailure = "proceed"
	}
	if v["async"] == true {
		p.problem(h.where, "async hooks are not supported yet; this hook runs and gx waits for it")
	}
	fields = append(fields, strconv.Itoa(h.TimeoutMS), h.OnFailure)
	hash = sha256.Sum256([]byte(strings.Join(fields, "\x00")))
	h.ID = hex.EncodeToString(hash[:6])
	if raw, exists := v["id"]; exists {
		id, ok := raw.(string)
		if !ok || !hookID.MatchString(id) {
			return h, hash, errors.New("id must be 1 to 128 letters, digits, dots, dashes, or underscores")
		}
		h.ID = id
	}
	p.unknown(obj, h.where+".", "type", "command", "args", "timeout", "on_failure", "onFailure", "async", "id", "asyncRewake", "statusMessage", "shell", "if", "once", "allowedEnvVars", "headers", "url", "model", "prompt", "continueOnBlock", "server", "tool", "input")
	return h, hash, nil
}
