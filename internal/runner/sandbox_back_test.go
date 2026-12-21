package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func backPut(t *testing.T, dir, name, text string) {
	t.Helper()
	dest := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dest, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestBackTransferRespectsCheckoutEdits(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the sandbox collector uses GNU find and tar")
	}
	ctx := context.Background()
	root, remote := t.TempDir(), t.TempDir()
	for _, repo := range []string{root, remote} {
		if b, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
		for name, data := range map[string]string{".gitignore": "outputs/\ncache\n", "test.go": "old", "edited": "old", "deleted": "old", "outputs/log": "initial", "outputs/changed": "initial"} {
			backPut(t, repo, name, data)
		}
	}
	const id = "0123456789abcdef"
	const stamp = "fx-stamp-" + id
	// The oldest stopped command starts the ordinary-file window. The first
	// completed command whose download failed supplies the output baseline.
	const interrupted = "0000000000000002"
	const completed = "0000000000000003"
	const damaged = "0000000000000004"
	for _, run := range []string{id, interrupted, completed, damaged} {
		backPut(t, remote, ".git/fx-stamp-"+run, "")
	}
	backPut(t, remote, ".git/fx-bring-back", "outputs\x00")
	backPut(t, remote, ".git/fx-pushed", "test.go\x00edited\x00deleted\x00")
	time.Sleep(60 * time.Millisecond)
	baseline, err := backBaseline(ctx, root, []string{"outputs"})
	if err != nil {
		t.Fatal(err)
	}
	for name, data := range map[string]string{"test.go": "fixed", "edited": "remote", "deleted": "remote", "created": "new", "outputs/log": "remote log", "outputs/changed": "remote conflict", "cache": "ignore"} {
		backPut(t, remote, name, data)
	}
	backPut(t, root, "edited", "local")
	backPut(t, root, "outputs/changed", "local update")
	if err := os.Remove(filepath.Join(root, "deleted")); err != nil {
		t.Fatal(err)
	}
	tracked := map[string]syncRecord{}
	for _, name := range []string{"test.go", "edited", "deleted"} {
		tracked[name] = syncRecord{Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("old")))}
	}
	state, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	client := persistentSandbox{team: "t", dir: state}
	raw, err := json.Marshal(map[string]any{"generation": "gen", "files": tracked})
	if err != nil {
		t.Fatal(err)
	}
	backPut(t, state.Name(), "manifest.json", string(raw))
	if err := client.savePendingBack("0000000000000001", 1, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.savePendingBack(interrupted, 2, nil); err != nil {
		t.Fatal(err)
	}
	if err := client.savePendingBack(completed, 3, baseline); err != nil {
		t.Fatal(err)
	}
	// A missing start time must not cause this record to win the baseline
	// selection with a fabricated start time of zero.
	backPut(t, state.Name(), "pending/"+damaged, `{"stamp":"fx-stamp-`+damaged+`","baseline":[]}`)
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.RequestURI() != "/v2/sandboxes/sessions/s/cmd?teamId=t" {
			t.Fatal(r.URL)
		}
		var body struct {
			Command, Cwd string
			Args         []string
			Wait, Logs   bool
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			return nil, err
		}
		if body.Command != "bash" || body.Cwd != root || !body.Wait || !body.Logs {
			t.Fatal("invalid collector request")
		}
		cmd := exec.CommandContext(ctx, body.Command, body.Args...)
		cmd.Dir = remote
		var out, log bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &log
		if err := cmd.Run(); err != nil {
			t.Fatalf("collector: %s: %v", log.String(), err)
		}
		var events bytes.Buffer
		e := json.NewEncoder(&events)
		for _, s := range []struct {
			name string
			b    *bytes.Buffer
		}{{"stdout", &out}, {"stderr", &log}} {
			for s.b.Len() > 0 {
				e.Encode(map[string]string{"stream": s.name, "data": string(s.b.Next(17))})
			}
		}
		events.WriteString(`{"command":{"id":"return","exitCode":0}}`)
		return &http.Response{StatusCode: 200, Body: io.NopCloser(&events)}, nil
	})
	rep, err := client.returnWorkspace(ctx, sandboxSession{ID: "s"}, root, id, []string{"outputs"}, map[string]backFile{})
	if err != nil || rep.Written != 3 || rep.Kept != 3 {
		t.Fatalf("report=%+v err=%v", rep, err)
	}
	m, err := client.readBackManifest()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(m.spent, ",") != strings.Join([]string{stamp, "fx-stamp-" + interrupted, "fx-stamp-" + completed}, ",") {
		t.Fatal(m.spent)
	}
	if pending, err := client.pendingBackRuns(); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	if _, err := os.Stat(filepath.Join(state.Name(), "pending", damaged)); err != nil {
		t.Fatalf("invalid record should be left alone: %v", err)
	}
	for name, want := range map[string]string{"test.go": "fixed", "created": "new", "outputs/log": "remote log", "edited": "local", "outputs/changed": "local update"} {
		b, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(b) != want {
			t.Fatalf("%s=%q: %v", name, b, err)
		}
	}
	for _, name := range []string{"deleted", "cache"} {
		if _, err := os.Stat(filepath.Join(root, name)); !os.IsNotExist(err) {
			t.Fatal(name, err)
		}
	}
	if m.brought.order.Len() != 2 || m.files["test.go"].Hash != fmt.Sprintf("%x", sha256.Sum256([]byte("fixed"))) {
		t.Fatal("incorrect returned records")
	}
}

