package model

import (
	"regexp"
	"strings"
	"unicode/utf8"
)

// Review diagnostics can contain shell assignments, JSON tool arguments and
// partial tokens at the byte limit. Match incomplete values as well.
var reviewCredentials = regexp.MustCompile(`(?i)([a-z0-9_.-]*(?:api[_-]?key|access[_-]?key|private[_-]?key|secret(?:[_-]?key)?|token|password|database_url)["']?\s*[:=]\s*|(?:bearer|basic)[ \t]+)("[^"]*(?:"|$)|'[^']*(?:'|$)|[^\s,;}]+)`)
var reviewTokens = regexp.MustCompile(`\b(?:sk-|sk_live_|pk_live_|github_pat_|gh[opusr]_|xox[bp]-|vcp_|AKIA|ASIA|AIDA|AGPA|AROA|ANPA)[A-Za-z0-9_-]+`)
var reviewUserinfo = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s@"']+:[^/\s@"']*(?:@|$)`)

func maskReviewCredential(match string) string {
	parts := reviewCredentials.FindStringSubmatch(match)
	value := parts[2]
	if len(value) > 0 && (value[0] == '"' || value[0] == '\'') {
		quote := value[:1]
		if len(value) > 1 && strings.HasSuffix(value, quote) {
			return parts[1] + quote + "[redacted]" + quote
		}
		return parts[1] + quote + "[redacted]"
	}
	return parts[1] + "[redacted]"
}

func ReviewTracePayload(s string, limit int) (text string, total, omitted int) {
	end := min(len(s), limit)
	for end < len(s) && end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	preview := strings.TrimSpace(s[:end])
	if preview == "" {
		return "", 0, 0
	}
	masked := reviewUserinfo.ReplaceAllString(preview, "${1}[redacted]@")
	masked = reviewCredentials.ReplaceAllStringFunc(masked, maskReviewCredential)
	masked = reviewTokens.ReplaceAllString(masked, "[redacted]")
	// With embedded line breaks or escaped quotes a credential may continue
	// beyond its first match, including inside a JSON-encoded shell command.
	escaped := strings.Contains(preview, `\`)
	if escaped && reviewCredentials.MatchString(strings.ReplaceAll(preview, `\`, "")) {
		masked = "[redacted]"
	} else if masked != preview && strings.ContainsAny(masked[strings.Index(masked, "[redacted]"):], "\\\r\n") {
		masked = "[redacted]"
	}
	return strings.Clone(masked), len(s), len(s) - end
}
