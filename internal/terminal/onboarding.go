package terminal

import (
	"os"
	"strings"

	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/syntax"
)

const welcomeLabel = "Welcome to gx"

func (t *Terminal) credentialPicker(client *provider.Client) *sessionPicker {
	if !t.raw || t.NewProvider == nil || client == nil {
		return nil
	}
	skip := strings.TrimSpace(os.Getenv("GX_TEST_SKIP_ONBOARDING"))
	if skip != "" && skip != "0" && !strings.EqualFold(skip, "false") {
		return nil
	}
	// Status reports the active sign-in independently of extra request headers.
	auth := client.Status(nil).Auth
	if auth.Source != "missing" && auth.Source != "unavailable" {
		return nil
	}
	items := []pickerItem{{id: "gateway", text: "Sign in with Vercel"}}
	if profile.ProfileExperimentEnabled(t.Storage, "google") {
		items = append(items, pickerItem{id: "google", text: "Sign in with Google (AI Ultra)"}, pickerItem{id: "gemini-key", text: "Gemini API key"})
	}
	items = append(items, pickerItem{id: "codex", text: "Sign in with Codex"}, pickerItem{id: "grok", text: "Sign in with Grok"}, pickerItem{id: "gateway-key", text: "Add an API key"})
	return &sessionPicker{label: welcomeLabel, items: items}
}

func (p *sessionPicker) welcomeRows(width, height int, palette syntax.Palette) []string {
	count := min(len(p.items), max(0, height-1))
	if count == 0 && height > 0 {
		count = 1
	}
	first := max(0, p.selected-count+1)
	var rows []string
	for i := first; i < first+count; i++ {
		label := "  " + p.items[i].text
		if i == p.selected {
			label = palette.Paint("hint", clipPanelText("› "+p.items[i].text, width))
		} else {
			label = clipPanelText(label, width)
		}
		rows = append(rows, label)
	}
	if len(rows) < height {
		rows = append(rows, clipPanelText("esc to set up later · explore all commands with /help", width))
	}
	return rows
}
