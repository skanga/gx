package terminal

import (
	"os"
	"path/filepath"
	"strings"
)

// Only link common source and document types. A terminal can open a file
// through an OS handler, including one that runs executables or shortcuts.
func storyFileLink(name, target string) string {
	if !filepath.IsAbs(target) || strings.ContainsAny(target, "\\\u2026") {
		return name
	}
	safe := func(path string) bool {
		switch strings.ToLower(filepath.Ext(path)) {
		case ".go", ".mod", ".sum", ".md", ".txt", ".rst", ".json", ".yaml", ".yml", ".toml", ".csv", ".ts", ".tsx", ".js", ".jsx", ".css", ".rs", ".py", ".zig", ".c", ".h", ".cpp", ".hpp", ".java", ".kt", ".rb", ".xml", ".sql":
			return true
		}
		return false
	}
	if !safe(name) || !safe(target) {
		return name
	}
	return localFileLink(name, target)
}

func localFileLink(name, target string) string {
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil || resolved != target {
		return name
	}
	info, err := os.Stat(target)
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 != 0 {
		return name
	}
	var out strings.Builder
	out.WriteString("\x1b]8;;file://")
	const hex = "0123456789ABCDEF"
	for i := 0; i < len(target); i++ {
		b := target[i]
		if b >= 'A' && b <= 'Z' || b >= 'a' && b <= 'z' || b >= '0' && b <= '9' || strings.IndexByte("/._~-", b) >= 0 {
			out.WriteByte(b)
		} else {
			out.WriteByte('%')
			out.WriteByte(hex[b>>4])
			out.WriteByte(hex[b&15])
		}
	}
	return out.String() + "\x1b\\" + name + closeBlockLink
}
