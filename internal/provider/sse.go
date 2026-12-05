package provider

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"strings"
)

// eventReader dispatches data only on a blank line. It accepts the three SSE line
// endings and a leading UTF-8 BOM, including across partial network reads.
type eventReader struct {
	reader *bufio.Reader
	total  int
	first  bool
	skipLF bool
}

func newEventReader(r io.Reader) *eventReader {
	return &eventReader{reader: bufio.NewReader(r), first: true}
}

func (r *eventReader) next() (string, error) {
	var line bytes.Buffer
	var data strings.Builder
	sawData := false
	start := r.total
	for {
		b, err := r.reader.ReadByte()
		// EOF discards the pending line and event.
		if err != nil {
			return "", err
		}
		r.total++
		if r.total > maxStream {
			return "", errors.New("provider stream exceeds size limit")
		}
		if r.total-start > maxEvent {
			return "", errors.New("provider event exceeds size limit")
		}
		if r.skipLF {
			r.skipLF = false
			if b == '\n' {
				continue
			}
		}
		if b != '\r' && b != '\n' {
			line.WriteByte(b)
			continue
		}
		r.skipLF = b == '\r'
		field := line.Bytes()
		if r.first {
			field = bytes.TrimPrefix(field, []byte("\xef\xbb\xbf"))
			r.first = false
		}
		if len(field) == 0 && sawData {
			return data.String(), nil
		}
		key, val, _ := bytes.Cut(field, []byte(":"))
		if bytes.Equal(key, []byte("data")) {
			if sawData {
				data.WriteByte('\n')
			}
			data.Write(bytes.TrimPrefix(val, []byte(" ")))
			sawData = true
		}
		line.Reset()
	}
}
