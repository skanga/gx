package permissions

import (
	"encoding/binary"
	"runtime"

	"gx/internal/workspace"
)

// ExactKey identifies the prepared action using fx's saved-rule wire format.
type ExactKey struct {
	Kind, Canonical string
}

func encodeKey(kind string, fields ...string) ExactKey {
	size := len(fields) * 8
	for _, field := range fields {
		if len(field) > 4096-size {
			return ExactKey{}
		}
		size += len(field)
	}
	key := make([]byte, 0, size)
	for _, field := range fields {
		key = binary.BigEndian.AppendUint64(key, uint64(len(field)))
		key = append(key, field...)
	}
	return ExactKey{kind, string(key)}
}

func CommandKey(command, cwd, execution string) ExactKey {
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	return encodeKey("command", "fx-permission-state-v2", command, cwd, execution, osName)
}

func IsFileQuery(name string) bool {
	return name == "read_file" || name == "glob_files" || name == "grep_files"
}

// For structured tools fx includes the original JSON bytes, even whitespace.
func ExactActionKey(a *workspace.Action) (ExactKey, bool) {
	if IsFileQuery(a.Call.Name) {
		return encodeKey("structured_tool", "fx-permission-state-v1", a.Call.Name, a.Call.Arguments, "target", a.Target), true
	}
	command, execution, grantable := a.PermissionCommand()
	if command == "" {
		return ExactKey{}, false
	}
	return CommandKey(command, a.Target, execution), grantable
}

// Import a structured rule only when gx implements its full target contract.
func (key ExactKey) Supported() bool {
	if key.Canonical == "" || len(key.Canonical) > 4096 {
		return false
	}
	if key.Kind == "command" {
		return true
	}
	if key.Kind != "structured_tool" {
		return false
	}
	data := key.Canonical
	var fields [5]string
	for i := range fields {
		if len(data) < 8 {
			return false
		}
		n := binary.BigEndian.Uint64([]byte(data[:8]))
		data = data[8:]
		if n > uint64(len(data)) {
			return false
		}
		fields[i], data = data[:n], data[n:]
	}
	return data == "" && fields[0] == "fx-permission-state-v1" && IsFileQuery(fields[1]) && fields[2] != "" && fields[3] == "target" && fields[4] != ""
}
