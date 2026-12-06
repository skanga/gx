package workspace

import (
	"encoding/json"
	"errors"
	"os"
	"runtime"
	"strings"
	"syscall"

	"gx/internal/model"
)

var errNotRegular = errors.New("not a regular file")

type fileDiagnostic struct {
	Type    string `json:"type"`
	Tool    string `json:"tool_name"`
	Message string `json:"message"`
	Details struct {
		Field string `json:"field,omitempty"`
		Path  string `json:"path"`
		Code  string `json:"error"`
	} `json:"details"`
	Suggestion string `json:"suggestion"`
}

// FileToolFailure preserves the OS cause while supplying a replayable tool result.
type FileToolFailure struct {
	cause      error
	Diagnostic fileDiagnostic `json:"error"`
}

func (e *FileToolFailure) Unwrap() error { return e.cause }
func (e *FileToolFailure) Error() string {
	body, _ := json.Marshal(e)
	return string(body)
}

func fileFailure(tool, path string, err error) error {
	if err == nil {
		return nil
	}
	denied := errors.Is(err, os.ErrPermission)
	if tool != "read_file" && (!denied || tool != "glob_files" && tool != "grep_files") {
		return err
	}
	d := fileDiagnostic{Type: "tool_execution_failed", Tool: tool, Message: "read_file failed", Suggestion: "Run glob_files to discover matching paths, or check the path relative to the workspace."}
	d.Details.Path = model.RedactDiagnostic(path)
	d.Details.Field = "path"
	switch {
	case denied:
		d.Details.Field = ""
		d.Details.Code = "AccessDenied"
		if errors.Is(err, syscall.EPERM) {
			d.Details.Code = "PermissionDenied"
		}
		d.Message = "Operating system denied filesystem access"
		d.Suggestion = "Do not retry this path unchanged or propose a symlink. gx permissions cannot override the operating system. "
		if runtime.GOOS == "darwin" {
			d.Suggestion += "If the path is in a protected folder such as Desktop, Documents, or Downloads, ask the user to grant the terminal app Files and Folders or Full Disk Access. "
		}
		d.Suggestion += "Ask the user to correct OS filesystem permissions or move/copy the project to an accessible location."
	case errors.Is(err, errNotRegular):
		d.Details.Code = "NotRegularFile"
		d.Message = "read_file requires a regular file"
		d.Suggestion = "Use glob_files to inspect directory contents, then choose a regular file."
	case errors.Is(err, os.ErrNotExist):
		d.Details.Code = "FileNotFound"
	case errors.Is(err, syscall.ENOTDIR):
		d.Details.Code = "NotDir"
	case errors.Is(err, syscall.ELOOP):
		d.Details.Code = "SymLinkLoop"
	case errors.Is(err, syscall.ENAMETOOLONG):
		d.Details.Code = "NameTooLong"
	default:
		// Keep argument validation, policy refusals, and approval changes distinct.
		var pe *os.PathError
		if !errors.As(err, &pe) {
			return err
		}
		d.Details.Code = "InputOutput"
	}
	return &FileToolFailure{cause: err, Diagnostic: d}
}

// FileFailureSummary renders current JSON diagnostics and older plain-text session results.
func FileFailureSummary(tool, result, path string) string {
	var failure FileToolFailure
	if json.Unmarshal([]byte(result), &failure) == nil && failure.Diagnostic.Type == "tool_execution_failed" && failure.Diagnostic.Tool == tool {
		d := failure.Diagnostic
		if d.Details.Code == "FileNotFound" {
			return "Path not found: " + model.RedactDiagnostic(path)
		}
		return d.Message
	}
	if tool == "read_file" && strings.HasSuffix(result, ": no such file or directory") {
		return "Path not found: " + model.RedactDiagnostic(path)
	}
	line, _, _ := strings.Cut(result, "\n")
	return line
}
