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
