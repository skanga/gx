//go:build linux || darwin

package rex

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestTitleLabel(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"  prose\tfrom\ra\nprompt\x7f\u009b!  ", "prose from a prompt!"},
		{"a\xffb�", "ab�"}, {"\x00\x1b\t", ""}, {strings.Repeat("🌍", 129), strings.Repeat("🌍", 128)},
		{strings.Repeat(" ", 128) + "a", ""},
	} {
		if got := titleLabel(tc.raw); got != tc.want {
			t.Errorf("label %q, want %q", got, tc.want)
		}
	}
}

func TestRexNamingOptionAndLabel(t *testing.T) {
	for _, s := range []string{"morning-atoll", "a-z"} {
		if !automaticLabel(s) {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"Morning-atoll", "morning-", "-atoll", "a-b-c", "a1-b", "My Project", ""} {
		if automaticLabel(s) {
			t.Fatal(s)
		}
	}
	if !namingEnabled([]byte(`{"harnesses":[null,{"session_naming":false},{"session_naming":true}]}`)) {
		t.Fatal("ignored enabled harness")
	}
	for _, raw := range []string{`{"harnesses":[{"SESSION_NAMING":true}]}`, `{"harnesses":[{"session_naming":"true"}]}`, `{}`, `bad`} {
		if namingEnabled([]byte(raw)) {
			t.Fatal(raw)
		}
	}
}

const renameCLI = `#!/bin/sh
case "$1 $2" in
 "skill status") echo '{"harnesses":[{"session_naming":true}]}';;
 "session inspect") test "$4" = "--" && test "$5" = "block:1" || exit 3
    printf '{"label":"%s"}' "$(cat "$REX_BIN_DIR/label")";;
 "session rename") test "$3" = "--" && test "$4" = "block:1" && test "$#" = 5 || exit 3
    if test "$5" = first; then touch "$REX_BIN_DIR/held"; while ! test -e "$REX_BIN_DIR/release"; do sleep .02; done; fi
    printf '%s' "$5" > "$REX_BIN_DIR/label"
    echo "$5" >> "$REX_BIN_DIR/log"
    test "$5" != first;;
 *) exit 1;;
esac
`

func TestRenamerCoalescesAndReconcilesFailedWrite(t *testing.T) {
	bin, work, storage := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("REX_BIN_DIR", bin)
	t.Setenv("REX_BLOCK", "block:1")
	t.Setenv("REX_SERVER", "unix:///fixture")
	write := func(name, text string, mode os.FileMode) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(bin, name), []byte(text), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("rex", renameCLI, 0700)
	write("label", "quiet-meadow", 0600)
	wait := func(name, want string) {
		t.Helper()
		deadline := time.Now().Add(4 * time.Second)
		for time.Now().Before(deadline) {
			b, err := os.ReadFile(filepath.Join(bin, name))
			if err == nil && string(b) == want {
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("timed out waiting for %s to contain %q", name, want)
	}
	r := StartRenamer(storage, work)
	if r == nil {
		t.Fatal("no renamer")
	}
	defer r.Close()
	r.Request("first")
	wait("held", "")
	r.Request("second")
	r.Request("third")
	write("release", "", 0600)
	wait("log", "first\nthird\n")
	c := client{executable: filepath.Join(bin, "rex"), block: "block:1"}
	write("label", "chosen by user", 0600)
	if c.rename(context.Background(), "replace", "third") {
		t.Fatal("overwrote a user label")
	}
	write("label", "third", 0600)
	if c.rename(context.Background(), "third", "") {
		t.Fatal("took ownership of an existing title")
	}
}
