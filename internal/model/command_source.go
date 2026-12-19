package model

import "strings"

// CommandSourceText shortens workspace paths in a command for display only.
// Root matches must span a path component, including inside quoted arguments.
func CommandSourceText(command, root string) string {
	const prefix = "cd . &&"
	if rest, ok := strings.CutPrefix(command, prefix); ok {
		if trimmed := strings.TrimLeft(rest, " \t\n"); trimmed != rest && trimmed != "" {
			command = trimmed
		}
	}
	command = WorkspacePathText(command, root)
	if !strings.ContainsAny(command, "\r\n") {
		return command
	}
	var out strings.Builder
	newline := false
	for i := 0; i < len(command); {
		c := command[i]
		if c == '\r' || c == '\n' {
			newline = true
			i++
			continue
		}
		if newline {
			if c == ' ' || c == '\t' {
				i++
				continue
			}
			if out.Len() > 0 {
				out.WriteByte(' ')
			}
			newline = false
		}
		out.WriteByte(c)
		i++
	}
	return out.String()
}

func pathTokenByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.IndexByte("/-._~", c) >= 0
}

// WorkspacePathText abbreviates complete workspace path prefixes in displayed
// output without changing whitespace, sibling paths or the saved result.
func WorkspacePathText(text, root string) string {
	root = strings.TrimRight(root, "/")
	if !strings.HasPrefix(root, "/") {
		return text
	}
	var out strings.Builder
	start := 0
	for pos := 0; pos < len(text); {
		offset := strings.Index(text[pos:], root)
		if offset < 0 {
			break
		}
		i := pos + offset
		end := i + len(root)
		if (i == 0 || !pathTokenByte(text[i-1])) && (end == len(text) || text[end] == '/' || !pathTokenByte(text[end])) {
			out.WriteString(text[start:i])
			out.WriteByte('.')
			start = end
		}
		pos = end
	}
	if start == 0 {
		return text
	}
	out.WriteString(text[start:])
	return out.String()
}
