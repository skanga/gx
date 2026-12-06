package workspace

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	readSnapshotLimit = 10 << 20
	readLineLimit     = 400
	readLineBytes     = 2000
	readDisplayBytes  = 256 << 10
)

type readRange struct{ start, count int }

func parseRead(args string) (string, readRange, error) {
	var fields map[string]json.RawMessage
	r := readRange{1, readLineLimit}
	if err := json.Unmarshal([]byte(args), &fields); err != nil {
		return "", r, err
	}
	var path string
	if err := json.Unmarshal(fields["path"], &path); err != nil {
		return "", r, fmt.Errorf("read_file requires string field %q", "path")
	}
	path = strings.Trim(path, " \t\r\n")
	if path == "" {
		return "", r, fmt.Errorf("read_file field %q must not be empty", "path")
	}
	for k, v := range fields {
		switch k {
		case "path":
			continue
		case "start_line", "line_count":
			var n *int
			if err := json.Unmarshal(v, &n); err != nil || n == nil || *n < 0 {
				return "", r, fmt.Errorf("read_file field %q must be a positive integer", k)
			}
			if *n > 0 {
				if k == "start_line" {
					r.start = *n
				} else {
					r.count = min(*n, readLineLimit)
				}
			}
		default:
			return "", r, fmt.Errorf("unknown argument %q for read_file", k)
		}
	}
	return path, r, nil
}

func (a *Action) readLines(r io.Reader, size int64, path string) (string, error) {
	data, err := io.ReadAll(io.LimitReader(r, min(size, readSnapshotLimit)))
	if err != nil {
		return "", err
	}
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return fmt.Sprintf("<path>%s</path>\n<content>binary or non-utf8 file omitted (%d bytes)</content>", path, size), nil
	}
	snapshotComplete := int64(len(data)) == size
	start, count := a.lines.start, a.lines.count
	var lines [][]byte
	total := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		total++
	}
	var used, width int
	clipped := false
	for number := 1; len(data) > 0 && len(lines) < count; number++ {
		var line []byte
		line, data, _ = bytes.Cut(data, []byte{'\n'})
		if number < start {
			continue
		}
		digits := len(strconv.Itoa(number))
		length := min(len(line), readLineBytes)
		const suffix = "... (line truncated)"
		truncated := length < len(line)
		if truncated {
			for length > 0 && !utf8.RuneStart(line[length]) {
				length--
			}
		}
		// Crossing from e.g. line 9 to 10 adds one padding byte to each earlier row.
		needed := used + len(lines)*(digits-width) + digits + 2 + length
		if truncated {
			needed += len(suffix)
		}
		if needed > readDisplayBytes {
			break
		}
		if truncated {
			line = append(bytes.Clone(line[:length]), suffix...)
			clipped = true
		}
		lines = append(lines, line)
		width, used = digits, needed
	}
	a.FullFileView = snapshotComplete && !clipped && start == 1 && len(lines) == total
	var b strings.Builder
	fmt.Fprintf(&b, "<path>%s</path>\n<content>\n", path)
	for i, line := range lines {
		fmt.Fprintf(&b, "%-*d\t", width, start+i)
		b.Write(line)
		b.WriteByte('\n')
	}
	if len(lines) == 0 && total > 0 && start > total {
		fmt.Fprintf(&b, "... [start_line %d is beyond end of file; total lines %d]\n", start, total)
	}
	if !a.FullFileView && len(lines) > 0 {
		if snapshotComplete {
			fmt.Fprintf(&b, "... [showing %d of %d lines; use start_line/line_count to read more.]\n", len(lines), total)
		} else {
			fmt.Fprintf(&b, "... [showing %d of at least %d lines; file snapshot was capped before EOF.]\n", len(lines), total)
		}
	}
	b.WriteString("</content>")
	return b.String(), nil
}
