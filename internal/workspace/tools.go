// Package workspace prepares tool calls against canonical filesystem targets.
package workspace

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

type toolSpec struct {
	name, description  string
	required, optional []string
}

var specs = []toolSpec{
	{"web_fetch", "Fetch a public http(s) URL the user named and return its text, which is untrusted. Not for local repository facts, or for GitHub metadata that gh can answer.", []string{"url"}, nil},
	{"glob_files", "Find files whose paths match a glob pattern. mode=count returns only the number of matches.", []string{"pattern"}, []string{"path", "mode"}},
	{"grep_files", "Search file contents for literal text.", []string{"pattern"}, []string{"path", "include", "mode"}},
	{"list_files", "List files recursively under path (default: workspace).", nil, []string{"path"}},
	{"search", "Search for literal text in files. Returns path, line number, and matching line.", []string{"query"}, []string{"path"}},
	{"install_skill", "Install skills from a Git repository or local directory into the user profile when requested. Optionally select one skill by its name or directory.", []string{"source"}, []string{"skill"}},
	{"read_file", "Read numbered lines from a UTF-8 text file or inspect a PNG, JPEG, GIF, or WebP image.", []string{"path"}, nil},
	{"edit_file", "Replace one exact, unique occurrence of old_string in a file.", []string{"path", "old_string", "new_string"}, nil},
	{"write_file", "Create or replace a UTF-8 text file with content.", []string{"path", "content"}, nil},
	{"shell", "Run a shell command in the workspace or the supplied cwd. Returns combined output and exit status.", []string{"command"}, []string{"cwd"}},
}

func Tools() []model.Tool { return tools(false) }

func tools(sandbox bool) []model.Tool {
	var result []model.Tool
	for _, s := range specs {
		props := map[string]any{}
		if s.name == "shell" {
			if sandbox {
				props["runner"] = map[string]any{"type": "string", "enum": []string{"local", "remote"}, "description": "For run: local (this machine, default) or remote (the user's sandbox)."}
			}
			props["action"] = map[string]any{"type": "string", "enum": []string{"run", "interact", "stop"}}
			if supportsShellProfiles {
				props["reload"] = map[string]string{"type": "boolean", "description": "Reload startup files before a captured shell run."}
				props["profile"] = map[string]any{"type": "string", "enum": []string{"clean", "user"}, "description": "Use the account shell with clean or user startup."}
				props["shell"] = map[string]any{
					"type": "object", "description": "For tty=true, choose a Bash or Zsh executable instead of profile.",
					"properties": map[string]any{
						"kind":        map[string]any{"type": "string", "enum": []string{"executable"}},
						"path":        map[string]string{"type": "string"},
						"clean_start": map[string]string{"type": "boolean"},
					},
					"required": []string{"kind", "path"}, "additionalProperties": false,
				}
			}
			if supportsShellTTY {
				props["tty"] = map[string]string{"type": "boolean", "description": "Run with a controlling terminal to support interactive programs."}
				props["chars"] = map[string]string{"type": "string", "description": "Text to send to a tty session with interact. Include a newline to submit a line."}
			}
			props["force"] = map[string]string{"type": "boolean", "description": "For stop, immediately terminate the process tree."}
			props["session_id"] = map[string]string{"type": "string"}
			props["yield_time_ms"] = map[string]any{"type": "integer", "minimum": 0, "description": "Return a session ID if still running after this wait. Use interact to collect output or stop to terminate."}
			props["timeout_ms"] = map[string]any{"type": "integer", "minimum": 1, "description": "Kill the command after this many milliseconds. Only set when a deadline is needed."}
		}
		for _, fields := range [][]string{s.required, s.optional} {
			for _, key := range fields {
				props[key] = map[string]any{"type": "string"}
			}
		}

		if s.name == "read_file" {
			props["start_line"] = map[string]any{"type": "integer", "minimum": 0, "description": "First line to return, starting at 1."}
			props["line_count"] = map[string]any{"type": "integer", "minimum": 0, "description": "Number of lines to return. Defaults to 400."}
		}
		if s.name == "glob_files" || s.name == "grep_files" {
			props["pattern"] = map[string]string{"type": "string", "description": "Such as **/*.py or docs/*.md."}
			props["path"] = map[string]string{"type": "string", "description": "Directory to search. Defaults to the workspace."}
			props["mode"] = map[string]any{"type": "string", "enum": []string{"matches", "count"}}
			if s.name == "grep_files" {
				props["pattern"] = map[string]string{"type": "string", "description": "Literal text to find."}
				props["path"] = map[string]string{"type": "string", "description": "File or directory to search. Defaults to the workspace."}
				props["include"] = map[string]string{"type": "string", "description": "Only search files matching this glob, such as *.py."}
				props["mode"] = map[string]any{"type": "string", "enum": []string{"matches", "files_with_matches", "count"}, "description": "matches lists lines (default), files_with_matches lists paths, count gives totals."}
				props["case_insensitive"] = map[string]string{"type": "boolean"}
				props["offset"] = map[string]any{"type": "integer", "minimum": 0, "description": "Results to skip, for paging."}
				props["context_lines"] = map[string]any{"type": "integer", "minimum": 0, "description": "Lines to show before and after each match."}
				props["head_limit"] = map[string]any{"type": "integer", "minimum": 1, "description": "Maximum results."}
			}
		}
		required := append([]string{}, s.required...)
		if s.name == "shell" {
			required = []string{}
		}
		result = append(result, model.Tool{Name: s.name, Description: s.description, Parameters: map[string]any{"type": "object", "properties": props, "required": required, "additionalProperties": false}})
	}
	props := map[string]any{}
	for _, k := range []string{"open", "resource", "search", "kind", "run", "server", "cursor"} {
		props[k] = map[string]string{"type": "string"}
	}
	props["arguments"] = map[string]string{"type": "object"}
	props["offset"] = map[string]any{"type": "integer", "minimum": 0}
	props["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 20}
	result = append(result, model.Tool{Name: "toolbox", Description: "Search available skills and built-ins. Open a skill by name or location, open a tool for its schema, or run a tool with arguments. Supply resource to read a supporting file and offset to continue a chunked read.", Parameters: map[string]any{"type": "object", "additionalProperties": false, "properties": props}})
	result = append(result, model.Tool{Name: "read_tool_result", Description: "Read a complete stored image by its image-result handle, read saved text by handle, or open a compacted turn (M1), tool call (T1), or earlier compaction (L1) in this conversation. Use search without a handle to find saved records by one to three phrases. Supply a 1-based start_byte and byte_count for a range, or query for lines containing literal text.", Parameters: map[string]any{
		"type": "object", "additionalProperties": false,
		"properties": map[string]any{"search": map[string]any{"anyOf": []any{map[string]string{"type": "string"}, map[string]any{"type": "array", "minItems": 1, "maxItems": 3, "items": map[string]string{"type": "string"}}}}, "handle": map[string]string{"type": "string"}, "start_byte": map[string]any{"type": "integer", "minimum": 1}, "byte_count": map[string]any{"type": "integer", "minimum": 1}, "query": map[string]string{"type": "string"}},
	}})
	option := map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"label"},
		"properties": map[string]any{
			"label":       map[string]string{"type": "string", "description": "1 to 5 words of plain text."},
			"description": map[string]string{"type": "string", "description": "Markdown, on one or more lines."},
		},
	}
	question := map[string]any{
		"type": "object", "additionalProperties": false, "required": []string{"question", "options"},
		"properties": map[string]any{
			"question": map[string]string{"type": "string", "description": "Markdown, on one or more lines."},
			"options":  map[string]any{"type": "array", "minItems": 2, "maxItems": 6, "items": option},
		},
	}
	result = append(result, model.Tool{
		Name:        "ask_user_question",
		Description: "Ask 1 to 20 multiple-choice questions when a user decision is needed. The user can also type an answer. Omit the Other option.",
		Parameters: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"questions"},
			"properties": map[string]any{"questions": map[string]any{"type": "array", "minItems": 1, "maxItems": 20, "items": question}},
		},
	})
	return result
}

