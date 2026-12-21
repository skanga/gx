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
var fxWebArtifactName = regexp.MustCompile(`^artifact-[A-Za-z0-9.-]*\.(pdf|png|jpg|gif|webp|svg|zip|bin)$`)

func validFXWebHandle(name string) bool {
	return len(name) <= 160 && !strings.Contains(name, "..") && fxWebArtifactName.MatchString(name)
}

var artifactExtensions = map[string]string{
	"application/pdf": "pdf", "image/png": "png", "image/jpeg": "jpg", "image/gif": "gif", "image/webp": "webp", "image/svg+xml": "svg", "application/zip": "zip",
}

func (s *Session) webArtifactDir() (string, error) {
	if s.memory || s.lock == nil {
		return "", os.ErrClosed
	}
	dir, err := sessionFilesDir(s.canonicalProfile, s.id)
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
	s.mu.Lock()
	defer s.mu.Unlock()
	digest := s.state.webDigest(handle)
	if digest == "" {
		return "", errors.New("InvalidArtifactHandle")
	}
	dir, err := s.webArtifactDir()
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, digest)
	f, err := safepath.Open(path, false)
	if err != nil {
		return "", err
	}
	return path, f.Close()
}

func (state *snapshot) webDigest(handle string) string {
	if webArtifactName.MatchString(handle) {
		digest, _, _ := strings.Cut(strings.TrimPrefix(handle, "artifact-"), ".")
		return digest
	}
	if digest := state.MovedWebArtifacts[handle]; validFXWebHandle(handle) && validArtifactDigest(digest) {
		return digest
	}
	return ""
}

var savedWebHandle = regexp.MustCompile(`<artifact_handle>(artifact-[a-zA-Z0-9.-]{1,160})</artifact_handle>`)

// Copy session downloads independently of the source journal. As in fx,
// the session folder may contain downloads absent from a shortened transcript.
func (s *Session) copySessionArtifacts(root, source string, state *snapshot) (bool, error) {
	complete, err := s.copyToolImages(root, source, state.Messages)
	if err != nil {
		return false, err
	}
	replays, err := s.copyShellReplays(root, state)
	if err != nil {
		return false, err
	}
	complete = complete && replays
	dir, err := sessionSubdir(root, source, "blobs", false)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	copied := map[string]bool{}
	if err == nil {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return false, err
		}
		for _, entry := range entries {
			digest := entry.Name()
			if !validArtifactDigest(digest) {
				continue
			}
			if !entry.Type().IsRegular() {
				complete = false
				continue
			}
			data, err := readFXBlob(filepath.Dir(dir), digest, 50<<20)
			if err != nil {
				complete = false
				continue
			}
			dst, err := s.webArtifactDir()
			if err != nil {
				return false, err
			}
			if _, err = saveContentFileAt(filepath.Join(dst, digest), data, sha256.Sum256(data), 0400); err != nil {
				return false, err
			}
			copied[digest] = true
		}
	}
	aliases := state.MovedWebArtifacts
	state.MovedWebArtifacts = nil
	for name, digest := range aliases {
		if !validFXWebHandle(name) || webArtifactName.MatchString(name) || !copied[digest] {
			complete = false
			continue
		}
		if state.MovedWebArtifacts == nil {
			state.MovedWebArtifacts = make(map[string]string)
		}
		state.MovedWebArtifacts[name] = digest
	}
	for _, op := range state.Operations {
		if op.Call.Name != "web_fetch" {
			continue
		}
		// Ignore handle-like text in untrusted fetched content.
		metadata, _, _ := strings.Cut(op.Result, "<content>")
		for _, match := range savedWebHandle.FindAllStringSubmatch(metadata, -1) {
			if !copied[state.webDigest(match[1])] {
				complete = false
			}
		}
	}
	return complete, nil
}
