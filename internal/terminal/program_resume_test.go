package terminal

import (
	"encoding/base64"
	"os"
	"strings"
	"testing"
)

func TestProgramResumeVectorAndFallback(t *testing.T) {
	r := ProgramResume{token: "dummy-token-replace-me", executable: "gx", reported: true}
	want := "\x1b]7577;pid=74877:time=1795543200:clear=1:mac=c30603369f98fef581a4098be889175b0c74f0641e49f8b25f4326cb38f97c93\x1b\\"
	if got := r.clear("pid=74877:time=1795543200"); got != want {
		t.Fatal(got)
	}
	for _, folder := range []string{"/" + strings.Repeat("a", 2000), "/bad\x1bpath", "/bad\xff"} {
		r.lastID = ""
		frame := r.update("saved-id", folder, "/work")
		if !strings.Contains(frame, ","+base64.StdEncoding.EncodeToString([]byte("saved-id"))+":cwd=") || len(frame) > 2048 {
			t.Fatal(frame)
		}
		if r.update("saved-id", folder, "/work") != "" {
			t.Fatal("duplicate report")
		}
	}
	if !strings.Contains(r.update("new", "", "/unsafe\x00"), ":clear=1:") {
		t.Fatal("stale report")
	}
}

func TestTakeProgramResume(t *testing.T) {
	for _, tc := range []struct {
		token string
		valid bool
	}{{"", false}, {strings.Repeat("a", 21), false}, {strings.Repeat("_", 22), true}, {strings.Repeat("-", 64), true}, {strings.Repeat("a", 65), false}, {strings.Repeat("+", 22), false}} {
		t.Setenv("OSC7577_TOKEN", tc.token)
		got := TakeProgramResume()
		if (got != nil) != tc.valid {
			t.Fatalf("unexpected result for token of length %d", len(tc.token))
		}
		if _, ok := os.LookupEnv("OSC7577_TOKEN"); ok {
			t.Fatal("token still in child environment")
		}
	}
}
