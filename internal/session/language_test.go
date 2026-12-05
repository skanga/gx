package session

import (
	"gx/internal/model"
	"testing"
)

func TestPromptLanguage(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{"puoi aprire la landing page", "und-Latn"}, {"привет", "und-Cyrl"},
		{"افتح الصفحة الرئيسية", "und-Arab"}, {"שלום", "und-Hebr"}, {"नमस्ते", "und-Deva"},
		{"ภาษาไทย", "und-Thai"}, {"γειά", "und-Grek"}, {"漢字", "und-Hani"},
		{"파일 A", "ko"}, {"資料を確認", "ja"}, {"한국어と", "ja"}, {"aя", ""}, {"123 × ÷ 👍", ""},
	} {
		if got := promptLanguage(tc.text); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.text, got, tc.want)
		}
	}
}
func TestLanguageFromRetainedHistory(t *testing.T) {
	state := snapshot{Messages: []model.Message{{Role: "user", Content: "資料を確認"}, {Role: "assistant", Content: "answer"}, {Role: "user", Content: "👍"}, {Role: "user", Content: "안녕"}}}
	if got := state.conversationLanguage(); got != "ko" {
		t.Fatal(got)
	}
	state.Messages = state.Messages[:3]
	if got := state.conversationLanguage(); got != "ja" {
		t.Fatal(got)
	}
}
