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
	case "GatewaySseEventTooLarge", "OpenAICodexSseEventTooLarge", "XaiGrokSseEventTooLarge", "ResponsesEventTooLarge":
		return "reply too large to read"
	case "EventTooLarge":
		return "event too large"
	case "StreamTooLarge":
		return "stream too large"
	case "OpenAICodexResourceLimitExceeded":
		return "open ai codex resource limit exceeded"
	case "XaiGrokResourceLimitExceeded":
		return "xai grok resource limit exceeded"
	case "ProtectedToolCallId":
		return "protected tool call id"
	case "InvalidToolCallId":
		return "invalid tool call id"
	case "InvalidToolArguments":
		return "invalid tool arguments"
	case "InvalidProviderState":
		return "invalid provider state"
	case "InvalidOpenAICodexProviderState":
		return "invalid open ai codex provider state"
	case "InvalidXaiGrokProviderState":
		return "invalid xai grok provider state"
	case "ProviderStateTooLarge":
		return "provider state too large"
	case "OpenAICodexProviderStateTooLarge":
		return "open ai codex provider state too large"
	case "XaiGrokProviderStateTooLarge":
		return "xai grok provider state too large"
	case "ResponsesToolCallConflict":
		return "responses tool call conflict"
	case "ToolCallLimitExceeded":
		return "tool call limit exceeded"
	case "ToolArgumentsTooLarge":
		return "tool arguments too large"
	case "OpenAICodexToolCallLimitExceeded":
		return "open ai codex tool call limit exceeded"
	case "OpenAICodexToolArgumentsTooLarge":
		return "open ai codex tool arguments too large"
	case "XaiGrokToolCallLimitExceeded":
		return "xai grok tool call limit exceeded"
	case "XaiGrokToolArgumentsTooLarge":
		return "xai grok tool arguments too large"
	case "ResourceLimitExceeded":
		return "resource limit exceeded"
	case "TooManyEvents":
		return "too many events"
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
	wirePerEvent            bool
	eventError, streamError StreamDecodeError
	total                   int
	first                   bool
	skipLF                  bool
}

func newEventReader(r io.Reader, protocol string) *eventReader {
	reader := &eventReader{reader: bufio.NewReader(r), first: true, eventLimit: 1 << 20, streamLimit: 32 << 20, eventError: "EventTooLarge", streamError: "StreamTooLarge"}
	switch protocol {
	case "gateway":
		reader.eventLimit, reader.streamLimit = 32<<20, 0
		reader.eventError = "GatewaySseEventTooLarge"
	case "codex":
		reader.eventLimit, reader.streamLimit = 32<<20, 0
		reader.eventError = "OpenAICodexSseEventTooLarge"
	case "grok":
		reader.streamLimit = maxStream
		reader.eventError, reader.streamError = "XaiGrokSseEventTooLarge", "XaiGrokResourceLimitExceeded"
	case "openai-responses":
		reader.streamLimit = maxStream
		reader.eventError = "ResponsesEventTooLarge"
	default:
		reader.wirePerEvent = true
	}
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
		if r.streamLimit > 0 {
			if r.total == r.streamLimit {
				return "", r.streamError
			}
			r.total++
			if r.wirePerEvent && r.total-start > r.eventLimit {
				return "", r.eventError
			}
		}
		if r.skipLF {
			r.skipLF = false
			if b == '\n' {
				continue
			}
		}
		if b != '\r' && b != '\n' {
			if line.Len() == r.eventLimit {
				return "", r.eventError
			}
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
			val = bytes.TrimPrefix(val, []byte(" "))
			if sawData {
				if data.Len() == r.eventLimit {
					return "", r.eventError
				}
				data.WriteByte('\n')
			}
			if len(val) > r.eventLimit-data.Len() {
				return "", r.eventError
			}
			data.Write(val)
			sawData = true
		}
		line.Reset()
	}
}
