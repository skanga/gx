package session

import (
	"encoding/json"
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

func TestInspectFXPermissions(t *testing.T) {
	const id = "SettingsTest"
	const valid = `{"schema_version":2,"next_generation":1,"rules":[]}`
	const future = `{"schema_version":3,"next_generation":1,"rules":[]}`
	for _, tc := range []struct {
		name   string
		values []string
		valid  bool
	}{
		{"absent", nil, true},
		{"valid", []string{valid}, true},
		{"future version", []string{future}, true},
		{"corrected", []string{"false", valid}, true},
		{"broken replacement", []string{valid, "false"}, false},
		{"wrong case", []string{`{"SCHEMA_VERSION":2,"next_generation":1,"rules":[]}`}, false},
		{"duplicate field", []string{`{"schema_version":2,"next_generation":0,"next_generation":1,"rules":[]}`}, false},
		{"missing version", []string{`{"next_generation":1,"rules":[]}`}, false},
		{"zero generation", []string{`{"schema_version":2,"next_generation":0,"rules":[]}`}, false},
		{"invalid rule", []string{`{"schema_version":2,"next_generation":1,"rules":[{}]}`}, false},
		{"internal field", []string{`{"schema_version":2,"next_generation":1,"rules":[],"after_messages":1}`}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			var records []string
			for _, value := range tc.values {
				records = append(records, `"kind":"set","key":"permissions","value":`+value)
			}
			fxFamilyFixture(t, root, repo)(id, "root", "", records...)
			_, err := Inspect(root, repo, id, 0)
			if tc.valid {
				requireOK(t, err)
			} else if !errors.Is(err, ErrInvalidSessionFormat) {
				t.Fatalf("inspection returned %v", err)
			}
		})
	}
	if _, err := decodeSavedPermissions([]byte(future)); err == nil {
		t.Fatal("resume accepted unknown rules version")
	}
}

func TestFXPermissionIdentityEncoding(t *testing.T) {
	const prefix = `{"schema_version":2,"next_generation":2,"rules":[{"id":1,"kind":"command","generation":1,"decision":"allow",`
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`"plain"`, true},
		{`{"encoding":"base64","data":"/w=="}`, true},
		{`{"data":"/w==","encoding":"base64"}`, false},
		{`{"encoding":"base64","data":"YQ=="}`, false},
		{`{"encoding":"base64","data":"/w==","extra":1}`, false},
		{`{"encoding":"base64","data":"/w==\n"}`, false},
		{`{"Encoding":"base64","Data":"/w=="}`, false},
		{`{"encoding":"base64","data":"/x=="}`, false},
	} {
		for _, pair := range []string{`"canonical":` + tc.raw + `,"display_identity":"label"`, `"canonical":"identity","display_identity":` + tc.raw} {
			_, err := decodeSavedPermissions([]byte(prefix + pair + `}]}`))
			if (err == nil) != tc.valid {
				t.Errorf("%s: %v", pair, err)
			}
		}
	}
}

func TestNativePermissionIdentityCompatibility(t *testing.T) {
	var identity permissionBytes
	requireOK(t, json.Unmarshal([]byte(`{"data":"/w==","encoding":"base64"}`), &identity))
	if identity != "\xff" {
		t.Fatal("lost original binary identity")
	}
	raw, err := json.Marshal(identity)
	requireOK(t, err)
	if string(raw) != `{"encoding":"base64","data":"/w=="}` {
		t.Fatalf("unexpected encoding %s", raw)
	}
}