func TestBackArchivePathsAndDuplicates(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(root, "linked")); err != nil {
			t.Fatal(err)
		}
	}
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	tw := tar.NewWriter(z)
	add := func(name, text string, kind byte) {
		h := &tar.Header{Name: name, Mode: 0755, Typeflag: kind, Size: int64(len(text))}
		if kind == tar.TypeSymlink {
			h.Linkname = outside
		}
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, text); err != nil {
			t.Fatal(err)
		}
	}
	add("../escape", "x", tar.TypeReg)
	add(".g\u200cit/config", "x", tar.TypeReg)
	add("sub/.gıt/config", "x", tar.TypeReg)
	add("sym", "", tar.TypeSymlink)
	if runtime.GOOS != "windows" {
		add("linked/file", "x", tar.TypeReg)
	}
	add("./tool", "first", tar.TypeReg)
	add("tool", "second", tar.TypeReg)
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := z.Close(); err != nil {
		t.Fatal(err)
	}
	rep, err := (backArchive{root: root, brought: &broughtHistory{}}).apply(context.Background(), &b)
	if err != nil || rep.Written != 1 || rep.Kind != 1 || rep.Git != 2 || rep.Path != 1 || runtime.GOOS != "windows" && rep.Folder != 1 {
		t.Fatal(rep, err)
	}
	raw, err := os.ReadFile(filepath.Join(root, "tool"))
	if err != nil || string(raw) != "first" {
		t.Fatal(string(raw), err)
	}
	got, _ := os.ReadDir(outside)
	if len(got) != 0 {
		t.Fatal("link parent followed")
	}
	info, err := os.Stat(filepath.Join(root, "tool"))
	if err != nil || runtime.GOOS != "windows" && info.Mode()&0111 == 0 {
		t.Fatal("executable bit was lost")
	}
}

func TestBackNotesAndStampInputs(t *testing.T) {
	const id = "0123456789abcdef"
	if _, err := backArgs(id, nil, []string{"../../file"}); err == nil {
		t.Fatal("accepted invalid spent stamp")
	}
	notes := parseBackNotes("gone ../bad\ndeferred dir/a\\nb\ncovered bad\ndropped 3\nlinked -1")
	if len(notes.Gone) != 0 || strings.Join(notes.Deferred, "") != "dir/a\nb" || len(notes.Covered) != 0 || notes.Dropped != 3 || notes.Linked != 0 {
		t.Fatal(notes)
	}
}