func maxToolPathBytes() int {
	switch runtime.GOOS {
	case "windows":
		return 32767*3 + 1
	case "darwin", "ios", "freebsd", "openbsd", "netbsd", "dragonfly", "illumos", "solaris":
		return 1024
	default:
		return 4096
	}
}

func arguments(call model.Call) (map[string]string, error) {
	for _, s := range specs {
		if s.name != call.Name {
			continue
		}
		if s.name == "edit_file" || s.name == "write_file" {
			return mutationArguments(s, call.Arguments)
		}
		var raw map[string]*string
		if err := json.Unmarshal([]byte(call.Arguments), &raw); err != nil {
			return nil, err
		}
		if raw == nil {
			return nil, fmt.Errorf("expected an object for %s arguments", s.name)
		}
		args := map[string]string{}
		for _, fields := range [][]string{s.required, s.optional} {
			for _, key := range fields {
				v, ok := raw[key]
				if !ok {
					continue
				}
				if v == nil {
					return nil, fmt.Errorf("%s must be a string", key)
				}
				args[key] = *v
				delete(raw, key)
			}
		}
		for key := range raw {
			return nil, fmt.Errorf("unknown argument %q for %s", key, s.name)
		}
		for _, key := range s.required {
			v, ok := args[key]
			if !ok {
				return nil, fmt.Errorf("missing %s", key)
			}
			if (key == "path" || key == "query" || key == "command") && v == "" {
				return nil, fmt.Errorf("%s must have a value", key)
			}
		}

		return args, nil
	}
	return nil, fmt.Errorf("unknown tool %q", call.Name)
}

// File mutation decoders consume only their declared fields. Validate every
// required field before checking sizes, as the tool runtime does in fx.
func mutationArguments(spec toolSpec, raw string) (map[string]string, error) {
	data := []byte(raw)
	if !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(raw, 10000) {
		return nil, fmt.Errorf("%s arguments must be valid JSON", spec.name)
	}
	if bytes.TrimSpace(data)[0] != '{' {
		return nil, fmt.Errorf("%s arguments must be an object", spec.name)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return nil, err
	}
	args := make(map[string]string, len(spec.required))
	for _, key := range spec.required {
		value, ok := fields[key]
		if !ok {
			return nil, fmt.Errorf("%s requires string field %q", spec.name, key)
		}
		var text string
		if value[0] != '"' || json.Unmarshal(value, &text) != nil {
			return nil, fmt.Errorf("%s field %q must be a string", spec.name, key)
		}
		args[key] = text
	}
	if len(args["path"]) > maxToolPathBytes() {
		return nil, errors.New("file mutation preparation failed: path exceeds the preparation limit")
	}
	for _, key := range spec.required {
		if key != "path" && len(args[key]) > maxFileBytes {
			return nil, fmt.Errorf("%s failed: %s exceeds the 4 MiB preparation limit", spec.name, key)
		}
	}
	return args, nil
}
