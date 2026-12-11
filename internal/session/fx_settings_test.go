package session

import "testing"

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
		`"kind":"set","key":"language","value":"en"`,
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
