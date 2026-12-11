package model

import (
	"fmt"
	"regexp"
)

var secretAssignment = regexp.MustCompile(`(?i)(bearer[ \t]+|[a-z0-9_]*(?:api[_-]?key|token|password|secret)["']?\s*[:=]\s*["']?)[^\s,"';}]+`)
var tokenValue = regexp.MustCompile(`(?:sk-|ghp_|gho_|github_pat_|vcp_)[A-Za-z0-9_-]{12,}`)

// RedactDiagnostic masks credentials embedded in tool and provider error details.
func RedactDiagnostic(text string) string {
	return tokenValue.ReplaceAllString(secretAssignment.ReplaceAllString(text, "${1}[redacted]"), "[redacted]")
}

func ToolNotInToolbox(name string) error {
	return fmt.Errorf("No tool named %s is in the toolbox. Use toolbox search to find it.", ContextScalar(name))
}
