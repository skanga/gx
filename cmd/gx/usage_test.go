package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestUnsignedUsageAndArguments(t *testing.T) {
	root := filepath.Join(t.TempDir(), "profile")
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, tc := range []struct {
		args         []string
		period, code string
	}{
		{[]string{"--json"}, "month", ""},
		{[]string{"--period=7d", "--json"}, "7d", ""},
		{[]string{"--period", "bad", "--json"}, "", "InvalidUsageArgs"},
	} {
		var out bytes.Buffer
		err := usageCommand(context.Background(), root, "", tc.args, &out)
		if !errors.Is(err, errReported) {
			t.Fatal(err)
		}
		var r struct {
			Kind, Period, Status, Reason, Code string
			Schema                             int `json:"schema_version"`
		}
		if err := json.Unmarshal(out.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		if r.Kind != "usage" || r.Period != tc.period || r.Code != tc.code {
			t.Fatal(r)
		}
		if r.Code == "" && (r.Schema != 2 || r.Status != "unavailable" || r.Reason != "no_gateway_sign_in") {
			t.Fatal(r)
		}
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsigned command created profile", err)
	}
}
