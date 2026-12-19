package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"gx/internal/gateway"
	"gx/internal/model"
	"gx/internal/netdiag"
)

// One trace row per HTTP submission, including a rejected credential or image
// envelope that the client replaces within the same model turn.
type modelTrace struct {
	gatewayAttempt int
	events         model.ModelEvents
	template       netdiag.NetworkCall
	call           netdiag.NetworkCall
	start          time.Time
}

func (t *modelTrace) begin() {
	if t == nil {
		return
	}
	// Credential refreshes and image retries start new trace rows for the same model call.
	if t.events.Admitted != nil {
		t.events.Admitted()
		t.events.Admitted = nil
	}
	t.start = time.Now()
	t.call = t.template
	t.call.At = t.start.UTC().Truncate(time.Millisecond)
	t.call.AtMS = t.start.UnixMilli()
}

func (t *modelTrace) output() {
	if t.call.FirstOutputMS == nil {
		ms := time.Since(t.start).Milliseconds()
		t.call.FirstOutputMS = &ms
		if t.events.OutputStarted != nil {
			t.events.OutputStarted()
			t.events.OutputStarted = nil
		}
	}
}

func (t *modelTrace) finish(msg model.Message, err error) {
	if t == nil || t.start.IsZero() {
		return
	}
	c := t.call
	c.DurationMS = time.Since(t.start).Milliseconds()
	c.GenerationID = safeCallText(msg.GenerationID, 256)
	c.ServedBy = safeCallText(msg.ServedBy, 256)
	if u := msg.Usage; u != nil {
		if u.Input != nil {
			c.InputTokens = *u.Input
		}
		if u.Output != nil {
			c.OutputTokens = *u.Output
		}
		if u.CacheRead != nil {
			v := *u.CacheRead
			c.CacheRead = &v
		}
		if u.CacheWrite != nil {
			v := *u.CacheWrite
			c.CacheWrite = &v
		}
	}
	// fx counts the decoded completion, including saved provider state, rather
	// than the SSE framing that carried it.
	if msg.Role == "assistant" {
		c.ResponseBytes = len(msg.Content)
		for _, tool := range msg.Calls {
			c.ResponseBytes += len(tool.ID) + len(tool.Name) + len(tool.Arguments)
		}
		switch {
		case msg.Chat != nil:
			c.ResponseBytes += len(msg.Chat.Parts)
		case msg.Codex != nil:
			if msg.Codex.Parts != "" {
				c.ResponseBytes += len(msg.Codex.Parts)
			} else {
				raw, _ := json.Marshal(msg.Codex.Items)
				c.ResponseBytes += len(raw)
			}
		case msg.Anthropic != nil:
			raw, _ := json.Marshal(msg.Anthropic.Blocks)
			c.ResponseBytes += len(raw)
		case msg.Gateway != nil:
			raw, _ := json.Marshal(msg.Gateway.Parts)
			c.ResponseBytes += len(raw)
		}
		switch {
		case msg.OutputCut != nil:
			c.StopReason = "length"
		case msg.OtherFinish != nil:
			c.StopReason = "other"
		case len(msg.Calls) > 0 || msg.Gateway != nil && msg.Gateway.Continue:
			c.StopReason = "tool-calls"
		default:
			c.StopReason = "stop"
		}
	}
	var retry *model.RetryFailure
	var httpErr httpFailure
	var transport TransportError
	switch {
	case err == nil || errors.Is(err, model.ErrOutputLimit):
	case errors.Is(err, context.Canceled):
		c.Error = "Canceled"
	case errors.Is(err, context.DeadlineExceeded):
		c.Error = "Timeout"
	case errors.As(err, &httpErr):
		c.Error = httpErr.FailureKind()
	case errors.As(err, &transport):
		c.Error = transport.Code
	case errors.As(err, &retry):
		c.Error = retry.Cause
	case errors.Is(err, model.ErrContextOverflow):
		c.Error = "context_overflow"
	default:
		c.Error = "provider_error"
	}
	netdiag.Process.Record(c)
	t.start = time.Time{}
}

type tracedBody struct {
	io.ReadCloser
	trace *modelTrace
}

func traceOutput(body io.Reader) func() {
	if b, ok := body.(*tracedBody); ok {
		return b.trace.output
	}
	return nil
}

// A configured connection can replace the standard authorization header or
// send additional credentials. Use the values from this particular attempt.
func (c *Client) traceHTTPError(req *http.Request, status int, body []byte, token string, lease *helperCredential) string {
	secrets := []string{token}
	if lease != nil {
		secrets = append(secrets, lease.Token)
		for _, v := range lease.Headers {
			secrets = append(secrets, v)
		}
	}
	if c.Connection != nil {
		for _, send := range c.Connection.Sends {
			secrets = append(secrets, strings.TrimPrefix(req.Header.Get(send.Header), "Bearer "))
		}
	}
	return gateway.TraceDiagnostic(status, body, secrets...)
}
