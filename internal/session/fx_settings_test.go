package session

import (
	"errors"
	"testing"
)

func TestResumeFXCorrectedSettings(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "SettingsTest"
	var records []string
	for _, key := range []string{"prefs", "permissions", "title", "language", "client_prompt", "usage"} {
		records = append(records, `"kind":"set","key":"`+key+`","value":false`)
	}
	records = append(records,
		`"kind":"set","key":"prefs","value":{"model_id":"fixture","connection_id":"vercel","effort":"adaptive","fast_mode":true,"instructions":42}`,
		`"kind":"set","key":"permissions","value":{"schema_version":2,"next_generation":1,"rules":[]}`,
		`"kind":"set","key":"title","value":"corrected"`,
		`"kind":"set","key":"language","value":"  en  "`,
		`"kind":"set","key":"client_prompt","value":"review"`,
		`"kind":"set","key":"usage","value":{"input_tokens":42}`,
	)
	fxFamilyFixture(t, root, repo)(id, "root", "", records...)
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	v := s.state
	if v.Title != "corrected" || v.Language != "en" || v.Model == nil || v.Model.Connection != "gateway" || v.Model.ID != "fixture" || v.Fast == nil || !*v.Fast || v.Effort != "auto" || v.ImportedUsage == nil || v.ImportedUsage.Input == nil || *v.ImportedUsage.Input != 42 {
		t.Fatalf("incorrect restored settings: %+v", v)
	}
}

func TestResumeFXTextSettings(t *testing.T) {
	for _, tc := range []struct{ key, value string }{
		{"language", "null"}, {"language", "false"}, {"language", `"  "`},
		{"language", `"1234567890123456789012345"`}, {"title", "false"}, {"title", "null"},
		{"prefs", `{"provider":null,"model":"fixture","fast_mode":false,"effort":"auto"}`},
	} {
		t.Run(tc.key+"_"+tc.value, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			fxFamilyFixture(t, root, repo)("SettingsTest", "root", "", `"kind":"set","key":"`+tc.key+`","value":`+tc.value)
			s, err := OpenStoredID(root, repo, "SettingsTest")
			if s != nil {
				s.Close()
			}
			if !errors.Is(err, ErrInvalidFXSetting) {
				t.Fatalf("resume returned %v", err)
			}
		})
	}
}

func TestFXInvalidClientPromptOnlyBlocksEditor(t *testing.T) {
	for _, raw := range []string{"[255]", "[27,91,50,74]"} {
		root, repo := t.TempDir(), t.TempDir()
		const id = "ClientTest"
		fxFamilyFixture(t, root, repo)(id, "root", "", `"kind":"set","key":"client_prompt","value":`+raw)
		for i := 0; i < 2; i++ {
			s, err := OpenStoredID(root, repo, id)
			requireOK(t, err)
			if text, err := s.ClientPrompt(); text != "" || !errors.Is(err, ErrInvalidClientPrompt) {
				t.Fatal(text, err)
			}
			requireOK(t, s.Close())
		}
	}
}