func TestBackJournalRecovery(t *testing.T) {
	state, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	s := persistentSandbox{dir: state}
	backPut(t, state.Name(), "manifest.json", `{"generation":"gen","extra":3}`)
	size, mtime := int64(3), int64(55)
	line, err := json.Marshal(backJournalEntry{"b", "new", &size, &mtime, strings.Repeat("1", 64)})
	if err != nil {
		t.Fatal(err)
	}
	backPut(t, state.Name(), backJournalName, string(line)+"\n{\"k\":")
	if aside, err := s.foldBackJournal(); err != nil || aside {
		t.Fatal(err)
	}
	m, err := s.readBackManifest()
	if err != nil || m.brought.lookup("new").Mtime != mtime || string(m.fields["extra"]) != "3" {
		t.Fatal(m, err)
	}
	if _, err := os.Stat(filepath.Join(state.Name(), backJournalName)); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	backPut(t, state.Name(), backJournalName, "bad\n")
	if aside, err := s.foldBackJournal(); err != nil || !aside {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(state.Name(), backJournalName+".damaged")); err != nil || string(b) != "bad\n" {
		t.Fatal(err)
	}
}

func TestBackReportDeferredFiles(t *testing.T) {
	notes := parseBackNotes("deferred ./late\ndeferred ../escape\ndeferred .git/info\ndeferred broken\\q")
	if notes.invalid.Path != 2 || notes.invalid.Git != 1 || strings.Join(notes.Deferred, ",") != "late" {
		t.Fatalf("unexpected deferred files: %+v", notes)
	}
	report := backReport{Overflow: []string{"late"}, Kept: 1}
	names := []string{"late"}
	for i := 0; i < 10002; i++ {
		names = append(names, fmt.Sprintf("output-%d", i))
	}
	pending := report.pendingNames(names)
	if len(pending) != 10000 || pending[0] != "late" || pending[9999] != "output-9998" || report.Untracked != 3 {
		t.Fatalf("unexpected pending count %d or untracked count %d", len(pending), report.Untracked)
	}
	for _, isolated := range []bool{false, true} {
		var out bytes.Buffer
		report.writeNotes(&out, isolated)
		if !strings.Contains(out.String(), "10000 files not brought back") ||
			!strings.Contains(out.String(), "3 files not brought back: too many") ||
			!strings.Contains(out.String(), "kept your version of 1 file") ||
			strings.Contains(out.String(), "the next run brings them back") == isolated ||
			strings.Contains(out.String(), "the isolated sandbox is discarded") != isolated {
			t.Fatal(out.String())
		}
	}
}

