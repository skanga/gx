package profile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestGooglePreferencePreservesOtherSources(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, SettingsFile)
	for _, raw := range []string{`{"credential_source": null}`, `{"credential_source":"invalid"}`, `{"credential_source":1}`} {
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := SavedCredentialSource(root); err == nil {
			t.Fatal("accepted invalid preference", raw)
		}
	}
	if err := os.WriteFile(path, []byte(`{"credential_source":"fx_login"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if changed, err := SetGoogleCredentialSource(root, ""); err != nil || changed {
		t.Fatal(changed, err)
	}
	if source, err := SavedCredentialSource(root); err != nil || source != "fx_login" {
		t.Fatal(source, err)
	}
}
