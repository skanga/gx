package replay

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"gx/internal/debugtrace"
)

const Usage = "gx replay <tape> [--frames] [--json] [--golden <path>] [--frames-dir <path>]"
const Help = "gx replay\n\nReplay a recorded terminal session\n\nUsage:\n  " + Usage + `

Options:
  --frames             Render each captured frame
  --golden <path>      Write the final rendered grid to a file
  --frames-dir <path>  Write rendered frames to a directory
  --json               Emit machine-readable JSON instead of text`

type options struct {
	path, golden, dir               string
	frames, json, hasGolden, hasDir bool
}

type problem struct{ code, message string }

func (p problem) Error() string { return "gx replay: " + p.message }

func parse(args []string) (options, error) {
	var o options
	var first error
	literal, havePath := false, false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if !literal && arg == "--" {
			literal = true
			continue
		}
		if literal || !strings.HasPrefix(arg, "-") || arg == "-" {
			if havePath && first == nil {
				first = problem{"TooManyArgs", "too many positional arguments"}
			}
			havePath = true
			o.path = arg
			continue
		}
		name, value, assigned := strings.Cut(arg, "=")
		switch {
		case arg == "--frames":
			o.frames = true
		case arg == "--json":
			o.json = true
		case name == "--golden" || name == "--frames-dir":
			if !assigned && i+1 < len(args) {
				i++
				value = args[i]
			} else if !assigned {
				code := "MissingGoldenPath"
				if name == "--frames-dir" {
					code = "MissingFramesDirPath"
				}
				if first == nil {
					first = problem{code, name + " requires a path"}
				}
			}
			if name == "--golden" {
				o.golden, o.hasGolden = value, true
			} else {
				o.dir, o.hasDir = value, true
			}
		default:
			if first == nil {
				first = problem{"UnknownFlag", "unknown flag"}
			}
		}
	}
	if !havePath && first == nil {
		first = problem{"MissingTapePath", "missing tape path\nusage: " + Usage}
	}
	return o, first
}

type header struct {
	Cols    int    `json:"cols"`
	Rows    int    `json:"rows"`
	Epoch   int64  `json:"epoch_ms"`
	Version string `json:"version"`
}
type totals struct {
	Count   int `json:"frame_count"`
	Resizes int `json:"resize_count"`
	Bytes   int `json:"stdout_bytes"`
}
type frame struct {
	Delta  int32  `json:"delta_ms"`
	Kind   string `json:"kind"`
	Length int    `json:"len"`
}

func fileCode(err error) string {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "FileNotFound"
	case errors.Is(err, os.ErrPermission):
		return "AccessDenied"
	case errors.Is(err, syscall.ENOTDIR):
		return "NotDir"
	case errors.Is(err, syscall.EISDIR):
		return "IsDir"
	case errors.Is(err, syscall.ENOSPC):
		return "NoSpaceLeft"
	case errors.Is(err, syscall.EROFS):
		return "ReadOnlyFileSystem"
	}
	return err.Error()
}
func failure(op string, err error) error {
	code := fileCode(err)
	return problem{code, op + ": " + code}
}

func readTape(path string) (header, []byte, error) {
	var h header
	f, err := os.Open(path)
	if err != nil {
		return h, nil, failure("cannot open "+path, err)
	}
	defer f.Close()
	const limit = 64 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return h, nil, problem{"ReadFailed", "read failed: ReadFailed"}
	}
	if len(data) >= limit {
		return h, nil, problem{"StreamTooLong", "read failed: StreamTooLong"}
	}
	code := ""
	switch {
	case len(data) < 18:
		code = "TapeTooShort"
	case string(data[:5]) != "FXTP\x01":
		code = "BadTapeMagic"
	case 18+int(data[17]) > len(data):
		code = "TruncatedVersion"
	}
	if code != "" {
		return h, nil, problem{code, "bad tape: " + code}
	}
	h.Cols = int(binary.LittleEndian.Uint16(data[5:]))
	h.Rows = int(binary.LittleEndian.Uint16(data[7:]))
	h.Epoch = int64(binary.LittleEndian.Uint64(data[9:]))
	end := 18 + int(data[17])
	h.Version = string(data[18:end])
	return h, data[end:], nil
}

