package agent

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"
)

// Read only the requested range. Offsets refer to the original command
// bytes, including when a range cuts a rune or contains binary output.
func (r resultSelector) readReplay(ctx context.Context, f *os.File) (string, error) {
	if r.Query != "" {
		return r.queryReplay(ctx, f)
	}
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	size := uint64(info.Size())
	var start uint64
	if r.Start != nil {
		start = min(*r.Start-1, size)
	}
	count := uint64(8192)
	if r.Count != nil {
		count = min(*r.Count, 64<<10)
	}
	data := make([]byte, min(count, size-start))
	if _, err := io.ReadFull(io.NewSectionReader(f, int64(start), int64(len(data))), data); err != nil {
		return "", err
	}
	encoding := ""
	text := string(data)
	if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		text = base64.StdEncoding.EncodeToString(data)
		encoding = ` encoding="base64"`
	}
	return fmt.Sprintf("<tool_result handle=\"%s\" start_byte=\"%d\" end_byte=\"%d\" total_bytes=\"%d\"%s>\n%s\n</tool_result>", r.Handle, start+1, start+uint64(len(data)), size, encoding, text), nil
}

func (r resultSelector) queryReplay(ctx context.Context, f *os.File) (string, error) {
	query := strings.TrimSpace(r.Query)
	if query == "" {
		return "", errors.New("InvalidQuery")
	}
	needle := []byte(query)
	reader := bufio.NewReaderSize(f, 32<<10)
	var out strings.Builder
	encoded, _ := json.Marshal(query)
	fmt.Fprintf(&out, "<tool_result_query handle=\"%s\">\nquery: %s\n", r.Handle, encoded)
	var carry, lineText []byte
	line, matches := 1, 0
	matched, clipped := false, false
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		part, err := reader.ReadSlice('\n')
		if err != nil && err != io.EOF && err != bufio.ErrBufferFull {
			return "", err
		}
		part = bytes.TrimSuffix(part, []byte{'\n'})
		const displayLimit = 64 << 10
		if !clipped {
			n := min(len(part), displayLimit-len(lineText))
			lineText = append(lineText, part[:n]...)
			clipped = n < len(part)
		}
		if !matched {
			window := append(carry, part...)
			if at := bytes.Index(window, needle); at >= 0 {
				matched = true
				if clipped && !bytes.Contains(lineText, needle) {
					// A match can occur megabytes into one line. Keep its context.
					start := max(0, at-256)
					lineText = append(lineText[:0], window[start:min(len(window), start+displayLimit)]...)
				}
			}
			n := min(len(window), len(needle)-1)
			carry = append(window[:0], window[len(window)-n:]...)
		}
		if err != bufio.ErrBufferFull {
			if matched {
				fmt.Fprintf(&out, "%d|", line)
				if clipped {
					out.WriteString("[line excerpt] ")
				}
				if !utf8.Valid(lineText) || bytes.IndexByte(lineText, 0) >= 0 {
					fmt.Fprintf(&out, "%+q", lineText)
				} else {
					out.Write(lineText)
				}
				out.WriteByte('\n')
				matches++
			}
			line++
			lineText, carry = lineText[:0], carry[:0]
			matched, clipped = false, false
		}
		if err == io.EOF || matches >= 50 || out.Len() >= displayLimit {
			break
		}
	}
	if matches == 0 {
		out.WriteString("(no matches)\n")
	}
	out.WriteString("</tool_result_query>")
	return out.String(), nil
}
