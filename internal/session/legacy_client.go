package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
)

const maxToolIdentityBytes = 256 << 10

// MCPToolIdentity describes a past call for display after the server disconnects.
type MCPToolIdentity struct {
	Server string `json:"server"`
	Tool   string `json:"tool"`
	Title  string `json:"title,omitempty"`
}

func (s *Session) MCPToolIdentity(name string) (MCPToolIdentity, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	identity, ok := s.state.ToolIdentities[name]
	return identity, ok
}

func restoreToolIdentities(raw []byte) map[string]MCPToolIdentity {
	if len(raw) == 0 || len(raw) > maxToolIdentityBytes || !utf8.Valid(raw) || !json.Valid(raw) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, _ := d.Token(); start != json.Delim('{') {
		return nil
	}
	identities := make(map[string]MCPToolIdentity)
	for d.More() && len(identities) < 1024 {
		key, err := d.Token()
		var identity MCPToolIdentity
		if err != nil || d.Decode(&identity) != nil || identity.Server == "" || identity.Tool == "" {
			return nil
		}
		title := strings.Trim(identity.Title, " \t\r\n\v\f")
		if strings.IndexFunc(title, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
			title = ""
		}
		if len(title) > 200 {
			end := 200
			for !utf8.RuneStart(title[end]) {
				end--
			}
			title = title[:end]
		}
		identity.Title = title
		identities[key.(string)] = identity
	}
	return identities
}

func restoreLegacyClient(dir string, state *snapshot) error {
	if err := checkStoreDirectory(dir); err != nil {
		return err
	}
	read := func(name string, limit int64) ([]byte, error) {
		file, err := openSnapshotFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, limit+1))
		if int64(len(data)) > limit {
			return nil, err
		}
		return data, err
	}
	prompt, err := read("system-prompt.txt", MaxClientPromptBytes)
	if err != nil {
		return err
	}
	if prompt != nil && utf8.Valid(prompt) {
		raw, err := json.Marshal(string(prompt))
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, &state.ClientPrompt); err != nil {
			return err
		}
	}
	raw, err := read("mcp-tool-identities.json", maxToolIdentityBytes)
	if err == nil {
		state.ToolIdentities = restoreToolIdentities(raw)
	}
	return err
}

// Cleanup requires every source field to survive import, including titles
// that the display reader may have normalized or truncated.
func savedLegacyToolIdentities(path string, original [sha256.Size]byte, saved map[string]MCPToolIdentity) bool {
	f, err := openSnapshotFile(path)
	if err != nil {
		return false
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxToolIdentityBytes+1))
	if err != nil || len(raw) > maxToolIdentityBytes || sha256.Sum256(raw) != original || !jsonwire.Valid(raw) {
		return false
	}
	var identities map[string]map[string]any
	if !jsonwire.ValidWithinDepth(string(raw), 2) || json.Unmarshal(raw, &identities) != nil || identities == nil || len(identities) != len(saved) {
		return false
	}
	for name, fields := range identities {
		identity, ok := saved[name]
		if !ok {
			return false
		}
		expected := map[string]any{"server": identity.Server, "tool": identity.Tool}
		if _, hasTitle := fields["title"]; hasTitle || identity.Title != "" {
			expected["title"] = identity.Title
		}
		if !maps.Equal(fields, expected) {
			return false
		}
	}
	return true
}