func TestBroughtHistoryAfterJournalReplay(t *testing.T) {
	state, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	s := persistentSandbox{dir: state}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("original")))
	rec := syncRecord{Size: 8, Mtime: 7, Hash: hash}
	encoded, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	// Use the existing on-disk format. The two oldest names sort after the
	// numbered paths, and every timestamp is identical.
	var manifest strings.Builder
	fmt.Fprintf(&manifest, `{"generation":"gen","brought":{"refreshed":%s,"evicted":%s`, encoded, encoded)
	for i := 2; i < maxBroughtRecords; i++ {
		fmt.Fprintf(&manifest, `,"file-%d":%s`, i, encoded)
	}
	manifest.WriteString("}}")
	backPut(t, state.Name(), "manifest.json", manifest.String())
	var journal bytes.Buffer
	for _, name := range []string{"refreshed", "new"} {
		if err := json.NewEncoder(&journal).Encode(backJournalEntry{"b", name, &rec.Size, &rec.Mtime, hash}); err != nil {
			t.Fatal(err)
		}
	}
	backPut(t, state.Name(), backJournalName, journal.String())
	if aside, err := s.foldBackJournal(); err != nil || aside {
		t.Fatalf("fold: set aside=%v, err=%v", aside, err)
	}
	m, err := s.readBackManifest()
	if err != nil {
		t.Fatal(err)
	}
	if m.brought.order.Len() != maxBroughtRecords || m.brought.lookup("evicted").Hash != "" || m.brought.lookup("new") != rec {
		t.Fatal("restored history did not retain the expected files")
	}
	root := t.TempDir()
	a := backArchive{root: root, brought: m.brought}
	var report backReport
	for _, name := range []string{"refreshed", "evicted"} {
		backPut(t, root, name, "original")
		h := tar.Header{Name: name, Size: 7, Mode: 0600}
		if err := a.applyFile(context.Background(), name, &h, strings.NewReader("updated"), &report); err != nil {
			t.Fatal(err)
		}
	}
	for name, want := range map[string]string{"refreshed": "updated", "evicted": "original"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil || string(data) != want {
			t.Fatalf("%s: got %q, want %q, err=%v", name, data, want, err)
		}
	}
	if report.Written != 1 || report.Kept != 1 {
		t.Fatal(report)
	}
	a.brought.returned("another", rec)
	if a.brought.lookup("file-2").Hash != "" || a.brought.lookup("file-10").Hash == "" {
		t.Fatal("manifest save reordered the next eviction")
	}
}

func TestManifestRecordLimitCountsRepeatedMembers(t *testing.T) {
	field := `"repeated":{"size":1,"mtime_ns":2,"sha256":"` + strings.Repeat("1", 64) + `"}`
	atLimit := "{" + strings.Repeat(field+",", 99999) + field
	if !validManifestRecords(json.RawMessage(atLimit + "}")) {
		t.Fatal("refused a manifest at the 100,000 member limit")
	}
	if validManifestRecords(json.RawMessage(atLimit + "," + field + "}")) {
		t.Fatal("accepted a manifest with 100,001 members")
	}
}

func TestPendingBackRunSelection(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	s := persistentSandbox{dir: dir}
	put := func(id int, fields string) {
		name := fmt.Sprintf("%016x", id)
		backPut(t, dir.Name(), "pending/"+name, `{"stamp":"fx-stamp-`+name+`",`+fields+`}`)
	}
	put(1, `"started_ms":8,"baseline":[]`)
	put(2, `"started_ms":-3`)
	put(3, `"started_ms":4,"baseline":[{"rel":"out/result","mtime_ns":-1,"size":0}]`)
	for i, fields := range []string{
		`"baseline":[]`, `"started_ms":null`, `"STARTED_MS":0`, `"started_ms":0,"baseline":{}`,
		`"started_ms":0,"baseline":[{"rel":"out","mtime_ns":0}]`,
		`"started_ms":0,"baseline":[{"rel":"out","size":0}]`,
		`"started_ms":0,"baseline":[{"rel":"out","size":-1,"mtime_ns":0}]`,
		`"started_ms":0,"baseline":[{"rel":"","size":0,"mtime_ns":0}]`,
		`"started_ms":0,"baseline":[{"rel":"` + strings.Repeat("x", 1025) + `","size":0,"mtime_ns":0}]`,
	} {
		put(i+4, fields)
	}
	runs, err := s.pendingBackRuns()
	if err != nil || len(runs) != 3 {
		t.Fatalf("runs=%v err=%v", runs, err)
	}
	if runs[0].Started != -3 || runs[0].Baseline != nil || runs[1].Started != 4 || len(runs[1].Baseline) != 1 ||
		runs[1].Baseline[0] != (backFile{"out/result", 0, -1}) || runs[2].Started != 8 || runs[2].Baseline == nil {
		t.Fatalf("unexpected recovery order or baseline: %#v", runs)
	}
	put(4, `"started_ms":0,"other":"`+strings.Repeat("x", 4<<20)+`"`)
	if _, err := s.pendingBackRuns(); err == nil {
		t.Fatal("accepted pending record over 4 MiB")
	}
}
