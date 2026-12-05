package model

import "testing"

func TestBindsReasoningModelForms(t *testing.T) {
	for _, name := range []string{"gpt-6", "openai/gpt-6.1-sol", "gpt-4000000000", "anthropic/claude-opus-4.6", "claude-sonnet-4-6@20260115", "claude-5-opus", "claude-opus-4-99"} {
		if !BindsReasoning(name) {
			t.Error("missed", name)
		}
	}
	for _, name := range []string{"gpt-5.6", "openai/gpt-oss-120b", "gpt-6.", "gpt-4294967296", "other/gpt-6", "openai/claude-opus-5", "anthropic/gpt-6", "claude-opus-4-20250514", "claude-3-7-sonnet", "claude-opus-4.5"} {
		if BindsReasoning(name) {
			t.Error("unexpected match", name)
		}
	}
}
