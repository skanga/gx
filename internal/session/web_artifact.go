package session

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gx/internal/safepath"
)

var webArtifactName = regexp.MustCompile(`^artifact-[0-9a-f]{64}\.(pdf|png|jpg|gif|webp|svg|zip|bin)$`)
var artifactExtensions = map[string]string{
	"application/pdf": "pdf", "image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp", "image/svg+xml": "svg", "application/zip": "zip",
}

func (s *Session) webArtifactDir() (string, error) {
	if s.memory || s.lock == nil {
		return "", os.ErrClosed
	}
	dir, err := s.filesDir(s.id)
	if err != nil {
		return "", err
	}
	return ensureFilesDir(filepath.Join(dir, "blobs"))
}

func (s *Session) WriteWebArtifact(mimeType string, data []byte) (handle, path string, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(data) > 50<<20-s.webArtifactBytes {
		return "", "", errors.New("ArtifactQuotaExceeded")
	}
	if s.webArtifactCount >= 1024 {
		return "", "", errors.New("ArtifactFileCapExceeded")
	}
	dir, err := s.webArtifactDir()
	if err != nil {
		return "", "", err
	}
	ext := artifactExtensions[mimeType]
	if ext == "" {
		ext = "bin"
	}
	hash := sha256.Sum256(data)
	handle = fmt.Sprintf("artifact-%x.%s", hash, ext)
	path, err = saveContentFileAt(filepath.Join(dir, fmt.Sprintf("%x", hash)), data, hash, 0400)
	if err != nil {
		return "", "", err
	}
	s.webArtifactBytes += len(data)
	s.webArtifactCount++
	return handle, path, nil
}

func (s *Session) WebArtifactPath(handle string) (string, error) {
	if !webArtifactName.MatchString(handle) {
		return "", errors.New("InvalidArtifactHandle")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.webArtifactDir(); err != nil {
		return "", err
	}
	digest, _, _ := strings.Cut(strings.TrimPrefix(handle, "artifact-"), ".")
	// Return the same pinned path that was checked, even if a profile
	// ancestor was reached through a filesystem alias.
	canonical := filepath.Join(s.canonicalProfile, "session-files", s.id, "blobs", digest)
	f, err := safepath.Open(canonical, false)
	if err != nil {
		return "", err
	}
	return canonical, f.Close()
}
