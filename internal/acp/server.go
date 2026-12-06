// Package acp connects editor requests over stdio to gx agent sessions.
package acp

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gx/internal/agent"
	"gx/internal/attachment"
	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
)

type Options struct {
	ProviderNames []string
	NewProvider   func(string) *provider.Client
	Storage       string
	Version       string
	Authenticate  func(context.Context) error
	Open          func(context.Context, string, string) (*agent.Agent, error)
}
type object = map[string]any
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
type packet struct {
	Version string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
	Result  json.RawMessage `json:"result"`
	Error   *rpcError       `json:"error"`
}
type active struct {
	catalog        []provider.CatalogModel
	catalogChecked time.Time
	a              *agent.Agent
	cancel         context.CancelFunc
	done           chan struct{}
}

func (s *active) busy() bool {
	if s.done == nil {
		return false
	}
	select {
	case <-s.done:
		return false
	default:
		return true
	}
}

type server struct {
	opts        Options
	initialized bool
	sessions    map[string]*active
	out         *json.Encoder
	writeMu     sync.Mutex
	pending     sync.Map
	sequence    atomic.Uint64
	workers     sync.WaitGroup
}

func Serve(ctx context.Context, in io.Reader, out io.Writer, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	s := server{opts: opts, sessions: map[string]*active{}, out: json.NewEncoder(out)}
	defer func() {
		cancel()
		s.workers.Wait()
		for _, v := range s.sessions {
			v.a.MCP.Close()
			v.a.Session.Close()
		}
	}()
	lines := bufio.NewScanner(in)
	lines.Buffer(make([]byte, 4096), 32<<20)
	for lines.Scan() {
		var p packet
		var issue *rpcError
		var result any
		switch {
		case !json.Valid(lines.Bytes()):
			issue = &rpcError{-32700, "Parse error"}
		case json.Unmarshal(lines.Bytes(), &p) != nil || p.Version != "2.0":
			issue = &rpcError{-32600, "Invalid request"}
		case p.Method == "" && (p.Result != nil || p.Error != nil):
			if reply, ok := s.pending.LoadAndDelete(string(p.ID)); ok {
				reply.(chan packet) <- p
			}
			continue
		case p.Method == "":
			issue = &rpcError{-32600, "Invalid request"}
		default:
			if p.ID == nil && p.Method != "session/cancel" {
				continue
			}
			result, issue = s.dispatch(ctx, p)
			if p.ID == nil || result == nil && issue == nil {
				continue
			}
		}
		if err := s.reply(p.ID, result, issue); err != nil {
			return err
		}
	}
	return lines.Err()
}
func (s *server) send(m object) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	m["jsonrpc"] = "2.0"
	return s.out.Encode(m)
}
func (s *server) reply(id json.RawMessage, result any, e *rpcError) error {
	v := object{"id": id}
	if e != nil {
		v["error"] = e
	} else {
		v["result"] = result
	}
	return s.send(v)
}
func (s *server) dispatch(ctx context.Context, p packet) (any, *rpcError) {
	if p.Method == "initialize" {
		if s.initialized {
			return nil, &rpcError{-32600, "Already initialized"}
		}
		var a struct{ ProtocolVersion uint32 }
		if json.Unmarshal(p.Params, &a) != nil || a.ProtocolVersion == 0 {
			return nil, &rpcError{-32602, "Invalid initialize params"}
		}
		if err := s.opts.Authenticate(ctx); err != nil {
			return nil, &rpcError{-32600, err.Error()}
		}
		s.initialized = true
		return object{"protocolVersion": 1, "agentInfo": object{"name": "gx", "title": "gx", "version": s.opts.Version}, "agentCapabilities": object{"loadSession": true, "mcpCapabilities": object{"http": true, "sse": false, "acp": false}, "promptCapabilities": object{"image": true}, "sessionCapabilities": object{"list": object{}, "resume": object{}, "close": object{}}}, "authMethods": []any{}}, nil
	}
	if !s.initialized {
		return nil, &rpcError{-32600, "Not initialized. Call initialize first."}
	}
	if p.Method == "session/list" {
		return s.list(p.Params)
	}
	var a struct {
		SessionID  string
		Cwd        string
		MCPServers json.RawMessage
		Meta       struct {
			FX struct{ ProfileMCPServers bool }
		} `json:"_meta"`
		ModeID          string
		ConfigID, Value string
		Prompt          []struct{ Type, Text, Data, MimeType string }
	}
	if len(p.Params) > 0 && json.Unmarshal(p.Params, &a) != nil {
		return nil, &rpcError{-32602, "Invalid params"}
	}
	switch p.Method {
	case "session/new", "session/resume", "session/load":
		if a.Cwd == "" {
			var err error
			a.Cwd, err = os.Getwd()
			if err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
		}
		if !filepath.IsAbs(a.Cwd) {
			return nil, &rpcError{-32602, "cwd must be an absolute path"}
		}
		servers, err := mcp.ParseEditorServers(a.MCPServers)
		if err != nil {
			return nil, &rpcError{-32602, err.Error()}
		}
		id := ""
		if p.Method != "session/new" {
			id = a.SessionID
			if id == "" {
				return nil, &rpcError{-32602, "Expected a session ID"}
			}
		}
		v := s.sessions[id]
		if v != nil {
			if v.busy() {
				return nil, &rpcError{-32600, "Session is busy"}
			}
			cwd, err := filepath.EvalSymlinks(a.Cwd)
			if err != nil || filepath.Clean(cwd) != v.a.Workspace.Root {
				return nil, &rpcError{-32602, "Active session belongs to another workspace"}
			}
		} else {
			run, err := s.opts.Open(ctx, a.Cwd, id)
			if err != nil {
				if errors.Is(err, provider.ErrConnectionChanged) || errors.Is(err, provider.ErrConnectionRemoved) {
					return nil, &rpcError{-32600, err.Error()}
				}
				if id != "" && errors.Is(err, os.ErrNotExist) {
					return nil, &rpcError{-32602, "Session not found"}
				}
				return nil, &rpcError{-32602, err.Error()}
			}
			id = run.Session.ID()
			v = &active{a: run}
			s.sessions[id] = v
		}
		if p.Method == "session/load" {
			if err := s.replay(v.a.Session); err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
		}
		if v.a.MCP == nil {
			v.a.MCP = new(mcp.Runtime)
		} else {
			v.a.MCP.Close()
		}
		v.a.MCP.EditorServers = servers
		v.a.MCP.WorkspaceOnly = !a.Meta.FX.ProfileMCPServers
		modes, options := s.configOptions(ctx, v)
		result := object{"modes": modes, "configOptions": options}
		if p.Method == "session/new" {
			result["sessionId"] = id
		}
		return result, nil
	case "session/close", "session/prompt", "session/set_mode", "session/set_config_option", "session/cancel":
	default:
		return nil, &rpcError{-32601, "Method not found"}
	}
	v := s.sessions[a.SessionID]
	if v == nil {
		return nil, &rpcError{-32602, "Session is not active"}
	}
	if p.Method == "session/cancel" {
		if v.cancel != nil {
			v.cancel()
		}
		return object{}, nil
	}
	if v.busy() {
		return nil, &rpcError{-32600, "Session is busy"}
	}
	switch p.Method {
	case "session/close":
		if err := v.a.Session.Close(); err != nil {
			return nil, &rpcError{-32603, err.Error()}
		}
		v.a.MCP.Close()
		delete(s.sessions, a.SessionID)
		return object{}, nil
	case "session/set_mode", "session/set_config_option":
		if p.Method == "session/set_config_option" {
			if a.ConfigID != "mode" {
				if issue := s.selectConfig(ctx, v, a.ConfigID, a.Value); issue != nil {
					return nil, issue
				}
				_, options := s.configOptions(ctx, v)
				return object{"configOptions": options}, nil
			}
			a.ModeID = a.Value
		}
		if !profile.ValidMode(a.ModeID) {
			return nil, &rpcError{-32602, "Invalid modeId"}
		}
		if err := v.a.SetPermissionMode(a.ModeID); err != nil {
			return nil, &rpcError{-32603, err.Error()}
		}
		if p.Method == "session/set_config_option" {
			_, opts := s.configOptions(ctx, v)
			return object{"configOptions": opts}, nil
		}
		return json.RawMessage("null"), nil
	}
	var images []model.Image
	var parts []string
	for _, b := range a.Prompt {
		if b.Type == "image" {
			if len(b.Data) > base64.StdEncoding.EncodedLen(attachment.MaxImageBytes) {
				return nil, &rpcError{-32602, "Image too large"}
			}
			data, err := base64.StdEncoding.DecodeString(b.Data)
			if err != nil {
				return nil, &rpcError{-32602, "Invalid base64 image"}
			}
			img, err := attachment.ImageFromBytes("", data)
			if err != nil || img.MediaType != b.MimeType {
				return nil, &rpcError{-32602, "Invalid image type"}
			}
			images = append(images, img)
			continue
		}
		if b.Type != "text" {
			return nil, &rpcError{-32602, "Expected text or image prompt content"}
		}
		parts = append(parts, b.Text)
	}
	prompt := strings.Join(parts, "\n")
	if len(images) == 0 && strings.TrimSpace(prompt) == "" {
		return nil, &rpcError{-32602, "Prompt is empty"}
	}
	turn, cancel := context.WithCancel(ctx)
	v.cancel = cancel
	done := make(chan struct{})
	v.done = done
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		defer cancel()
		err := s.prompt(turn, v.a, prompt, images)
		reason := "end_turn"
		var issue *rpcError
		if turn.Err() != nil {
			reason = "cancelled"
		} else if err != nil {
			issue = &rpcError{-32603, err.Error()}
		}
		close(done)
		s.reply(p.ID, object{"stopReason": reason}, issue)
	}()
	return nil, nil
}
func modeOptions(current string) (object, []object) {
	var modes, options []object
	for _, m := range []struct{ id, name string }{{"auto", "Auto"}, {"ask", "Ask"}, {"full-access", "Full access"}} {
		modes = append(modes, object{"id": m.id, "name": m.name})
		options = append(options, object{"value": m.id, "name": m.name})
	}
	return object{"currentModeId": current, "availableModes": modes}, []object{{"id": "mode", "category": "mode", "name": "Session Mode", "type": "select", "currentValue": current, "options": options}}
}
func (s *server) prompt(ctx context.Context, a *agent.Agent, text string, images []model.Image) error {
	id := a.Session.ID()
	update := func(data object) {
		s.update(id, data)
	}
	a.Print = func(string) {}
	a.AssistantText = func(t string) {
		update(object{"sessionUpdate": "agent_message_chunk", "content": object{"type": "text", "text": t}})
	}
	var toolCallID string
	a.ToolEvent = func(c model.Call, target, status, result string, _ *session.EditSummary) {
		if status == "started" {
			toolCallID = c.ID
		}
		update(toolUpdate(c, status, result))
	}
	a.Confirm = func(ctx context.Context, p agent.ApprovalPrompt) (string, error) {
		seq := s.sequence.Add(1)
		key := fmt.Sprint(seq)
		ch := make(chan packet, 1)
		s.pending.Store(key, ch)
		defer s.pending.Delete(key)
		err := s.send(object{"id": seq, "method": "session/request_permission", "params": object{"sessionId": id, "toolCall": object{"toolCallId": toolCallID, "title": p.Text}, "options": []object{{"optionId": "allow", "name": "Allow once", "kind": "allow_once"}, {"optionId": "deny", "name": "Deny", "kind": "reject_once"}}}})
		if err != nil {
			return "", err
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case reply := <-ch:
			if reply.Error != nil {
				return "", errors.New(reply.Error.Message)
			}
			var r struct {
				Outcome struct{ Outcome, OptionID string }
			}
			if json.Unmarshal(reply.Result, &r) == nil && r.Outcome.Outcome == "selected" && r.Outcome.OptionID == "allow" {
				return "yes", nil
			}
			return "no", nil
		}
	}
	return a.RunWithImages(ctx, text, images)
}
