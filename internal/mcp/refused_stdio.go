package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"
	"unicode/utf8"
)

type pendingRequest struct {
	reply           chan wireReply
	cancelHTTP      context.CancelCauseFunc
	normal          bool
	ownsRefusedLine bool
	grace           *time.Timer
	progress        float64
	seen            bool
}

// Called with pendingMu held.
func (c *rpcClient) removePending(id string) {
	if r := c.pending[id]; r != nil && r.grace != nil {
		r.grace.Stop()
	}
	delete(c.pending, id)
}

func responseID(raw json.RawMessage) string {
	if len(raw) >= 2 && raw[0] == '"' && raw[len(raw)-1] == '"' {
		raw = raw[1 : len(raw)-1]
	}
	id, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil || strconv.FormatUint(id, 10) != string(raw) {
		return ""
	}
	return string(raw)
}

// A truncated result can still identify its request. A broken method or
// params field could belong to a server request using the same numeric ID.
func refusedResponseID(line []byte) string {
	d := json.NewDecoder(bytes.NewReader(line))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	var id string
	for d.More() {
		key, err := d.Token()
		if err != nil {
			break
		}
		if key == "method" || key == "id" && id != "" {
			return ""
		}
		var raw json.RawMessage
		if err := d.Decode(&raw); err != nil {
			if key == "params" || key == "id" {
				return ""
			}
			break
		}
		if key == "id" {
			id = responseID(raw)
			if id == "" {
				return ""
			}
		}
	}
	return id
}

func decodeEnvelope(line []byte) (map[string]json.RawMessage, error) {
	msg, err := object(line)
	if err != nil {
		if err == errDuplicate {
			return nil, err
		}
		return nil, errors.New("it isn't valid JSON-RPC")
	}
	if why := envelopeProblem(msg); why != "" {
		return nil, errors.New(why)
	}
	if raw := msg["error"]; raw != nil {
		f, err := object(raw)
		if err == errDuplicate {
			return nil, err
		}
		var code *int64
		if err != nil || json.Unmarshal(f["code"], &code) != nil || code == nil || len(f["message"]) == 0 || f["message"][0] != '"' {
			return nil, errors.New("its error isn't an error object")
		}
	}
	return msg, nil
}

func envelopeProblem(msg map[string]json.RawMessage) string {
	if string(msg["jsonrpc"]) != `"2.0"` {
		return `its jsonrpc isn't "2.0"`
	}
	if p := msg["params"]; p != nil && p[0] != '{' {
		return "it isn't valid JSON-RPC"
	}
	id := msg["id"]
	if m := msg["method"]; m != nil {
		if m[0] != '"' || bytes.Contains(m, []byte(`\`)) || msg["result"] != nil || msg["error"] != nil {
			return "it isn't valid JSON-RPC"
		}
		if id != nil && id[0] != '"' && (!(id[0] == '-' || id[0] >= '0' && id[0] <= '9') || bytes.ContainsAny(id, ".eE")) {
			return "it isn't valid JSON-RPC"
		}
		return ""
	}
	if msg["params"] != nil || (msg["result"] == nil) == (msg["error"] == nil) {
		return "it has both a result and an error, or neither"
	}
	if id != nil && !bytes.ContainsRune([]byte(`"-0123456789n`), rune(id[0])) {
		return "it isn't valid JSON-RPC"
	}
	if raw := msg["result"]; raw != nil && raw[0] != '{' {
		return "its result isn't an object"
	}
	return ""
}

func malformedReply(line []byte, problem error) wireReply {
	why := problem.Error()
	listErr := errListUnreadable
	if problem == errDuplicate {
		listErr = errDuplicate
		why = "it isn't valid JSON-RPC"
	}
	n := min(80, len(line))
	for n > 0 && n < len(line) && line[n]&0xc0 == 0x80 {
		n--
	}
	excerpt := bytes.Clone(line[:n])
	for i := 0; i < len(excerpt); {
		r, size := utf8.DecodeRune(excerpt[i:])
		if r < 32 || r == 127 || r == utf8.RuneError && size == 1 {
			excerpt[i] = '?'
		}
		i += size
	}
	if n < len(line) {
		excerpt = append(excerpt, '.', '.', '.')
	}
	raw, _ := json.Marshal(map[string]any{"code": -32600, "message": "invalid reply (" + why + "): " + string(excerpt)})
	return wireReply{msg: map[string]json.RawMessage{"error": raw}, listErr: listErr}
}

func (c *rpcClient) refuseStdioLine(line []byte, why error) {
	id := refusedResponseID(line)
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	if id != "" {
		if r := c.pending[id]; r != nil {
			c.removePending(id)
			r.reply <- malformedReply(line, why)
		}
		return
	}
	// Only a sole normal request can identify an unaddressed stdio line as
	// its own. A sibling's broken reply says nothing about a pending list.
	var sole *pendingRequest
	for _, r := range c.pending {
		if r.normal {
			if sole != nil {
				sole = nil
				break
			}
			sole = r
		}
	}
	if sole != nil {
		sole.ownsRefusedLine = true
	}
	for id, r := range c.pending {
		c.armRefusal(id, r)
	}
}

// Caller holds pendingMu. An unreadable event keeps its original deadline
// across later unreadable events and legacy HTTP stream resumes.
func (c *rpcClient) armRefusal(id string, r *pendingRequest) {
	if r == nil || !r.normal || r.grace != nil {
		return
	}
	var timer *time.Timer
	timer = time.AfterFunc(c.refusedGrace, func() {
		c.pendingMu.Lock()
		defer c.pendingMu.Unlock()
		if c.pending[id] != r || r.grace != timer {
			return
		}
		c.removePending(id)
		if r.cancelHTTP != nil {
			r.cancelHTTP(malformedRound)
		} else {
			reply := wireReply{cancel: true}
			if !r.ownsRefusedLine {
				reply.listErr = errListUnanswered
			}
			r.reply <- reply
		}
	})
	r.grace = timer
}

func (c *rpcClient) acceptRequestProgress(id int, value float64) {
	if c.pending == nil {
		return
	}
	c.pendingMu.Lock()
	defer c.pendingMu.Unlock()
	r := c.pending[strconv.Itoa(id)]
	if r == nil || r.seen && value <= r.progress {
		return
	}
	r.seen, r.progress = true, value
	if r.grace != nil {
		r.grace.Stop()
		r.grace = nil
	}
}
