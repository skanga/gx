package session

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWebArtifactStoreFailures(t *testing.T) {
	s, err := Open(t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.webArtifactBytes = 50 << 20
	if _, _, err := s.WriteWebArtifact("application/pdf", []byte{1}); err == nil || err.Error() != "ArtifactQuotaExceeded" {
		t.Fatal(err)
	}
	s.webArtifactBytes = 0
	s.webArtifactCount = 1024
	if _, _, err := s.WriteWebArtifact("application/pdf", nil); err == nil || err.Error() != "ArtifactFileCapExceeded" {
		t.Fatal(err)
	}
	s.webArtifactCount = 0
	if _, err := s.WebArtifactPath("../outside"); err == nil {
		t.Fatal("accepted traversal")
	}
	dir, err := s.filesDir(s.ID())
	if err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(dir, "blobs")); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, _, err := s.WriteWebArtifact("image/png", []byte{1}); err == nil {
		t.Fatal("followed directory link")
	}
	entries, err := os.ReadDir(outside)
	if err != nil || len(entries) != 0 || s.webArtifactCount != 0 {
		t.Fatal(entries, err, s.webArtifactCount)
	}
}
