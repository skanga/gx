package agent

import (
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReplayBoundaries(t *testing.T) {
	p := filepath.Join(t.TempDir(), "output")
	data := strings.Repeat("x", 96<<10-2) + "NEEDLE" + strings.Repeat("y", 128<<10) + "\n\xff\x00"
	if err := os.WriteFile(p, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	ctx := context.Background()
	out, err := (resultSelector{Handle: "test", Query: "NEEDLE"}).readReplay(ctx, f)
	if err != nil || !strings.Contains(out, "1|[line excerpt]") || !strings.Contains(out, "NEEDLE") || len(out) > 66<<10 {
		t.Fatal(len(out), err)
	}
	start, count := uint64(len(data)-1), uint64(2)
	out, err = (resultSelector{Handle: "test", Start: &start, Count: &count}).readReplay(ctx, f)
	if err != nil || !strings.Contains(out, `encoding="base64"`) || !strings.Contains(out, base64.StdEncoding.EncodeToString([]byte{0xff, 0})) {
		t.Fatal(out, err)
	}
}
