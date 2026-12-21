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

func TestCredentialFieldsSubmitOnlyOnEnter(t *testing.T) {
	k := newHiddenKeyInput()
	defer k.clear()
	p := loginInput{lines: make(chan string, 2)}
	for _, key := range []key{'a', '\n', 'b'} {
		ev := inputEvent{key: key}
		k.input(ev)
		p.input(ev)
	}
	if k.submitted || len(p.lines) != 0 || string(k.draft) != "ab" || string(p.draft) != "ab" {
		t.Fatal("Ctrl+J changed or submitted the credential")
	}
	k.input(inputEvent{key: '\r'})
	p.input(inputEvent{key: '\r'})
	if !k.submitted || len(p.lines) != 1 || <-p.lines != "ab" {
		t.Fatal("Enter did not submit both fields")
	}
}
