package session

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDamagedMovedMap(t *testing.T) {
	const key = "tool-results/record"
	a := fxArtifacts{dir: t.TempDir()}
	blobs := filepath.Join(a.dir, "blobs")
	requireOK(t, os.Mkdir(blobs, 0700))
	data := []byte(fmt.Sprintf(`{%q:%q}`, key, strings.Repeat("a", 64)))
	hash := fmt.Sprintf("%x", sha256.Sum256(data))
	ref := json.RawMessage(fmt.Sprintf(`{"map":%q}`, hash))
	for _, contents := range [][]byte{nil, []byte("corrupt"), data} {
		if contents != nil {
			requireOK(t, os.WriteFile(filepath.Join(blobs, hash), contents, 0600))
		}
		requireOK(t, a.loadMoved(ref))
		path, digest, err := a.locate("tool-results", "record", "aaaaaaaaaaaaaaaa")
		if string(contents) == string(data) {
			if err != nil || path != filepath.Join(blobs, strings.Repeat("a", 64)) || digest != strings.Repeat("a", 64) {
				t.Fatal(path, digest, err)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal("unverified map resolved a result", path, err)
		}
	}
	invalid := []byte(`{"tool-results/record":"../another-session"}`)
	hash = fmt.Sprintf("%x", sha256.Sum256(invalid))
	requireOK(t, os.WriteFile(filepath.Join(blobs, hash), invalid, 0600))
	if err := a.loadMoved(json.RawMessage(fmt.Sprintf(`{"map":%q}`, hash))); !errors.Is(err, ErrInvalidSessionFormat) {
		t.Fatalf("invalid digest accepted: %v", err)
	}
}
