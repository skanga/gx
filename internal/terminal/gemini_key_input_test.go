package terminal

import (
	"strings"
	"testing"

	"gx/internal/gateway"
)

func TestGeminiKeyPasteBoundary(t *testing.T) {
	k := newHiddenKeyInput()
	k.input(inputEvent{key: 'a'})
	if k.input(inputEvent{pasted: true, line: strings.Repeat("x", gateway.MaxKeyBytes)}) || string(k.draft) != "a" {
		t.Fatal("oversized paste changed the previous key")
	}
	k.input(inputEvent{pasted: true, line: "\rb\nc"})
	k.input(inputEvent{key: 127})
	if !k.input(inputEvent{submit: true}) || !k.submitted {
		t.Fatal("submission failed")
	}
	key := <-k.ready
	if string(key) != "ab" || k.draft != nil {
		t.Fatal("incorrect submitted key")
	}
	clear(key)
}

func TestGeminiKeyCancelClearsBytes(t *testing.T) {
	for _, submitted := range []bool{false, true} {
		k := newHiddenKeyInput()
		k.input(inputEvent{pasted: true, line: "fixture"})
		storage := k.draft
		if submitted {
			k.input(inputEvent{submit: true})
		}
		k.clear()
		for _, b := range storage {
			if b != 0 {
				t.Fatal("retained key input")
			}
		}
	}
}
