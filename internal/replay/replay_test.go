package replay

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type tapeFrame struct {
	kind byte
	data string
}

func testTape(t *testing.T, frames []tapeFrame, tail []byte) string {
	t.Helper()
	tape := []byte("FXTP\x01")
	tape = binary.LittleEndian.AppendUint16(tape, 8)
	tape = binary.LittleEndian.AppendUint16(tape, 3)
	tape = binary.LittleEndian.AppendUint64(tape, 777)
	tape = append(tape, 3, 'd', 'e', 'v')
	for i, f := range frames {
		tape = binary.LittleEndian.AppendUint32(tape, uint32(i))
		tape = append(tape, f.kind)
		tape = binary.LittleEndian.AppendUint32(tape, uint32(len(f.data)))
		tape = append(tape, f.data...)
	}
	path := filepath.Join(t.TempDir(), "test.fxtape")
	if err := os.WriteFile(path, append(tape, tail...), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestReplayFrames(t *testing.T) {
	path := testTape(t, []tapeFrame{{1, "──\r\n> hi\r\n──"}, {5, "hi"}, {2, "hidden"}, {3, "\x07\x00\x03\x00"}, {99, "unknown"}}, nil)
	dir := t.TempDir()
	golden := filepath.Join(dir, "final")
	var out, stderr bytes.Buffer
	if status := Run([]string{"--json", path, "--frames", "--frames-dir=" + dir, "--golden", golden}, &out, &stderr); status != 0 || stderr.Len() != 0 {
		t.Fatal(status, stderr.String())
	}
	if strings.Contains(out.String(), "--- frame 2") || strings.Contains(out.String(), "hidden") || !strings.Contains(out.String(), "--- frame 5 (unknown, +4ms) ---") {
		t.Fatal(out.String())
	}
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if got := string(read(golden)); got != "|──     |\n|> hi   |\n|──     |\n" {
		t.Fatal(got)
	}
	var meta struct {
		Cursor struct {
			Row, Col int
			Visible  bool
		}
		Visible []string              `json:"visible_markers"`
		Footers []struct{ Input int } `json:"footer_candidates"`
	}
	if err := json.Unmarshal(read(filepath.Join(dir, "frames", "0002.json")), &meta); err != nil || meta.Cursor.Row != 3 || meta.Cursor.Col != 3 || !meta.Cursor.Visible || len(meta.Visible) != 1 || meta.Visible[0] != "hi" || len(meta.Footers) != 1 || meta.Footers[0].Input != 2 {
		t.Fatal(meta, err)
	}
	var manifest struct {
		header
		totals
		Dir string `json:"frames_dir"`
	}
	if err := json.Unmarshal(read(filepath.Join(dir, "manifest.json")), &manifest); err != nil || manifest.Count != 5 || manifest.Resizes != 1 || manifest.Dir != "frames" || manifest.Version != "dev" {
		t.Fatal(manifest, err)
	}
}

func TestReplayTornFrames(t *testing.T) {
	for _, tail := range [][]byte{{0, 1}, {0, 0, 0, 0, 1, 4, 0, 0, 0, 'x'}} {
		path := testTape(t, []tapeFrame{{1, "ok"}}, tail)
		var out, stderr bytes.Buffer
		status := Run([]string{path, "--json"}, &out, &stderr)
		var summary struct {
			totals
			Frames []frame
		}
		if err := json.Unmarshal(out.Bytes(), &summary); err != nil || status != 0 || summary.Count != 1 || summary.Bytes != 2 || len(summary.Frames) != 1 || !strings.Contains(stderr.String(), "ignored incomplete final tape frame") {
			t.Fatal(summary, err, status, stderr.String())
		}
	}
}

func TestReplayErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "short")
	if err := os.WriteFile(path, []byte("short"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args   []string
		status int
		code   string
	}{
		{[]string{"--json"}, 2, "MissingTapePath"}, {[]string{path, path, "--json"}, 2, "TooManyArgs"},
		{[]string{"--oops", "--json"}, 2, "UnknownFlag"}, {[]string{"--json", "--golden"}, 2, "MissingGoldenPath"},
		{[]string{"--json", "--frames-dir"}, 2, "MissingFramesDirPath"},
		{[]string{dir, "--json"}, 1, "ReadFailed"},
		{[]string{path, "--json"}, 1, "TapeTooShort"}, {[]string{path + ".missing", "--json"}, 1, "FileNotFound"},
	} {
		var out, stderr bytes.Buffer
		status := Run(tc.args, &out, &stderr)
		var v struct{ Kind, Code string }
		if err := json.Unmarshal(out.Bytes(), &v); err != nil || v.Kind != "replay" || v.Code != tc.code || status != tc.status || stderr.Len() != 0 {
			t.Fatal(tc, status, out.String(), stderr.String())
		}
	}
}

func TestReplaySplitControlsAndWideGlyphs(t *testing.T) {
	var g grid
	if err := g.resize(6, 2); err != nil {
		t.Fatal(err)
	}
	feed := func(s string) {
		t.Helper()
		for i := 0; i < len(s); i++ {
			if err := g.feed([]byte{s[i]}, true); err != nil {
				t.Fatal(err)
			}
		}
	}
	feed("A界B\x1b[?1049hother\x1b[?1049l\x1b[2;1H\x1b[?2026h👩‍💻x")
	if got := g.snapshot(); got != "|A界B  |\n|      |\n" {
		t.Fatal(got)
	}
	feed("\x1b[?2026l\x1b[1;3H\x1b[X\x1b]0;title\x18!")
	if got := g.snapshot(); got != "|A !B  |\n|👩‍💻x   |\n" {
		t.Fatal(got)
	}
}

func TestReplayUnicodeDisplayUnits(t *testing.T) {
	for _, tc := range []struct {
		text  string
		width int
	}{
		{"☀︎", 1}, {"⌚︎", 2}, {"☀️", 2}, {"👍🏽", 2}, {"🇺🇸", 2}, {"#️⃣", 2}, {"👩‍💻", 2},
	} {
		var g grid
		if err := g.resize(8, 1); err != nil {
			t.Fatal(err)
		}
		for _, b := range []byte("A" + tc.text + "B") {
			if err := g.feed([]byte{b}, true); err != nil {
				t.Fatal(err)
			}
		}
		if got, want := g.snapshot(), "|A"+tc.text+"B"+strings.Repeat(" ", 6-tc.width)+"|\n"; got != want {
			t.Errorf("snapshot %q, want %q", got, want)
		}
	}
}

func TestReplayTraceContainsCounts(t *testing.T) {
	log := filepath.Join(t.TempDir(), "trace.log")
	t.Setenv("GX_TRACE_LOG", log)
	t.Setenv("GX_TRACE_SCOPES", "render,frame_diff")
	path := testTape(t, []tapeFrame{{1, "private output"}, {2, "private input"}}, nil)
	var out, stderr bytes.Buffer
	if status := Run([]string{path, "--json"}, &out, &stderr); status != 0 {
		t.Fatal(status, stderr.String())
	}
	data, err := os.ReadFile(log)
	if err != nil || !bytes.Contains(data, []byte("replay_header cols=8 rows=3")) || !bytes.Contains(data, []byte("replay_complete frames=2 resizes=0 stdout_bytes=14")) || bytes.Contains(data, []byte("private")) {
		t.Fatal(string(data), err)
	}
}
