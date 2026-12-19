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

func TestGoogleModelAndCredentialSelection(t *testing.T) {
	const connection = "google:fixture"
	root := t.TempDir()
	if err := SelectGatewaySource(root, "gateway:fixture", "old-model", "fx_login"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ choice, model, wantSource string }{
		{GoogleSubscription, "plan-model", "fx_login"},
		{GeminiAPIKey, "key-model", GeminiAPIKey},
		{GoogleSubscription, "next-plan", ""},
	} {
		if err := SelectGoogleSource(root, connection, tc.model, tc.choice); err != nil {
			t.Fatal(err)
		}
		if source, err := SavedCredentialSource(root); err != nil || source != tc.wantSource {
			t.Fatalf("credential = %q, want %q, error %v", source, tc.wantSource, err)
		}
		if model, err := Model(root, connection); err != nil || model != tc.model {
			t.Fatalf("model = %q, want %q, error %v", model, tc.model, err)
		}
	}
	if err := SelectGoogleSource(root, connection, "", GeminiAPIKey); err == nil {
		t.Fatal("accepted invalid model")
	}
	if source, err := SavedCredentialSource(root); err != nil || source != "" {
		t.Fatalf("credential changed after failure: %q, %v", source, err)
	}
}
