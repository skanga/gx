//go:build unix

package slack

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/filelock"
	"gx/internal/testutil"
)

const fixture = `{"version":1,"bridge_origin":"https://fx.sh","client_id":"123.456","app_id":"A1","team_id":"T1","bot_user_id":"W1","bot_id":"B1","installed_by":"U2","scope":"app_mentions:read","access_token":"private-access","refresh_token":"private-refresh","expires_at_ms":1700000000000,"refresh_expires_at_ms":1702592000000}`

func TestStatus(t *testing.T) {
	home := testutil.Workspace(t)
	if err := os.Chmod(home, 0700); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "slack")
	path := filepath.Join(dir, "installation.json")
	var output bytes.Buffer
	if err := Status(home, &output, true); err != nil || !strings.Contains(output.String(), `"installed":false`) {
		t.Fatal(output.String(), err)
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(fixture), 0600); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := Status(home, &output, true); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(output.Bytes(), &fields); err != nil || len(fields) != 7 || fields["team_id"] != "T1" || fields["installed"] != true || strings.Contains(output.String(), "private-") {
		t.Fatal(output.String(), err)
	}
	if err := os.Link(path, path+".link"); err != nil {
		t.Fatal(err)
	}
	output.Reset()
	if err := Status(home, &output, true); err == nil || output.Len() != 0 {
		t.Fatal("hard-linked credentials accepted", err)
	}
	if err := os.Remove(path + ".link"); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if err := Status(home, &output, false); err == nil || output.Len() != 0 {
		t.Fatal("non-private credentials accepted", err)
	}
}

func TestInvalidInstallation(t *testing.T) {
	for _, raw := range []string{
		strings.Replace(fixture, `"private-access"`, `[120]`, 1),
		strings.Replace(fixture, `"T1"`, `"T_1"`, 1),
		strings.Replace(fixture, `"private-refresh"`, `null`, 1),
		strings.Replace(fixture, `"version":1`, `"version":1,"version":1`, 1),
		strings.Replace(fixture, `"version":1`, `"version":null`, 1),
		fixture + " {}",
	} {
		if _, err := decode([]byte(raw)); err != invalidRecord {
			t.Fatal("expected invalid record", err)
		}
	}
}

func TestStatusDuringInstallation(t *testing.T) {
	home := testutil.Workspace(t)
	writer, err := filelock.TryForPath(filepath.Join(home, "slack", "installation.json"))
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	var out bytes.Buffer
	if err := Status(home, &out, true); err == nil || err.Error() != "lock busy" || out.Len() != 0 {
		t.Fatalf("status during install: output %q, error %v", out.String(), err)
	}
}
