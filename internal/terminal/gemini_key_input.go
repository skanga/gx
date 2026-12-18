package terminal

import (
	"context"
	"unicode/utf8"

	"gx/internal/gateway"
	"gx/internal/syntax"
)

// The event loop owns the fixed-size draft until submission. The writer then
// owns those bytes and clears them after the credential store returns.
type hiddenKeyInput struct {
	draft     []byte
	ready     chan []byte
	submitted bool
}

func newHiddenKeyInput() *hiddenKeyInput {
	return &hiddenKeyInput{draft: make([]byte, 0, gateway.MaxKeyBytes), ready: make(chan []byte, 1)}
}

// input rejects an oversized paste as a whole, preserving the previous draft.
func (k *hiddenKeyInput) input(ev inputEvent) bool {
	if k.submitted {
		return true
	}
	submit := ev.submit || ev.key == '\r' || ev.key == '\n'
	text := ev.line
	if !submit && !ev.pasted {
		switch {
		case ev.key == 8 || ev.key == 127:
			_, size := utf8.DecodeLastRune(k.draft)
			clear(k.draft[len(k.draft)-size:])
			k.draft = k.draft[:len(k.draft)-size]
			return true
		case ev.key >= 32 && ev.key <= utf8.MaxRune:
			text = string(rune(ev.key))
		default:
			return true
		}
	}
	start := len(k.draft)
	for i := 0; i < len(text); i++ {
		b := text[i]
		if b < 32 || b == 127 {
			continue
		}
		if len(k.draft) == cap(k.draft) {
			clear(k.draft[start:])
			k.draft = k.draft[:start]
			return false
		}
		k.draft = append(k.draft, b)
	}
	if submit && len(k.draft) > 0 {
		k.ready <- k.draft
		k.draft = nil
		k.submitted = true
	}
	return true
}

func (k *hiddenKeyInput) save(ctx context.Context, store func(context.Context, []byte) error) error {
	select {
	case key := <-k.ready:
		defer clear(key)
		return store(ctx, key)
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (k *hiddenKeyInput) clear() {
	clear(k.draft)
	select {
	case key := <-k.ready:
		clear(key)
	default:
	}
}

// keyPromptRows only receives display metadata. Key bytes stay in hiddenKeyInput.
func keyPromptRows(provider string, width, height int, palette syntax.Palette) []string {
	if width < 1 || height < 1 {
		return nil
	}
	file := gateway.GeminiKeyFile
	if provider == "gateway" {
		file = gateway.KeyFile
	}
	help := "enter saves · esc cancels"
	if width < 25 {
		help = "enter save  esc cancel"
	}
	lines := []string{help, "/provider " + provider + " api-key", "Saves to " + gateway.KeyStorageLabel(file)}
	lines = lines[:min(height, len(lines))]
	if len(lines) > 1 {
		lines[0], lines[1] = lines[1], lines[0]
	}
	for i, line := range lines {
		lines[i] = palette.Paint("dim", clipPanelText(line, width))
	}
	return lines
}
