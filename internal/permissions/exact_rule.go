package permissions

import (
	"encoding/binary"
	"runtime"
	"strings"

	"gx/internal/model"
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
	return commandKeyForOS(command, cwd, execution, osName)
}

func commandKeyForOS(command, cwd, execution, osName string) ExactKey {
	return encodeKey("command", "fx-permission-state-v2", command, cwd, execution, osName)
}

// MigrateCommandKey decodes the backend and target OS recorded by fx schema 1.
func MigrateCommandKey(canonical string) (key ExactKey, backend string, ok bool) {
	var fields [7]string
	for i := range fields {
		if len(canonical) < 8 {
			return ExactKey{}, "", false
		}
		n := binary.BigEndian.Uint64([]byte(canonical[:8]))
		canonical = canonical[8:]
		if n > uint64(len(canonical)) {
			return ExactKey{}, "", false
		}
		fields[i], canonical = canonical[:n], canonical[n:]
	}
	if canonical != "" || fields[0] != "fx-permission-state-v1" || fields[1] == "" || fields[2] == "" || (fields[3] != "foreground" && fields[3] != "background") || fields[5] == "" {
		return ExactKey{}, "", false
	}
	key = commandKeyForOS(fields[1], fields[2], fields[3], fields[5])
	return key, fields[4], key.Canonical != ""
}

func IsFileQuery(name string) bool {
	return name == "read_file" || name == "glob_files" || name == "grep_files"
}

// ShellControlKey binds a terminal control to the exact request, including the job ID.
func ShellControlKey(call model.Call) ExactKey {
	args := call.Arguments
	if raw := call.OriginalControlArgs; raw != "" && workspace.NormalizeShellArguments(raw) == args {
		args = raw
	}
	return encodeKey("structured_tool", "fx-permission-state-v1", "shell", args, "target", "shell")
}

// FXDynamicKey identifies an imported MCP rule. A name alone cannot
// establish whether the current server still owns the original tool.
func FXDynamicKey(name, args string) ExactKey {
	return encodeKey("structured_tool", "fx-permission-state-v1", name, args, "target", name)
}

// For structured tools fx includes the original JSON bytes, even whitespace.
func ExactActionKey(a *workspace.Action) (ExactKey, bool) {
	if a.IsMCPCall() {
		identity, raw := a.MCPPermissionIdentity()
		if identity == "" {
			return ExactKey{}, false
		}
		return encodeKey("structured_tool", "gx-mcp-permission-v1", a.Call.Name, raw, "target", identity), true
	}
	if a.Edit != nil {
		fields := a.MutationPermissionFields()
		if len(fields) == 0 {
			return ExactKey{}, false
		}
		return encodeKey("file_mutation", fields...), true
	}
	if targets := a.VisionPermissionTargets(); len(targets) > 0 {
		fields := []string{"fx-permission-state-v1", "vision", a.Call.Arguments}
		for _, target := range targets {
			fields = append(fields, target.Role, target.Path)
		}
		return encodeKey("structured_tool", fields...), true
	}
	if a.Call.Name == "shell" && a.PermissionTool() == "terminal" {
		return ShellControlKey(a.Call), true
	}
	if IsFileQuery(a.Call.Name) || a.Call.Name == "monitor" || a.Call.Name == "install_skill" || a.Call.Name == "web_fetch" || a.ResultRead != nil || a.Call.Name == "ask_user_question" {
		target := a.Target
		if a.Call.Name == "install_skill" {
			var ok bool
			if target, ok = a.SkillPermissionTarget(); !ok {
				return ExactKey{}, false
			}
		}
		return encodeKey("structured_tool", "fx-permission-state-v1", a.Call.Name, a.Call.Arguments, "target", target), true
	}
	command, execution, grantable := a.PermissionCommand()
	if command == "" {
		return ExactKey{}, false
	}
	return CommandKey(command, a.Target, execution), grantable
}

// Stored keys are length-prefixed byte fields. Restrict imports to target contracts gx implements.
func (key ExactKey) Supported() bool {
	// fx imports legacy command identities as opaque bytes. They can only
	// match a prepared action by exact equality, and remain revocable.
	if key.Kind == "command" {
		return len(key.Canonical) > 0 && len(key.Canonical) <= 4096
	}
	return key.ValidForSave()
}

// ValidForSave checks newly issued identities before they enter the journal.
func (key ExactKey) ValidForSave() bool {
	if key.Canonical == "" || len(key.Canonical) > 4096 {
		return false
	}
	data := key.Canonical
	next := func() string {
		if len(data) < 8 {
			data = ""
			return ""
		}
		n := binary.BigEndian.Uint64([]byte(data[:8]))
		data = data[8:]
		if n > uint64(len(data)) {
			data = ""
			return ""
		}
		field := data[:n]
		data = data[n:]
		return field
	}
	version, tool := next(), next()
	switch key.Kind {
	case "command":
		cwd, execution, targetOS := next(), next(), next()
		return version == "fx-permission-state-v2" && tool != "" && cwd != "" &&
			(execution == "foreground" || execution == "background" || execution == "tty") &&
			targetOS != "" && data == ""
	case "structured_tool":
		if version == "gx-mcp-permission-v1" {
			return strings.HasPrefix(tool, "mcp_") && next() != "" && next() == "target" && len(next()) == 64 && data == ""
		}
		if version != "fx-permission-state-v1" || next() == "" {
			return false
		}
		role := next()
		if strings.HasPrefix(tool, "mcp_") || tool == "shell" || tool == "monitor" || tool == "read_tool_result" || tool == "ask_user_question" {
			return role == "target" && next() == tool && data == ""
		}
		if tool != "vision" {
			return (IsFileQuery(tool) || tool == "install_skill" || tool == "web_fetch") && role == "target" && next() != "" && data == ""
		}
		if role == "target" {
			return next() == "vision" && data == ""
		}
		for role == "image" && next() != "" {
			if data == "" {
				return true
			}
			role = next()
		}
		return false
	case "file_mutation":
		if version != "fx-permission-state-file-v1" || (tool != "write_file" && tool != "edit_file") || len(next()) != 32 || next() == "" {
			return false
		}
		kind := next()
		if (tool == "write_file" && kind != "write") || (tool == "edit_file" && kind != "edit") {
			return false
		}
		switch next() {
		case "preimage-absent":
			if kind != "write" {
				return false
			}
		case "preimage-present":
			if len(next()) != 32 {
				return false
			}
		default:
			return false
		}
		if len(next()) != 32 {
			return false
		}
		count := 0
		for data != "" {
			if next() == "" {
				return false
			}
			role, disposition := next(), next()
			if count == 0 {
				if role != "target" || disposition != "target_entry" {
					return false
				}
			} else if role != "parent" || (disposition != "existing_parent" && disposition != "create_parent") {
				return false
			}
			id := next()
			if id != "identity-absent" {
				if len(id) != 8 || len(next()) != 8 {
					return false
				}
				typ := next()
				if (role == "target" && typ != "file") || (role == "parent" && typ != "directory") {
					return false
				}
			}
			count++
		}
		return count >= 2
	}
	return false
}