func next(data []byte) (frame, []byte, bool) {
	if len(data) < 9 {
		return frame{}, nil, false
	}
	n := binary.LittleEndian.Uint32(data[5:])
	if uint64(n) > uint64(len(data)-9) {
		return frame{}, nil, false
	}
	names := [...]string{"unknown", "stdout", "stdin", "resize", "sigint", "marker"}
	kind := "unknown"
	if int(data[4]) < len(names) {
		kind = names[data[4]]
	}
	return frame{int32(binary.LittleEndian.Uint32(data)), kind, int(n)}, data[9 : 9+int(n)], true
}

// Run returns the CLI exit status. The tape's stdout is interpreted by the
// grid. Only snapshots and metadata are sent to the supplied writers.
func Run(args []string, out, stderr io.Writer) int {
	o, err := parse(args)
	status := 2
	if err == nil {
		err = run(o, out, stderr)
		status = 1
	}
	if err == nil {
		return 0
	}
	var p problem
	if !errors.As(err, &p) {
		fmt.Fprintln(stderr, "gx:", err)
		return status
	}
	if o.json {
		encoder := json.NewEncoder(out)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(struct {
			Kind    string `json:"kind"`
			Message string `json:"error"`
			Code    string `json:"code"`
		}{"replay", p.Error(), p.code})
	} else {
		fmt.Fprintln(stderr, p.Error())
	}
	return status
}

func run(o options, out, stderr io.Writer) error {
	trace := debugtrace.Open("", nil)
	defer trace.Close()
	trace.Line("render", "replay_start json=%t frames=%t golden=%t frames_dir=%t", o.json, o.frames, o.hasGolden, o.hasDir)
	h, data, err := readTape(o.path)
	if err != nil {
		return err
	}
	trace.Line("render", "replay_header cols=%d rows=%d version_bytes=%d", h.Cols, h.Rows, len(h.Version))
	var g grid
	if err := g.resize(h.Cols, h.Rows); err != nil {
		return err
	}
	if o.hasDir {
		if o.dir == "" {
			return problem{"BadPathName", "cannot prepare frames dir : BadPathName"}
		}
		if err := os.MkdirAll(filepath.Join(o.dir, "frames"), 0700); err != nil {
			return failure("cannot prepare frames dir "+o.dir, err)
		}
	}
	var count totals
	var markers []string
	var elapsed int64
	rest := data
	for len(rest) > 0 {
		f, payload, ok := next(rest)
		if !ok {
			break
		}
		rest = rest[9+f.Length:]
		count.Count++
		elapsed += int64(f.Delta)
		switch f.Kind {
		case "stdout":
			if err := g.feed(payload, true); err != nil {
				return err
			}
			count.Bytes += len(payload)
		case "resize":
			if len(payload) >= 4 {
				if err := g.resize(int(binary.LittleEndian.Uint16(payload)), int(binary.LittleEndian.Uint16(payload[2:]))); err != nil {
					return err
				}
				count.Resizes++
			}
		case "marker":
			if o.hasDir {
				markers = append(markers, string(payload))
			}
		}
		if o.hasDir || o.frames && f.Kind != "marker" {
			snapshot := g.snapshot()
			if o.frames && f.Kind != "marker" {
				if _, err := fmt.Fprintf(out, "\n--- frame %d (%s, +%dms) ---\n%s", count.Count, f.Kind, f.Delta, snapshot); err != nil {
					return err
				}
			}
			if o.hasDir {
				err := writeFrame(o.dir, count.Count, elapsed, f, &g, snapshot, markers)
				if err != nil {
					return failure("cannot write frame artifacts to "+o.dir, err)
				}
			}
		}
	}
	trace.Line("frame_diff", "replay_complete frames=%d resizes=%d stdout_bytes=%d", count.Count, count.Resizes, count.Bytes)
	if o.json {
		if err := writeSummary(out, h, data[:len(data)-len(rest)], count); err != nil {
			return err
		}
	}
	if len(rest) > 0 {
		fmt.Fprintln(stderr, "gx replay: ignored incomplete final tape frame")
	}
	if o.hasDir {
		manifest := struct {
			header
			totals
			Dir string `json:"frames_dir"`
		}{h, count, "frames"}
		if err := writeJSON(filepath.Join(o.dir, "manifest.json"), manifest); err != nil {
			return failure("cannot write frames manifest to "+o.dir, err)
		}
	}
	if o.hasGolden {
		if err := os.WriteFile(o.golden, []byte(g.snapshot()), 0600); err != nil {
			return failure("cannot write "+o.golden, err)
		}
	} else if !o.frames && !o.json {
		_, err = io.WriteString(out, g.snapshot())
	}
	return err
}

