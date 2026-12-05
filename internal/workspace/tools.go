// Package workspace prepares tool calls against canonical filesystem targets.
package workspace

import (
	"encoding/json"
	"fmt"
	"strings"

	"gx/internal/model"
)

type toolSpec struct {
	name, description  string
	required, optional []string
}

var specs = []toolSpec{
	{"list_files", "List files recursively under path (default: workspace).", nil, []string{"path"}},
	{"search", "Search for literal text in files. Returns path, line number, and matching line.", []string{"query"}, []string{"path"}},
	{"read_file", "Read a UTF-8 text file.", []string{"path"}, nil},
	{"edit_file", "Replace one exact, unique occurrence of old_string in a file.", []string{"path", "old_string", "new_string"}, nil},
	{"write_file", "Create or replace a UTF-8 text file with content.", []string{"path", "content"}, nil},
	{"shell", "Run a shell command in the workspace or the supplied cwd. Returns combined output and exit status.", []string{"command"}, []string{"cwd"}},
}

func Tools() []model.Tool {
	var result []model.Tool
	for _, s := range specs {
		props := map[string]any{}
		for _, fields := range [][]string{s.required, s.optional} {
			for _, key := range fields {
				props[key] = map[string]any{"type": "string"}
			}
		}
		result = append(result, model.Tool{Name: s.name, Description: s.description, Parameters: map[string]any{"type": "object", "properties": props, "required": append([]string{}, s.required...), "additionalProperties": false}})
	}
	return result
}

func arguments(call model.Call) (map[string]string, error) {
	for _, s := range specs {
		if s.name != call.Name {
			continue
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
			if (key == "path" || key == "query" || key == "command" || key == "old_string") && v == "" {
				return nil, fmt.Errorf("%s must have a value", key)
			}
		}
		if call.Name == "shell" && strings.TrimSpace(args["command"]) == "" {
			return nil, fmt.Errorf("empty command")
		}
		return args, nil
	}
	return nil, fmt.Errorf("unknown tool %q", call.Name)
}
