package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"

	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

// SettingsReadError identifies a settings load failure in config command output.
type SettingsReadError struct {
	Code   string
	Reason string
}

func (e *SettingsReadError) Error() string { return e.Reason }

func readSettingsDocument(path string) (json.RawMessage, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	var f *os.File
	if err == nil {
		path = filepath.Join(parent, filepath.Base(path))
		f, err = safepath.OpenSessionFile(path)
		if errors.Is(err, os.ErrInvalid) {
			f, err = safepath.Open(path, false)
		}
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil, nil
	case errors.Is(err, os.ErrPermission):
		return nil, &SettingsReadError{"AccessDenied", "can't be read: permission denied"}
	case errors.Is(err, syscall.ENOTDIR):
		return nil, &SettingsReadError{"NotDir", "can't be read: a folder in its path is a file"}
	case err != nil:
		return nil, &SettingsReadError{"DurablePathUnsafe", "can't be read: gx keeps settings only in a regular file in a folder it owns, not through a symlink or a hard link"}
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxSettingsBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) > maxSettingsBytes {
		return nil, &SettingsReadError{"StreamTooLong", "is larger than 64 KiB"}
	}
	if !jsonwire.Valid(data) {
		code := "SyntaxError"
		var raw json.RawMessage
		if err := json.NewDecoder(bytes.NewReader(data)).Decode(&raw); errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			code = "UnexpectedEndOfInput"
		}
		return nil, &SettingsReadError{code, "isn't valid JSON"}
	}
	if !jsonwire.ValidWithinDepth(string(data), len(data)) {
		return nil, &SettingsReadError{"DuplicateField", "can't be read"}
	}
	return data, nil
}

// settingsObject projects a parsed document onto the settings keys it contains.
func settingsObject(data json.RawMessage) json.RawMessage {
	if len(data) != 0 && bytes.TrimSpace(data)[0] != '{' {
		return json.RawMessage("{}")
	}
	return data
}

// InspectSettings loads the selected documents in profile-first order. Plain
// effective gets also report which documents had a non-object root.
func InspectSettings(storage, dir string, includeProject bool) (malformed []string, failedProject string, err error) {
	data, err := readSettingsDocument(filepath.Join(storage, SettingsFile))
	if err != nil {
		return nil, "", err
	}
	if len(data) != 0 && bytes.TrimSpace(data)[0] != '{' {
		malformed = append(malformed, "user")
	}
	if includeProject {
		data, name, err := projectSettingsDocument(dir)
		if err != nil {
			return nil, name, err
		}
		if len(data) != 0 && bytes.TrimSpace(data)[0] != '{' {
			malformed = append(malformed, "project")
		}
	}
	return malformed, "", nil
}

const RetiredSkillMatch = "skill_match_fuzzy"
const RetiredSkillDiagnostic = "retired_skill_match_fuzzy; remove skill_match_fuzzy; skills now load only through explicit invocation or toolbox open"

func mayContainRetiredSkill(raw json.RawMessage) bool {
	return bytes.Contains(raw, []byte(RetiredSkillMatch)) || bytes.Contains(raw, []byte(`\u`))
}

// HasRetiredSkillMatch checks the keys of a single settings layer.
func HasRetiredSkillMatch(raw json.RawMessage) bool {
	if !mayContainRetiredSkill(raw) {
		return false
	}
	var fields map[string]json.RawMessage
	return json.Unmarshal(raw, &fields) == nil && fields[RetiredSkillMatch] != nil
}

// Each workspace override is parsed separately from the profile's own settings.
func effectiveSettingsDocument(raw json.RawMessage) json.RawMessage {
	if !mayContainRetiredSkill(raw) {
		return raw
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return raw
	}
	changed := false
	if fields[RetiredSkillMatch] != nil {
		workspaces := fields["workspaces"]
		fields = map[string]json.RawMessage{}
		if workspaces != nil {
			fields["workspaces"] = workspaces
		}
		changed = true
	}
	var workspaces map[string]json.RawMessage
	if json.Unmarshal(fields["workspaces"], &workspaces) == nil {
		pruned := false
		for path, layer := range workspaces {
			if HasRetiredSkillMatch(layer) {
				delete(workspaces, path)
				pruned = true
			}
		}
		if pruned {
			fields["workspaces"], _ = json.Marshal(workspaces)
			changed = true
		}
	}
	if !changed {
		return raw
	}
	filtered, _ := json.Marshal(fields)
	return filtered
}

func RetiredSkillSettingActive(storage, cwd string) bool {
	raw, _ := StoredSettingsJSON(storage)
	if !mayContainRetiredSkill(raw) {
		return false
	}
	if HasRetiredSkillMatch(raw) {
		return true
	}
	path, err := filepath.Abs(cwd)
	if err != nil {
		return false
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	var settings struct{ Workspaces map[string]json.RawMessage }
	return json.Unmarshal(raw, &settings) == nil && HasRetiredSkillMatch(settings.Workspaces[WorkspaceKey(settings.Workspaces, path)])
}

// The settings writer preserves legacy boolean values so another preference
// can still be edited while the owner removes the retired setting.
func validStoredSkillMatch(doc map[string]any) bool {
	value, present := doc[RetiredSkillMatch]
	_, boolean := value.(bool)
	return !present || boolean
}

// SettingsStatus describes a settings file found during diagnosis.
type SettingsStatus struct {
	File string
	Err  error
}

// DiagnoseSettings checks each layer even when the other cannot be parsed.
func DiagnoseSettings(storage, dir string) []SettingsStatus {
	var result []SettingsStatus
	check := func(raw json.RawMessage, name string, err error) {
		if raw == nil && err == nil {
			return
		}
		var readErr *SettingsReadError
		malformed := err == nil && !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{"))
		if errors.As(err, &readErr) {
			switch readErr.Code {
			case "SyntaxError", "UnexpectedEndOfInput", "DuplicateField":
				malformed = true
			}
		}
		if malformed {
			err = errors.New("malformed_settings")
		}
		result = append(result, SettingsStatus{name, err})
	}
	user, err := readSettingsDocument(filepath.Join(storage, SettingsFile))
	check(user, SettingsFile, err)
	check(projectSettingsDocument(dir))
	return result
}