// Scan the validated frame headers again so even a tape of empty frames
// needs no in-memory array of frame metadata.
func writeSummary(out io.Writer, h header, data []byte, count totals) error {
	w := bufio.NewWriter(out)
	var start bytes.Buffer
	encoder := json.NewEncoder(&start)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(h); err != nil {
		return err
	}
	w.Write(bytes.TrimSuffix(start.Bytes(), []byte("}\n")))
	w.WriteString(",\"frames\":[")
	for i := 0; len(data) > 0; i++ {
		f, _, _ := next(data)
		data = data[9+f.Length:]
		if i > 0 {
			w.WriteByte(',')
		}
		fmt.Fprintf(w, "{\"delta_ms\":%d,\"kind\":%q,\"len\":%d}", f.Delta, f.Kind, f.Length)
	}
	end, err := json.Marshal(count)
	if err != nil {
		return err
	}
	w.WriteString("],")
	w.Write(end[1:])
	w.WriteByte('\n')
	return w.Flush()
}

func writeJSON(path string, v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return err
	}
	return os.WriteFile(path, b.Bytes(), 0600)
}

func writeFrame(dir string, index int, elapsed int64, f frame, g *grid, snapshot string, markers []string) error {
	stem := filepath.Join(dir, "frames", fmt.Sprintf("%04d", index))
	visible := []string{}
	for _, m := range markers {
		if m != "" && strings.Contains(snapshot, m) {
			visible = append(visible, m)
		}
	}
	lines := strings.Split(strings.TrimSuffix(snapshot, "\n"), "\n")
	type footer struct {
		Top    int `json:"top_divider"`
		Input  int `json:"input"`
		Bottom int `json:"bottom_divider"`
	}
	footers := []footer{}
	divider := func(s string) bool {
		return strings.Contains(s, "──") || strings.Contains(s, "━━") || strings.Contains(s, "══")
	}
	for i := 1; i+1 < len(lines); i++ {
		line := strings.TrimRight(lines[i][1:len(lines[i])-1], " ")
		input := strings.HasPrefix(line, "❯") || strings.HasPrefix(line, ">") || strings.HasPrefix(line, "[") && (strings.Contains(line, "] ❯") || strings.Contains(line, "] >"))
		if input && divider(lines[i-1]) && divider(lines[i+1]) {
			footers = append(footers, footer{i, i + 1, i + 2})
		}
	}
	type dimensions struct {
		Cols int `json:"cols"`
		Rows int `json:"rows"`
	}
	type position struct {
		Row     int  `json:"row"`
		Col     int  `json:"col"`
		Visible bool `json:"visible"`
	}
	meta := struct {
		Index   int        `json:"index"`
		Delta   int32      `json:"delta_ms"`
		Elapsed int64      `json:"elapsed_ms"`
		Kind    string     `json:"kind"`
		Length  int        `json:"payload_len"`
		Size    dimensions `json:"size"`
		Cursor  position   `json:"cursor"`
		Footers []footer   `json:"footer_candidates"`
		Markers []string   `json:"visible_markers"`
	}{index, f.Delta, elapsed, f.Kind, f.Length, dimensions{g.cols, g.rows}, position{g.row + 1, g.col + 1, g.visible}, footers, visible}
	if err := writeJSON(stem+".json", meta); err != nil {
		return err
	}
	return os.WriteFile(stem+".grid.txt", []byte(snapshot), 0600)
}
