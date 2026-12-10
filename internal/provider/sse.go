package provider

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

// StreamDecodeError identifies the provider protocol whose frame could not be decoded.
type StreamDecodeError string

func (e StreamDecodeError) ProviderErrorCode() string { return string(e) }

func (e StreamDecodeError) Error() string {
	switch e {
	case "JsonTooDeep":
		return "json too deep"
	case "InvalidChunk":
		return "invalid chunk"
	case "InvalidEvent":
		return "invalid event"
	case "MalformedInteractionsEvent":
		return "malformed interactions event"
	}
	return "unreadable reply"
}

func (c *Client) malformedStreamCode() StreamDecodeError {
	switch {
	case c.google():
		return "MalformedInteractionsEvent"
	case c.Protocol == "gateway":
		return "MalformedGatewaySseEvent"
	case c.grok():
		return "MalformedXaiGrokSseEvent"
	case c.Protocol == "codex":
		return "MalformedOpenAICodexSseEvent"
	case c.responses():
		return "MalformedResponsesEvent"
	case c.anthropic():
		return "MalformedMessagesEvent"
	default:
		return "MalformedChatCompletionsChunk"
	}
}

// Responses providers classify both structural failures as invalid events.
func (c *Client) invalidStreamCode(err error) StreamDecodeError {
	switch {
	case c.grok():
		return "InvalidXaiGrokSseEvent"
	case c.Protocol == "codex":
		return "InvalidOpenAICodexSseEvent"
	case c.responses():
		return "InvalidResponsesEvent"
	case errors.Is(err, errStreamTooDeep):
		return "JsonTooDeep"
	case c.google() || c.anthropic():
		return "InvalidEvent"
	default:
		return "InvalidChunk"
	}
}

// A damaged JSON frame is retryable. A complete but ambiguous or excessively
// nested value is a protocol violation and must end the turn.
func validateStreamEvent(data string) error {
	if jsonwire.ExceedsDepth(data, maxStreamEventDepth) {
		return errStreamTooDeep
	}
	if !utf8.ValidString(data) || !json.Valid([]byte(data)) {
		return &model.RetryFailure{Cause: "unreadable", Label: "Unreadable reply", Err: errors.New("malformed JSON in provider stream")}
	}
	if !jsonwire.ValidWithinDepth(data, maxStreamEventDepth) {
		return errStreamDuplicateKey
	}
	return nil
}

const maxStreamEventDepth = 64

var (
	errStreamTooDeep      = fmt.Errorf("%w: excessive nesting", errInvalid)
	errStreamDuplicateKey = fmt.Errorf("%w: duplicate key", errInvalid)
)

func decodeStreamEvent(data string, event any) error {
	if err := validateStreamEvent(data); err != nil {
		return err
	}
	if json.Unmarshal([]byte(data), event) != nil {
		return errInvalid
	}
	return nil
}

// eventReader dispatches data only on a blank line. It accepts the three SSE line
// endings and a leading UTF-8 BOM, including across partial network reads.
type eventReader struct {
	progress                func()
	reader                  *bufio.Reader
	eventLimit, streamLimit int
	total                   int
	first                   bool
	skipLF                  bool
}

func newEventReader(r io.Reader) *eventReader {
	reader := &eventReader{reader: bufio.NewReader(r), first: true, eventLimit: maxEvent, streamLimit: maxStream}
	if traced, ok := r.(*tracedBody); ok {
		r = traced.ReadCloser
	}
	if body, ok := r.(*watchedBody); ok {
		reader.progress = body.eventReceived
	}
	return reader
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
		if r.total > r.streamLimit {
			return "", errors.New("provider stream exceeds size limit")
		}
		if r.total-start > r.eventLimit {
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
			if r.progress != nil {
				r.progress()
			}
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
