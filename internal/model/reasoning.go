package model

import (
	"strconv"
	"strings"
)

// BindsReasoning matches the model families for which fx treats reasoning
// replay as dependent on the exact preceding conversation.
func BindsReasoning(name string) bool {
	gpt := strings.TrimPrefix(name, "openai/")
	if rest, ok := strings.CutPrefix(gpt, "gpt-"); ok {
		major, _, valid := reasoningVersion(rest)
		return valid && major >= 6
	}
	rest, ok := strings.CutPrefix(strings.TrimPrefix(name, "anthropic/"), "claude-")
	if !ok {
		return false
	}
	for rest != "" {
		part, next, _ := strings.Cut(rest, "-")
		rest = next
		digits := leadingDigits(part)
		if digits == "" {
			continue
		}
		major, minor, valid := reasoningVersion(part)
		if !valid {
			return false
		}
		if digits == part {
			// Longer numeric suffixes on Claude model IDs are release dates.
			if suffix := leadingDigits(rest); len(suffix) > 0 && len(suffix) <= 2 {
				minor, _ = strconv.ParseUint(suffix, 10, 32)
			}
		}
		return major > 4 || major == 4 && minor >= 6
	}
	return false
}

// GatewayCompactionVendor identifies catalog models supporting on-demand checkpoints.
func GatewayCompactionVendor(name string) string {
	if rest, ok := strings.CutPrefix(name, "openai/gpt-"); ok {
		major, _, valid := reasoningVersion(rest)
		if valid && major >= 6 {
			return "openai"
		}
	}
	if rest, ok := strings.CutPrefix(name, "anthropic/claude-"); ok {
		_, version, _ := strings.Cut(rest, "-")
		major, minor, valid := reasoningVersion(version)
		if valid && (major > 4 || major == 4 && minor >= 6) {
			return "anthropic"
		}
	}
	return ""
}

// GatewayCacheFamily names the explicit prompt marker supported by the route.
func GatewayCacheFamily(name string) string {
	if strings.HasPrefix(name, "anthropic/") {
		return "anthropic"
	}
	if version, ok := strings.CutPrefix(name, "openai/gpt-"); ok {
		major := leadingDigits(version)
		n, err := strconv.ParseUint(major, 10, 32)
		if err == nil && n > 5 {
			return "openai"
		}
		if err == nil && n == 5 {
			_, minor, valid := reasoningVersion(version)
			if valid && minor >= 6 {
				return "openai"
			}
		}
	}
	switch name {
	case "amazon/nova-micro", "amazon/nova-lite", "amazon/nova-pro", "amazon/nova-2-lite":
		return "bedrock"
	}
	return ""
}

func leadingDigits(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return s[:i]
}

func reasoningVersion(s string) (major, minor uint64, valid bool) {
	digits := leadingDigits(s)
	major, err := strconv.ParseUint(digits, 10, 32)
	if err != nil {
		return 0, 0, false
	}
	if rest, ok := strings.CutPrefix(s[len(digits):], "."); ok {
		minor, err = strconv.ParseUint(leadingDigits(rest), 10, 32)
	}
	return major, minor, err == nil
}

// FromOpenAIOrAnthropic recognizes both model family names and routed IDs.
func FromOpenAIOrAnthropic(id string) bool {
	id = strings.ToLower(id)
	if strings.HasPrefix(id, "openai/") || strings.HasPrefix(id, "anthropic/") {
		return true
	}
	name := id[strings.LastIndexByte(id, '/')+1:]
	for _, prefix := range []string{"gpt-", "claude", "chatgpt-", "codex-"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return strings.Contains(name, "anthropic.") || len(name) >= 2 && name[0] == 'o' && name[1] >= '0' && name[1] <= '9'
}
