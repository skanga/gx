// Package acp connects editor requests over stdio to gx agent sessions.
package acp

import (
	"gx/internal/debugtrace"

	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gx/internal/agent"
	"gx/internal/filelock"
	"gx/internal/jsonwire"
	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

type Options struct {
	HostWorkspace       string // Root supplied by an SDK host.
	MemorySessions      bool   // One isolated editor catalog per connection.
	NewKernel           func(context.Context) (*agent.Agent, error)
	StartupWarnings     []string // Sent once, on the first successful session open, if notices were negotiated.
	GatewayStartup      *provider.GatewayStartup
	ReadCheckpointImage func(string) ([]byte, error)
	LogFile             *string
	StartingMode        func(hostMode, cwd string) (string, error)
	ProviderNames       []string
	NewProvider         func(string) *provider.Client
	Storage             string
	Version             string
	Authenticate        func(context.Context) error
	Open                func(context.Context, string, string) (*agent.Agent, error)
}
type object = map[string]any
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
type packet struct {
	images                imageBatch
	ID                    json.RawMessage
	Method                string
	Params, Result, Error json.RawMessage
}

func parsePacket(frame []byte) (packet, *rpcError) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(frame, &fields); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return packet{}, &rpcError{-32700, "Parse error"}
		}
		return packet{}, &rpcError{-32600, "Parse error"}
	}
	// Reject duplicate keys and invalid Unicode before dispatch. An invalid
	// reply must still finish its pending request with a denial, or a tool
	// waiting for permission could block the conversation indefinitely.
	if !jsonwire.Valid(frame) || !jsonwire.ValidWithinDepth(string(frame), 10000) {
		if fields["method"] == nil && fields["id"] != nil && (fields["result"] != nil || fields["error"] != nil) {
			ids := 0
			for key := range jsonwire.ObjectFields(frame) {
				if key == "id" {
					ids++
				}
			}
			if _, err := strconv.ParseInt(string(fields["id"]), 10, 64); err == nil && ids == 1 {
				return packet{ID: fields["id"], Error: json.RawMessage(`{"code":-32700,"message":"Parse error"}`)}, nil
			}
		}
		return packet{}, &rpcError{-32700, "Parse error"}
	}
	p := packet{ID: fields["id"], Params: fields["params"], Result: fields["result"], Error: fields["error"]}
	if p.ID != nil && p.ID[0] != '"' && string(p.ID) != "null" {
		if _, err := strconv.ParseInt(string(p.ID), 10, 64); err != nil {
			return packet{}, &rpcError{-32600, "Parse error"}
		}
	}
	if method := fields["method"]; method != nil {
		if method[0] != '"' || json.Unmarshal(method, &p.Method) != nil {
			return packet{}, &rpcError{-32600, "Parse error"}
		}
	}
	for _, value := range []json.RawMessage{p.Params, p.Result, p.Error} {
		if jsonwire.ExceedsDepth(value, 256) {
			if p.Method == "" {
				p.ID = nil
			}
			return p, &rpcError{-32600, "Frame nests too deeply"}
		}
	}
	request := p.Method != "" && p.Result == nil && p.Error == nil
	reply := p.Method == "" && p.ID != nil && ((p.Result != nil) != (p.Error != nil))
	if !request && !reply {
		return packet{}, &rpcError{-32600, "Parse error"}
	}
	return p, nil
}

type active struct {
	kernel          bool
	stopJournal     context.CancelFunc
	yieldRequested  atomic.Bool
	hooks           atomic.Pointer[observerHooks]
	contextNotices  sync.Map
	steering        *editorSteering
	compacting      bool
	recoveryVisible bool
	catalog         []provider.CatalogModel
	catalogChecked  time.Time
	catalogKey      provider.EditorCatalogKey
	a               *agent.Agent
	inventory       mcp.EditorInventory
	cancel          context.CancelCauseFunc
	done            chan struct{}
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
	parked              map[string]session.MemoryEditorRecord
	trace               debugtrace.Trace
	closing             atomic.Bool
	listing             session.EditorListing
	workspaceRoot       string
	permissionMode      string
	sessionHooks        agent.SessionHooks
	opts                Options
	initialCatalog      provider.EditorCatalog
	input               *catalogInput
	embeddedClient      bool
	imageBatches        bool
	attachmentIDs       bool
	hostToolDescriptors json.RawMessage
	hostInstructions    string
	notices             bool
	editorInput         mcp.EditorInputMode
	initialized         bool
	active              *active
	out                 *json.Encoder
	writeMu             sync.Mutex
	pending             sync.Map
	sequence            atomic.Uint64
	workers             sync.WaitGroup
}

// readFrame consumes one newline-delimited frame, draining an oversized frame
// so the next request can still be read on the same connection.
func readFrame(r *bufio.Reader) ([]byte, bool, error) {
	const limit = 8 << 20
	var frame []byte
	var overflow bool
	for {
		chunk, err := r.ReadSlice('\n')
		if err == nil {
			chunk = chunk[:len(chunk)-1]
		}
		if !overflow {
			if len(chunk) > limit-len(frame) {
				frame = nil
				overflow = true
			} else if err == nil && frame == nil {
				return chunk, false, nil
			} else {
				frame = append(frame, chunk...)
			}
		}
		if err != bufio.ErrBufferFull {
			return frame, overflow, err
		}
	}
}

func Serve(ctx context.Context, in io.Reader, out io.Writer, opts Options) error {
	ctx, cancel := context.WithCancel(ctx)
	s := server{opts: opts, out: json.NewEncoder(out)}
	s.workspaceRoot = opts.HostWorkspace
	if opts.MemorySessions {
		s.parked = make(map[string]session.MemoryEditorRecord)
	}
	trace := debugtrace.Open(opts.Storage, opts.LogFile)
	ctx = debugtrace.WithContext(ctx, trace)
	s.trace = trace
	defer trace.Close()
	trace.Line("wiring", "action=StoreOpen session=- pid=%d", os.Getpid())
	defer trace.Line("wiring", "action=StoreClose session=- pid=%d", os.Getpid())
	defer func() {
		s.closing.Store(true)
		cancel()
		s.initialCatalog.Wait()
		s.opts.GatewayStartup.Wait()
		s.workers.Wait()
		s.endSession("exit", context.Canceled)
		s.sessionHooks.Close()
	}()
	file, _ := in.(*os.File)
	s.input = &catalogInput{reader: bufio.NewReader(in), file: file}
	for {
		var images imageBatch
		if s.imageBatches {
			var err error
			images, err = readImageBatch(s.input.reader, s.attachmentIDs)
			if err != nil {
				return err
			}
		}
		frame, overflow, err := readFrame(s.input.reader)
		if err != nil && err != io.EOF {
			return err
		}
		if overflow {
			if err := s.reply(nil, nil, &rpcError{-32000, "Request frame too large"}); err != nil {
				return err
			}
			continue
		}
		if err == io.EOF {
			if len(images) != 0 {
				return io.ErrUnexpectedEOF
			}
			if active := s.active; active != nil && active.done != nil {
				select {
				case <-active.done:
				default:
					trace.Line("acp", "event=closing cause=end_of_input")
				}
			}
			return nil
		}
		if len(frame) == 0 {
			continue
		}
		p, issue := parsePacket(frame)
		if issue != nil {
			if p.ID == nil && p.Method != "" && p.Result == nil && p.Error == nil {
				if issue.Message == "Frame nests too deeply" {
					method := strings.Map(func(r rune) rune {
						if r < 32 || r == 127 {
							return '?'
						}
						return r
					}, p.Method[:min(len(p.Method), 64)])
					trace.Line("acp", "too-deep notification dropped method=%s bytes=%d reason=nests deeper than 256 levels", method, len(frame))
				}
				continue
			}
			if err := s.reply(p.ID, nil, issue); err != nil {
				return err
			}
			continue
		}
		if p.Method == "" {
			if reply, ok := s.pending.LoadAndDelete(string(p.ID)); ok {
				reply.(outboundReply).deliver(p)
			}
			continue
		}
		if p.ID == nil && p.Method != "session/cancel" && p.Method != "$/cancel_request" {
			continue
		}
		p.images = images
		s.input.request = p
		result, issue := s.dispatch(ctx, p)
		s.input.request = packet{}
		if p.ID == nil || result == nil && issue == nil {
			continue
		}
		if err := s.reply(p.ID, result, issue); err != nil {
			return err
		}
		if issue != nil {
			continue
		}
		switch p.Method {
		case "session/new":
			if err := s.commands(); err != nil {
				return err
			}
		case "session/load", "session/resume":
			// These send available commands as part of replay.
		default:
			continue
		}
		// The editor needs the session ID from the response before a notice
		// can be associated with the new session.
		if s.notices {
			for _, warning := range s.opts.StartupWarnings {
				if err := s.update(s.active.a.Session.ID(), object{"sessionUpdate": "notice", "severity": "warning", "title": warning}); err != nil {
					return err
				}
			}
		}
		s.opts.StartupWarnings = nil
	}
}

// Stop the session's worker before releasing its tools and writer lease.
func (s *server) stopPrompt(cause error) {
	if v := s.active; v != nil && v.cancel != nil {
		v.cancel(cause)
		if v.stopJournal != nil {
			v.stopJournal()
			v.stopJournal = nil
		}
		s.workers.Wait()
		v.cancel = nil
	}
}
func (s *server) releaseSession() error { return s.endSession("other", new(agent.SessionSwitch)) }
func (s *server) endSession(reason string, cause error) error {
	v := s.active
	if v == nil {
		return nil
	}
	s.stopPrompt(cause)
	childErr := v.a.CloseEditorChildren(cause)
	s.sessionHooks.End(v.a, reason)
	if reason == "exit" {
		v.a.Workspace.TerminateShellJobs()
	} else {
		v.a.Workspace.CloseShellJobs()
	}
	v.a.MCP.Close()
	if s.parked != nil && !v.kernel && reason != "exit" {
		s.parked[v.a.Session.ID()] = v.a.Session.ParkEditor()
	}
	s.active = nil
	return errors.Join(childErr, v.a.Session.Close())
}
func (s *server) send(m object) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()
	m["jsonrpc"] = "2.0"
	return s.out.Encode(m)
}

// A host tool reply belongs to the turn if the reader received it before
// cancellation. Its worker may not wake up until both events have arrived.
type outboundReply struct {
	ch          chan packet
	hostContext context.Context
}

func (r outboundReply) deliver(p packet) {
	if r.hostContext != nil && r.hostContext.Err() != nil {
		close(r.ch)
		return
	}
	r.ch <- p
}

func (s *server) withdrawOutbound(key string, id uint64) bool {
	_, pending := s.pending.LoadAndDelete(key)
	if pending && !s.closing.Load() {
		_ = s.send(object{"method": "$/cancel_request", "params": object{"requestId": id}})
	}
	return pending
}

func (s *server) reply(id json.RawMessage, result any, e *rpcError) error {
	v := object{"id": id}
	if detail, ok := result.(*provider.ModelOptionError); e != nil && ok {
		v["error"] = object{"code": e.Code, "message": e.Message, "data": detail}
	} else if e == crashLoopError {
		v["error"] = object{"code": e.Code, "message": e.Message, "data": object{"code": "crash_loop"}}
	} else if e != nil {
		v["error"] = e
	} else {
		v["result"] = result
	}
	return s.send(v)
}

var crashLoopError = &rpcError{-32001, agent.ErrTurnCrashLoop.Error()}

func bareCompact(blocks []promptBlock, rerun json.RawMessage) bool {
	if rerun != nil && string(rerun) != "false" && string(rerun) != "null" {
		return false
	}
	found := false
	for _, b := range blocks {
		if b.Type != "text" || b.Text == nil {
			return false
		}
		value := strings.Trim(*b.Text, " \t\r\n")
		if value == "" {
			continue
		}
		if found || value != "/compact" {
			return false
		}
		found = true
	}
	return found
}

// AvailableCommands lists slash commands an editor can send in a prompt.
func AvailableCommands() []map[string]any {
	return []object{{"name": "compact", "description": "Summarize context into a fresh window"}}
}

func (s *server) commands() error {
	return s.update(s.active.a.Session.ID(), object{"sessionUpdate": "available_commands_update", "availableCommands": AvailableCommands()})
}

// An editor connection retains its last successfully activated workspace,
// including between closing one session and opening the next.
func (s *server) sessionWorkspace(raw json.RawMessage) (string, *rpcError) {
	var cwd string
	if raw == nil || string(raw) == "null" {
		if s.workspaceRoot != "" {
			return s.workspaceRoot, nil
		}
		var err error
		cwd, err = os.Getwd()
		if err != nil {
			return "", &rpcError{-32603, err.Error()}
		}
	} else if json.Unmarshal(raw, &cwd) != nil {
		return "", &rpcError{-32602, "cwd must be a string"}
	}
	if !filepath.IsAbs(cwd) {
		return "", &rpcError{-32602, "cwd must be an absolute path"}
	}
	cwd, err := filepath.EvalSymlinks(cwd)
	if err == nil {
		if info, err := os.Stat(cwd); err == nil && info.IsDir() {
			return cwd, nil
		}
	}
	return "", &rpcError{-32602, "cwd must name an existing directory"}
}

type openSessionParams struct {
	imageWindow, systemPrompt, nestedPrompt, promptMode json.RawMessage
	hooks                                               *observerHooks
	sessionID                                           string
	cwd, servers                                        json.RawMessage
	profileServers                                      bool
}

func parseOpenSessionParams(raw json.RawMessage, restore bool) (openSessionParams, *rpcError) {
	var params openSessionParams
	if raw == nil {
		return params, &rpcError{-32602, "Missing params"}
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || fields == nil {
		return params, &rpcError{-32602, "Invalid hooks"}
	}
	var meta, fx map[string]json.RawMessage
	_ = json.Unmarshal(fields["_meta"], &meta)
	_ = json.Unmarshal(meta["fx"], &fx)
	var issue *rpcError
	params.hooks, issue = parseObserverHooks(fields["hooks"], fx["hooks"])
	if issue != nil {
		return params, issue
	}
	if restore {
		id := fields["sessionId"]
		if len(id) == 0 || id[0] != '"' || json.Unmarshal(id, &params.sessionID) != nil {
			return params, &rpcError{-32602, "Missing sessionId"}
		}
	} else {
		params.systemPrompt, params.nestedPrompt, params.promptMode = fields["systemPrompt"], fx["systemPrompt"], fields["systemPromptMode"]
	}
	params.imageWindow = fields["imageWindow"]
	params.cwd, params.servers = fields["cwd"], fields["mcpServers"]
	params.profileServers = string(fx["profileMcpServers"]) == "true"
	return params, nil
}

func (s *server) closeSession(raw json.RawMessage) (any, *rpcError) {
	if raw == nil {
		return nil, &rpcError{-32602, "Missing params"}
	}
	var fields map[string]json.RawMessage
	var id string
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["sessionId"], &id) != nil || id == "" {
		return nil, &rpcError{-32602, "Missing sessionId"}
	}
	if s.active == nil || s.active.a.Session.ID() != id {
		return nil, &rpcError{-32602, "Session is not active"}
	}
	if err := s.releaseSession(); err != nil {
		return nil, &rpcError{-32603, "Failed to close session cleanly"}
	}
	return object{}, nil
}

func (s *server) dispatch(ctx context.Context, p packet) (any, *rpcError) {
	if p.Method == "initialize" {
		if s.initialized {
			return nil, &rpcError{-32600, "Already initialized"}
		}
		var params object
		decoder := json.NewDecoder(bytes.NewReader(p.Params))
		decoder.UseNumber()
		if err := decoder.Decode(&params); err != nil {
			return nil, &rpcError{-32602, "Invalid initialize params"}
		}
		number, _ := params["protocolVersion"].(json.Number)
		version, err := number.Int64()
		if err != nil || version < 0 || version > 65535 {
			return nil, &rpcError{-32602, "Invalid initialize params"}
		}
		caps, _ := params["clientCapabilities"].(object)
		meta, _ := params["_meta"].(object)
		fx, _ := meta["fx"].(object)
		terminal, specified := fx["terminal"].(bool)
		lib, hasLib := caps["libfx"]
		embedded := specified && !terminal || !specified && hasLib && s.opts.NewKernel != nil
		var hostInstructions string
		var descriptors json.RawMessage
		if embedded && hasLib {
			fields, ok := lib.(object)
			if !ok {
				return nil, &rpcError{-32602, "Invalid libfx capabilities"}
			}
			if input, present := fields["instructions"]; present {
				hostInstructions, ok = input.(string)
				if !ok || len(hostInstructions) > 64<<10 {
					return nil, &rpcError{-32602, "Invalid initialize params"}
				}
			}
			if tools, present := fields["tools"]; present {
				descriptors, err = json.Marshal(tools)
				if err != nil {
					return nil, &rpcError{-32602, "Invalid libfx capabilities"}
				}
				if _, err = s.hostTools(descriptors, nil); err != nil {
					return nil, &rpcError{-32602, err.Error()}
				}
			}
		}
		launchCtx := ctx
		if s.input != nil && !s.embeddedClient {
			launchCtx = context.WithValue(ctx, launchInputKey{}, s.input)
			launchCtx = context.WithValue(launchCtx, launchCatalogKey{}, &s.initialCatalog)
		}
		if err := s.opts.Authenticate(launchCtx); err != nil {
			if errors.Is(err, context.Canceled) {
				return nil, &rpcError{-32800, "Request cancelled"}
			}
			var detail *provider.ModelOptionError
			if errors.As(err, &detail) {
				return detail, &rpcError{-32602, detail.Error()}
			}
			if errors.Is(err, provider.ErrUnknownConfiguredProvider) {
				return nil, &rpcError{-32603, "Failed to load startup state"}
			}
			return nil, &rpcError{-32600, err.Error()}
		}
		s.embeddedClient, s.hostInstructions, s.hostToolDescriptors = embedded, hostInstructions, descriptors
		elicitation, _ := caps["elicitation"].(object)
		if elicitation["form"] != nil {
			s.editorInput |= mcp.EditorForm
		}
		if elicitation["url"] != nil {
			s.editorInput |= mcp.EditorURL
		}
		sessionCaps, _ := caps["session"].(map[string]any)
		_, s.notices = sessionCaps["notices"].(map[string]any)
		requestedBatches, _ := fx["imageBatches"].(bool)
		s.imageBatches = s.embeddedClient && requestedBatches
		s.attachmentIDs = s.imageBatches && fx["attachmentIds"] == true
		s.initialized = true
		features := object{"steering": true}
		if s.embeddedClient {
			features["journalWriter"] = true
			if s.imageBatches {
				features["imageBatches"] = true
				if s.attachmentIDs {
					features["attachmentIds"] = true
				}
			}
		}
		return object{"protocolVersion": 1, "agentInfo": object{"name": "gx", "title": "gx", "version": s.opts.Version}, "agentCapabilities": object{"_meta": object{"fx": features}, "loadSession": true, "mcpCapabilities": object{"http": true, "sse": false, "acp": false}, "promptCapabilities": object{"image": true, "audio": false, "embeddedContext": true}, "sessionCapabilities": object{"systemPrompt": object{}, "list": object{}, "resume": object{}, "close": object{}}}, "authMethods": []any{}}, nil
	}
	if !s.initialized {
		return nil, &rpcError{-32600, "Not initialized. Call initialize first."}
	}
	if p.Method == "$/cancel_request" {
		if len(p.ID) > 0 {
			if s.active != nil && s.active.busy() {
				return nil, &rpcError{-32600, "Prompt already in progress"}
			}
			return nil, &rpcError{-32601, "Method not found"}
		}
		s.cancelRequest(p.Params)
		return nil, nil
	}
	if s.parked != nil && p.Method == "session/remove" {
		if s.active != nil && s.active.busy() {
			return nil, &rpcError{-32600, "Prompt already in progress"}
		}
		return s.removeMemory(p.Params)
	}
	kernel := p.Method == "libfx/new" && s.embeddedClient && s.opts.NewKernel != nil
	var kernelID string
	if kernel {
		var fields map[string]json.RawMessage
		if p.Params == nil {
			p.Params = json.RawMessage("{}")
		}
		if json.Unmarshal(p.Params, &fields) != nil || fields == nil {
			return nil, &rpcError{-32602, "Invalid sessionId"}
		}
		if id := fields["sessionId"]; id != nil && string(id) != "null" && (json.Unmarshal(id, &kernelID) != nil || !session.ValidEditorID(kernelID)) {
			return nil, &rpcError{-32602, "Invalid sessionId"}
		}
		p.Method = "session/new"
	}
	if p.Method == "session/close" {
		return s.closeSession(p.Params)
	}
	if s.active != nil && s.active.busy() {
		switch p.Method {
		case "session/list", "session/set_config_option":
			return nil, &rpcError{-32600, "Prompt already in progress"}
		}
	}
	if p.Method == "session/list" {
		return s.list(p.Params)
	}
	var a struct {
		ImageWindow                    json.RawMessage
		NamedImages, DeferInterrupt    bool
		JournalSeq, JournalTurn        uint64
		JournalModel                   string
		LastTurnID                     string
		Yielded                        bool
		JournalRecords                 [][]byte
		Checkpoint                     []byte
		CheckpointMeta                 json.RawMessage
		ID, Text                       string
		SessionID                      string
		Cwd                            json.RawMessage
		MCPServers                     json.RawMessage
		SystemPrompt, SystemPromptMode json.RawMessage
		Meta                           struct {
			FX struct {
				Journal                                           bool
				TurnID                                            json.RawMessage
				SystemPrompt                                      json.RawMessage
				YieldAt                                           int64
				ProfileMCPServers, Handoff, FollowUp, AfterCutoff bool
				Rerun, FreshOutput, ContinueRecovery              json.RawMessage
			}
		} `json:"_meta"`
		Prompt []promptBlock
	}
	var hooks *observerHooks
	var modeID *string
	var configID, configValue *string
	if p.Method == "session/new" || p.Method == "session/load" || p.Method == "session/resume" {
		params, issue := parseOpenSessionParams(p.Params, p.Method != "session/new")
		if issue != nil {
			return nil, issue
		}
		hooks = params.hooks
		a.SessionID, a.Cwd, a.MCPServers = params.sessionID, params.cwd, params.servers
		a.Meta.FX.ProfileMCPServers = params.profileServers
		a.ImageWindow = params.imageWindow
		a.SystemPrompt, a.Meta.FX.SystemPrompt, a.SystemPromptMode = params.systemPrompt, params.nestedPrompt, params.promptMode
	} else if p.Method == "session/set_mode" || p.Method == "session/cancel" || p.Method == "session/set_config_option" {
		if p.Params == nil {
			return nil, &rpcError{-32602, "Missing params"}
		}
		var fields map[string]json.RawMessage
		_ = json.Unmarshal(p.Params, &fields)
		_ = json.Unmarshal(fields["sessionId"], &a.SessionID)
		if p.Method == "session/set_config_option" {
			if fields == nil {
				return nil, &rpcError{-32602, "Params must be object"}
			}
			if json.Unmarshal(fields["configId"], &configID) != nil {
				configID = nil
			}
			if json.Unmarshal(fields["value"], &configValue) != nil {
				configValue = nil
			}
		} else if p.Method == "session/set_mode" {
			if json.Unmarshal(fields["modeId"], &modeID) != nil {
				modeID = nil
			}
		} else if s.embeddedClient {
			var meta map[string]json.RawMessage
			var fx map[string]json.RawMessage
			_ = json.Unmarshal(fields["_meta"], &meta)
			_ = json.Unmarshal(meta["fx"], &fx)
			a.Meta.FX.Handoff = string(fx["handoff"]) == "true"
		}
	} else {
		switch p.Method {
		case "session/prompt":
			var fields map[string]json.RawMessage
			_ = json.Unmarshal(p.Params, &fields)
			if v := s.active; v != nil && v.busy() {
				var meta, fx map[string]json.RawMessage
				_ = json.Unmarshal(fields["_meta"], &meta)
				_ = json.Unmarshal(meta["fx"], &fx)
				if v.compacting || string(fx["steer"]) != "true" {
					return nil, &rpcError{-32600, "Prompt already in progress"}
				}
			}
			if p.Params == nil {
				return nil, &rpcError{-32602, "Missing params"}
			}
			_ = json.Unmarshal(fields["sessionId"], &a.SessionID)
		case "libfx/handoff":
			if !s.embeddedClient {
				return nil, &rpcError{-32601, "Method not found"}
			}
			var fields map[string]json.RawMessage
			if json.Unmarshal(p.Params, &fields) != nil || fields == nil {
				return nil, &rpcError{-32602, "Invalid libfx handoff params"}
			}
			v := s.active
			if json.Unmarshal(fields["sessionId"], &a.SessionID) != nil || v == nil || a.SessionID != v.a.Session.ID() {
				return nil, &rpcError{-32602, "Unknown libfx session"}
			}
			if v.busy() && !v.compacting && v.steering != nil {
				v.steering.requestHandoff(v.cancel)
			}
			return json.RawMessage("null"), nil
		case "libfx/checkpoint", "libfx/snapshot", "libfx/restore", "libfx/restore_snapshot", "libfx/yield", "libfx/steer", "libfx/interrupt_steer", "libfx/withdraw", "libfx/follow_up":
			if !s.embeddedClient {
				return nil, &rpcError{-32601, "Method not found"}
			}
			if len(p.Params) > 0 && json.Unmarshal(p.Params, &a) != nil {
				return nil, &rpcError{-32602, "Invalid params"}
			}
		default:
			if s.active != nil && s.active.busy() {
				return nil, &rpcError{-32600, "Prompt already in progress"}
			}
			return nil, &rpcError{-32601, "Method not found"}
		}
	}
	switch p.Method {
	case "session/new", "session/resume", "session/load":
		var window session.ImageWindow
		if s.embeddedClient {
			var issue *rpcError
			window, issue = imageWindow(a.ImageWindow)
			if issue != nil {
				return nil, issue
			}
		}
		var prompt string
		if p.Method == "session/new" {
			var err error
			prompt, err = clientInstructions(a.SystemPrompt, a.Meta.FX.SystemPrompt, a.SystemPromptMode)
			if err != nil {
				return nil, &rpcError{-32602, err.Error()}
			}
		}
		cwd, issue := s.sessionWorkspace(a.Cwd)
		if issue != nil {
			return nil, issue
		}
		servers, err := mcp.ParseEditorServers(a.MCPServers)
		if err != nil {
			return nil, &rpcError{-32602, err.Error()}
		}
		id := ""
		if p.Method != "session/new" {
			id = a.SessionID
			if id == "" {
				return nil, &rpcError{-32602, "Session not found"}
			}
		}
		if s.opts.Storage == "" {
			return nil, &rpcError{-32603, "Session store not available"}
		}
		startingMode := s.permissionMode
		if s.opts.StartingMode != nil {
			hostMode := ""
			if s.embeddedClient {
				hostMode = s.permissionMode
			}
			mode, err := s.opts.StartingMode(hostMode, cwd)
			if err != nil {
				return nil, &rpcError{-32602, err.Error()}
			}
			startingMode = mode
		}
		reloadInPlace := false
		workspaceOnly := !a.Meta.FX.ProfileMCPServers
		inventory, _ := mcp.SnapshotInventory(s.opts.Storage, cwd, servers, workspaceOnly)
		v := s.active
		if s.opts.HostWorkspace != "" && cwd != s.opts.HostWorkspace {
			return nil, &rpcError{-32602, "session workspace differs from the host workspace"}
		}
		if v != nil && id == v.a.Session.ID() && cwd != v.a.Workspace.Root {
			// The new agent needs the same session's writer lock. Reopening preserves reports owed by its children.
			if err := s.endSession("other", nil); err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
			v = nil
		}
		if v != nil && !v.kernel && id == v.a.Session.ID() {
			if inventory != nil && v.a.MCP != nil && v.a.MCP.EditorInventory != nil {
				s.stopPrompt(agent.ErrEditorReconnect)
				reloadInPlace = v.a.EditorChildrenWorking() && v.a.MCP.Configured()
				count, err := v.a.InterruptEditorApprovalWaits()
				if err != nil {
					return nil, &rpcError{-32603, err.Error()}
				}
				if count > 0 {
					s.trace.Line("acp", "event=reload_interrupted_approval_waits session=%s count=%d reason=approval_reaches_no_client", id, count)
				}
			} else {
				s.stopPrompt(nil)
				if err := v.a.CloseEditorChildren(nil); err != nil {
					return nil, &rpcError{-32603, err.Error()}
				}
			}
			if err := s.configureHostTools(v.a, s.hostToolDescriptors); err != nil {
				return nil, &rpcError{-32602, err.Error()}
			}
		} else {
			run, err := s.openEditor(ctx, cwd, id, kernel, kernelID)
			if err != nil {
				var detail *provider.ModelOptionError
				if errors.As(err, &detail) {
					return detail, &rpcError{-32602, detail.Error()}
				}
				if errors.Is(err, provider.ErrConnectionChanged) || errors.Is(err, provider.ErrConnectionRemoved) {
					return nil, &rpcError{-32600, err.Error()}
				}
				if errors.Is(err, session.ErrInvalidClientPrompt) {
					return nil, &rpcError{-32603, session.ErrInvalidClientPrompt.Error()}
				}
				if id != "" && errors.Is(err, session.ErrChildSession) {
					return nil, &rpcError{-32602, session.ErrChildSession.Error()}
				}
				if id != "" && errors.Is(err, filelock.ErrBusy) {
					return nil, &rpcError{-32603, "Session is busy"}
				}
				if id != "" && (errors.Is(err, os.ErrNotExist) || errors.Is(err, session.ErrInvalidSessionID) || errors.Is(err, session.ErrMovedFilesUnavailable) || errors.Is(err, session.ErrInvalidFXSetting)) {
					return nil, &rpcError{-32602, "Session not found"}
				}
				var load *session.LoadError
				if errors.As(err, &load) {
					return nil, &rpcError{-32603, load.Error()}
				}
				return nil, &rpcError{-32602, err.Error()}
			}
			savedPrompt, err := run.Session.ClientPrompt()
			if err != nil {
				run.Session.Close()
				return nil, &rpcError{-32603, err.Error()}
			}
			if prompt != "" {
				savedPrompt = prompt
				if err := run.Session.SetClientPrompt(prompt); err != nil {
					run.Session.Close()
					return nil, &rpcError{-32603, err.Error()}
				}
			}
			run.EditorInstructions = composeInstructions(s.hostInstructions, savedPrompt)
			if err := s.configureHostTools(run, s.hostToolDescriptors); err != nil {
				run.Session.Close()
				return nil, &rpcError{-32602, err.Error()}
			}
			run.EmbeddedClient = s.embeddedClient
			v = &active{a: run, kernel: kernel}
			if issue := s.prepareSessionModel(ctx, v, p.Method == "session/new"); issue != nil {
				run.Session.Close()
				return nil, issue
			}
			if err := s.releaseSession(); err != nil {
				run.Session.Close()
				return nil, &rpcError{-32603, err.Error()}
			}
			id = run.Session.ID()
			if !kernel {
				delete(s.parked, id)
			}
			run.ObserveChild = s.childObserver(v)
			s.active = v
			s.workspaceRoot = run.Workspace.Root
		}
		if !s.embeddedClient {
			if err := v.a.Session.OpenEditor(); err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
		}
		v.a.Session.SetImageWindow(window)
		s.permissionMode = startingMode
		if s.permissionMode != "" && s.permissionMode != v.a.PermissionMode() {
			if err := v.a.SetPermissionMode(s.permissionMode); err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
		}
		if p.Method == "session/load" {
			if err := s.replay(v.a.Session); err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
		}
		if v.a.MCP == nil {
			v.a.MCP = new(mcp.Runtime)
		} else if !reloadInPlace {
			v.a.MCP.Close()
		}
		if s.editorInput != 0 {
			v.a.MCP.EditorInput = s.editorInput
			v.a.MCP.Confirm = s.editorElicitation(id)
		}
		v.a.MCP.EditorServers = servers
		v.a.MCP.WorkspaceOnly = workspaceOnly
		v.inventory.Replace(servers, workspaceOnly, inventory)
		v.a.MCP.EditorInventory = nil
		if inventory != nil {
			v.a.MCP.EditorInventory = &v.inventory
		}
		if reloadInPlace {
			s.trace.Line("acp", "event=reload_mcp_in_place session=%s reason=subagents_working", id)
			if _, err := v.a.MCP.Refresh(ctx, s.opts.Storage, v.a.Workspace.LaunchDirectory); err != nil {
				return nil, &rpcError{-32603, "MCP servers could not be reloaded: " + err.Error()}
			}
		}
		if p.Method != "session/new" {
			if err := s.reportUndelivered(v.a.Session); err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
			if err := s.sessionInfo(v.a.Session); err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
			if err := s.commands(); err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
		}
		modes, options := s.configOptions(ctx, v)
		result := object{"modes": modes, "configOptions": options}
		v.hooks.Store(hooks)
		if hooks != nil {
			result["_meta"] = object{"fx": object{"hooksVersion": 1}}
		}
		if p.Method == "session/new" {
			result["sessionId"] = id
		}
		return result, nil
	}
	v := s.active
	if v == nil {
		return nil, &rpcError{-32602, "No active session"}
	}
	if a.SessionID == "" {
		return nil, &rpcError{-32602, "Missing sessionId"}
	}
	if v.a.Session.ID() != a.SessionID {
		return nil, &rpcError{-32602, "Session is not active"}
	}
	if p.Method == "session/prompt" && v.busy() {
		if issue := v.steering.enqueue(p); issue != steeringClosed {
			return nil, issue
		}
		// A finishing prompt already closed its input. Start this as the next turn.
		s.workers.Wait()
	}
	if p.Method == "session/prompt" && json.Unmarshal(p.Params, &a) != nil {
		return nil, &rpcError{-32602, "Invalid params"}
	}
	if p.Method == "libfx/checkpoint" || p.Method == "libfx/snapshot" || p.Method == "libfx/restore" || p.Method == "libfx/restore_snapshot" {
		if v.busy() {
			return nil, &rpcError{-32600, "Session is busy"}
		}
		if p.Method == "libfx/restore" || p.Method == "libfx/restore_snapshot" {
			var turns int
			restore := v.a.Session.RestoreEngineCheckpointWithImages
			if p.Method == "libfx/restore_snapshot" {
				restore = func(data []byte, readImage func(string) ([]byte, error)) error {
					var err error
					turns, err = v.a.Session.OpenJournal(data, a.JournalRecords, readImage)
					return err
				}
			}
			if err := restore(a.Checkpoint, s.opts.ReadCheckpointImage); err != nil {
				var image *session.CheckpointImageError
				if p.Method == "libfx/restore_snapshot" && errors.As(err, &image) {
					if image.Mismatch {
						return nil, &rpcError{-32012, image.Digest}
					}
					return nil, &rpcError{-32011, image.Digest}
				}
				if errors.Is(err, session.ErrNewerEngineFormat) {
					return nil, &rpcError{-32010, err.Error()}
				}
				return nil, &rpcError{-32602, err.Error()}
			}
			result := object{}
			if p.Method == "libfx/restore_snapshot" {
				result["turns"] = turns
				if err := s.sessionInfo(v.a.Session); err != nil {
					return nil, &rpcError{-32603, err.Error()}
				}
			}
			if meta := v.a.Session.RestoredCheckpointMeta(); meta != (session.CheckpointMeta{}) {
				result["checkpointMeta"] = meta
			}
			return result, nil
		}
		meta, err := session.ParseCheckpointMeta(a.CheckpointMeta)
		if err != nil {
			return nil, &rpcError{-32602, "Invalid libfx checkpoint meta"}
		}
		if p.Method == "libfx/snapshot" {
			data, err := v.a.Session.JournalSnapshot(a.JournalSeq, a.JournalTurn, a.LastTurnID, a.Yielded, meta, a.JournalModel, a.NamedImages)
			if err != nil {
				return nil, &rpcError{-32603, err.Error()}
			}
			return object{"snapshot": data}, nil
		}
		encode := v.a.Session.EngineCheckpointWithMeta
		if a.NamedImages {
			encode = v.a.Session.EngineCheckpointWithImageRefs
		}
		data, err := encode(meta)
		if err != nil {
			return nil, &rpcError{-32603, err.Error()}
		}
		return object{"checkpoint": data}, nil
	}
	if p.Method == "libfx/yield" {
		if v.busy() {
			v.yieldRequested.Store(true)
		}
		return object{}, nil
	}
	if p.Method == "libfx/steer" || p.Method == "libfx/withdraw" || p.Method == "libfx/interrupt_steer" {
		if !observerTurnID.MatchString(a.ID) {
			return nil, &rpcError{-32602, "Invalid steering ID"}
		}
		if p.Method == "libfx/interrupt_steer" {
			if v.busy() && v.steering != nil {
				v.steering.interruptPending(a.ID)
			}
			return object{}, nil
		}
		if p.Method == "libfx/withdraw" {
			if !v.busy() || v.steering == nil {
				return object{"result": "already_placed"}, nil
			}
			return v.steering.withdraw(a.ID)
		}
		if !v.busy() || v.steering == nil || v.compacting {
			return nil, &rpcError{-32600, "No active prompt for steering"}
		}
		if a.Text == "" || len(a.Text) > 64<<10 {
			return nil, &rpcError{-32602, "Invalid steering text"}
		}
		if issue := v.steering.add(steer{text: a.Text, inputID: a.ID, deferInterrupt: a.DeferInterrupt}); issue != nil {
			return nil, issue
		}
		if a.DeferInterrupt {
			return object{"id": a.ID, "interruptPending": true}, nil
		}
		return object{"id": a.ID}, nil
	}
	if p.Method == "libfx/follow_up" {
		if !observerTurnID.MatchString(a.ID) || a.Text == "" || len(a.Text) > 64*1024 {
			return nil, &rpcError{-32602, "Invalid follow-up"}
		}
		if err := v.a.Session.QueueFollowUp(session.FollowUp{ID: a.ID, Text: a.Text}); err != nil {
			return nil, &rpcError{-32603, err.Error()}
		}
		return object{"id": a.ID}, nil
	}
	if p.Method == "session/cancel" {
		if v.busy() && v.cancel != nil {
			if s.embeddedClient && a.Meta.FX.Handoff {
				v.cancel(agent.ErrSessionClosing)
			} else {
				v.cancel(agent.ErrEditorPromptCancelled)
			}
		}
		return json.RawMessage("null"), nil
	}
	switch p.Method {
	case "session/set_mode", "session/set_config_option":
		if p.Method == "session/set_config_option" {
			if configID == nil {
				return nil, &rpcError{-32602, "Missing configId"}
			}
			if configValue == nil {
				return nil, &rpcError{-32602, "Missing value"}
			}
			if *configID != "mode" {
				if detail, issue := s.selectConfig(ctx, v, *configID, *configValue); issue != nil {
					if detail != nil {
						return detail, issue
					}
					return nil, issue
				}
				_, options := s.configOptions(ctx, v)
				return object{"configOptions": options}, nil
			}
			modeID = configValue
		}
		if modeID == nil {
			return nil, &rpcError{-32602, "Missing modeId"}
		}
		mode := *modeID
		if !profile.ValidMode(mode) {
			return nil, &rpcError{-32602, "Unknown mode"}
		}
		if issue := s.checkConfigChange(ctx, v, "permissions", "permission_mode", v.a.PermissionMode(), mode); issue != nil {
			return nil, issue
		}
		if err := v.a.SetPermissionMode(mode); err != nil {
			return nil, &rpcError{-32603, err.Error()}
		}
		s.permissionMode = mode
		if v.a.Profile != "" && !s.embeddedClient {
			_ = profile.SavePermissionMode(v.a.Profile, mode)
		}
		if p.Method == "session/set_config_option" {
			_, opts := s.configOptions(ctx, v)
			return object{"configOptions": opts}, nil
		}
		return json.RawMessage("null"), nil
	}
	var resources []string
	var images []model.Image
	var imagePositions []int
	var parts []string
	for _, b := range a.Prompt {
		if b.Type == "image" {
			img, issue := b.image(s.embeddedClient, p.images)
			if issue != nil {
				return nil, issue
			}
			imagePositions = append(imagePositions, len(parts))
			parts = append(parts, "")
			images = append(images, img)
			continue
		}
		if b.URI != "" {
			resources = append(resources, b.URI)
		}
		if b.Text != nil {
			text := *b.Text
			if b.URI != "" {
				text = "File: " + b.URI + "\n" + text
			}
			parts = append(parts, text)
		}
	}
	images = v.a.Session.NumberAttachments(images)
	for i, pos := range imagePositions {
		parts[pos] = images[i].Placeholder()
		if images[i].Base64 == "" && images[i].SourceRef != "" {
			images[i].Name = fmt.Sprintf("inline://image-%d", images[i].ID)
		}
	}
	// fx inserts a separator only after accumulated nonempty content.
	for len(parts) > 0 && parts[0] == "" {
		parts = parts[1:]
	}
	prompt := strings.Join(parts, "\n")
	recovery := string(a.Meta.FX.ContinueRecovery) == "true"
	if a.Meta.FX.FollowUp {
		next := v.a.Session.FollowUpByID(clientTurnID(a.Meta.FX.TurnID))
		if !s.embeddedClient || recovery || len(a.Prompt) != 0 || next.ID == "" {
			return nil, &rpcError{-32602, "Missing or invalid follow-up"}
		}
		prompt = next.Text
	}
	if recovery {
		if prompt != "" {
			return nil, &rpcError{-32602, "Recovery continuation cannot include a new prompt"}
		}
		if !v.a.Session.HasPendingTurn() {
			return nil, &rpcError{-32602, "No interrupted turn to resume"}
		}
	} else if prompt == "" {
		return nil, &rpcError{-32602, "Empty prompt"}
	}
	// Only embedded hosts settle ambiguous calls. Editors continue with the
	// saved uncertainty receipt, including when they send a rerun hint.
	var rerun []string
	if recovery && s.embeddedClient && len(a.Meta.FX.Rerun) > 0 {
		if json.Unmarshal(a.Meta.FX.Rerun, &rerun) != nil {
			return nil, &rpcError{-32602, "Invalid recovery rerun list"}
		}
		eligible := map[string]bool{}
		for _, op := range v.a.Session.AmbiguousCalls() {
			eligible[op.Call.ID] = true
		}
		for _, id := range rerun {
			if !eligible[id] {
				return nil, &rpcError{-32602, "Expected distinct running calls from the open turn"}
			}
			delete(eligible, id)
		}
	}
	compact := !recovery && string(a.Meta.FX.FreshOutput) != "true" && bareCompact(a.Prompt, a.Meta.FX.Rerun)
	v.compacting = compact
	steering := &editorSteering{promptID: p.ID, saved: v.a.Session}
	steering.turnID = clientTurnID(a.Meta.FX.TurnID)
	if s.embeddedClient && recovery {
		for _, held := range v.a.Session.HostSteers() {
			if held.TurnID == steering.turnID {
				steering.pending = append(steering.pending, steer{inputID: held.ID, text: held.Text})
				steering.bytes += len(held.Text)
			}
		}
	}
	v.yieldRequested.Store(false)
	v.steering = steering
	v.a.PlaceSteering = func(partial string) (bool, error) { return steering.place(s, v, partial) }
	journalCtx := ctx
	var stopJournal context.CancelFunc
	if s.embeddedClient && a.Meta.FX.Journal {
		journalCtx, stopJournal = context.WithCancel(ctx)
	}
	v.stopJournal = stopJournal
	turn, cancel := context.WithCancelCause(ctx)
	v.cancel = cancel
	done := make(chan struct{})
	v.done = done
	s.workers.Add(1)
	go func() {
		defer s.workers.Done()
		defer cancel(nil)
		if stopJournal != nil {
			defer stopJournal()
		}
		var usage model.Usage
		var contextUsed uint64
		v.a.HookNotice = func(severity, text string) {
			text = plainEditorText(text)
			data := object{"sessionUpdate": "notice", "severity": severity, "title": text}
			if !s.notices {
				data = object{"sessionUpdate": "agent_message_chunk", "messageId": newMessageID(), "content": object{"type": "text", "text": text}}
			}
			s.update(v.a.Session.ID(), data)
		}
		v.a.ReportModelUsage = func(u *model.Usage) {
			usage.Add(u)
			if u.Input != nil && u.Output != nil && *u.Input >= 0 && *u.Output >= 0 {
				contextUsed = uint64(*u.Input) + uint64(*u.Output)
			}
		}
		var err error
		var issue *rpcError
		if s.embeddedClient {
			v.a.BeginSteerableReply = steering.beginReply
			v.a.ShouldYield = func() bool {
				return v.yieldRequested.Load() || a.Meta.FX.YieldAt > 0 && time.Now().UnixMilli() >= a.Meta.FX.YieldAt
			}
			v.a.ClientFollowUp = a.Meta.FX.FollowUp
			v.a.ResumeAfterCutoff = recovery && a.Meta.FX.AfterCutoff
			v.a.ClientTurnID = clientTurnID(a.Meta.FX.TurnID)
		}
		journalStarted := recovery
		if s.embeddedClient && a.Meta.FX.Journal {
			v.a.Journal = func(kind string, data any) error {
				if kind == "turn_progress" || kind == "compacted_progress" {
					journalStarted = true
				}
				return s.appendJournal(turn, v.a.Session.ID(), kind, data)
			}
		}
		// Explicit models skip startup selection. Give credits the remaining
		// startup budget before choosing side models, preserving the user's model.
		if client, ok := v.a.Provider.(*provider.Client); ok && client.Protocol == "gateway" && client.Connection == nil {
			s.opts.GatewayStartup.EditorModel(turn, client, v.catalog)
		}
		observer := s.beginObservedTurn(v, a.Meta.FX.TurnID, prompt, recovery)
		if observer != nil {
			v.a.Observer = observer
		}
		if turn.Err() != nil {
			err = turn.Err()
		} else if compact {
			issue = s.compact(turn, v)
		} else {
			err = s.prompt(turn, v, prompt, images, resources, recovery, rerun...)
		}
		v.a.ReportModelUsage = nil
		if observer != nil {
			v.a.Observer = nil
			outcome := "completed"
			switch {
			case turn.Err() != nil:
				outcome = "cancelled"
			case errors.Is(err, agent.ErrTurnYielded):
				outcome = "yielded"
			case err != nil || issue != nil:
				outcome = "failed"
			}
			observer.End(outcome)
		}
		reason := "end_turn"
		switch {
		case turn.Err() != nil:
			issue = nil
			reason = "cancelled"
		case errors.Is(err, agent.ErrTurnYielded):
			reason = "yielded"
		case errors.Is(err, agent.ErrTurnCrashLoop):
			issue = crashLoopError
		case errors.Is(err, agent.ErrPromptBlocked):
			reason = "refusal"
		case errors.Is(err, agent.ErrStepLimit):
			reason = "max_turn_requests"
		case errors.Is(err, model.ImageCapabilityUnavailable), errors.Is(err, model.NativeImageUnavailable):
			issue = &rpcError{-32602, "Image prompts are unavailable for the selected model"}
		case errors.Is(err, model.ErrOutputLimit):
			reason = "max_tokens"
		case err != nil:
			failure, fromProvider := err.(*agent.ProviderTurnError)
			var classified interface{ FailureKind() string }
			var retry *model.RetryFailure
			filtered := errors.As(err, &retry) && retry.Cause == "content_filter"
			if fromProvider && filtered {
				s.update(v.a.Session.ID(), object{"sessionUpdate": "agent_message_chunk", "messageId": newMessageID(), "content": object{"type": "text", "text": "Blocked by the content filter. Change your request and send it again."}})
			}
			// An explicit Gateway error finish can reject a partially
			// streamed tool call. Report the stream failure as an RPC error,
			// while an HTTP rejection before streaming remains a refusal.
			var stream *provider.GatewayStreamFailure
			rejectedStream := errors.Is(err, model.ErrRequestRejected) && errors.As(err, &stream) && stream.ErrorFinish
			refused := filtered || !rejectedStream && errors.As(err, &classified)
			switch {
			case fromProvider && refused && failure.Kept:
				reason = "end_turn"
			case fromProvider && refused:
				if client, ok := v.a.Provider.(*provider.Client); ok && client.HostCredentials && !filtered {
					s.update(v.a.Session.ID(), object{"sessionUpdate": "agent_message_chunk", "messageId": newMessageID(), "content": object{"type": "text", "text": plainEditorText(failure.Error())}})
				}
				reason = "refusal"
			default:
				issue = &rpcError{-32603, err.Error()}
			}
		}
		explicitCancel := errors.Is(context.Cause(turn), agent.ErrEditorPromptCancelled)
		cancelledFollowUp := explicitCancel && v.a.ClientFollowUp && !journalStarted
		if cancelledFollowUp {
			if err := v.a.Session.CancelFollowUp(v.a.ClientTurnID); err != nil {
				issue = &rpcError{-32603, err.Error()}
			}
		}
		if v.a.Journal != nil {
			// The final append returns unused steering to the durable queue.
			// Stop accepting changes before the host records that boundary.
			steering.mu.Lock()
			steering.closed = true
			steering.mu.Unlock()
			var journalErr error
			_, pending, last := v.a.Session.ClientTurns()
			if cancelledFollowUp {
				// Before first progress, no placement record consumes this input.
				journalErr = s.appendJournal(journalCtx, v.a.Session.ID(), "input_withdrawn", object{"id": v.a.ClientTurnID})
			} else if reason == "yielded" {
				journalErr = v.a.Journal("turn_yielded", nil)
			} else if journalStarted && !pending && !errors.Is(context.Cause(turn), agent.ErrSessionClosing) {
				// An explicit cancellation can still close a turn. Its final store
				// acknowledgement belongs to the connection even after turn cancellation.
				kind := "turn_progress_cleared"
				var data json.RawMessage
				if last == v.a.ClientTurnID {
					kind = "turn_committed"
					data, journalErr = v.a.Session.JournalTurn(false, "", 0)
				}
				if journalErr == nil {
					journalErr = s.appendJournal(journalCtx, v.a.Session.ID(), kind, data)
				}
			}
			v.a.Journal = nil
			if journalErr != nil {
				issue = &rpcError{-32603, journalErr.Error()}
			}
		}
		if explicitCancel && v.recoveryVisible {
			v.a.RetryStatus(model.RetryStatus{})
		}
		if s.embeddedClient || (issue == nil && (reason != "cancelled" || explicitCancel)) {
			s.sessionInfo(v.a.Session)
		}
		if window, ok := v.a.Provider.(interface{ ContextWindow() uint32 }); ok && contextUsed > 0 && window.ContextWindow() > 0 {
			s.update(v.a.Session.ID(), object{"sessionUpdate": "usage_update", "used": contextUsed, "size": window.ContextWindow()})
		}
		v.a.PlaceSteering = nil
		v.a.BeginSteerableReply = nil
		v.a.ShouldYield = nil
		absorbed, dropped, dropIssue := steering.finish(reason == "yielded" || errors.Is(context.Cause(turn), agent.ErrSessionClosing))
		close(done)
		s.reply(p.ID, object{"stopReason": reason, "usage": promptUsage(usage)}, issue)
		for _, id := range absorbed {
			s.reply(id, steeringOutcome(reason, "absorbed"), issue)
		}
		for _, msg := range dropped {
			if dropIssue != nil {
				s.reply(msg.id, nil, dropIssue)
			} else if reason == "cancelled" {
				s.reply(msg.id, steeringOutcome(reason, "dropped"), nil)
			} else {
				s.reply(msg.id, nil, undeliveredSteer())
			}
		}
	}()
	return nil, nil
}

// Decode exact ACP field names. Struct decoding accepts case variants and
// merges duplicate fields, which can turn an ambiguous reply into approval.
func permissionAnswer(raw json.RawMessage, sessionOffered bool) string {
	var result object
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 256) || json.Unmarshal(raw, &result) != nil {
		return "no"
	}
	outcome, _ := result["outcome"].(object)
	if outcome["outcome"] == "selected" {
		switch outcome["optionId"] {
		case "allow_once":
			return "yes"
		case "allow_always":
			if sessionOffered {
				return "session"
			}
		}
	}
	return "no"
}

func promptUsage(usage model.Usage) map[string]int64 {
	out := map[string]int64{}
	for name, value := range map[string]*int64{"inputTokens": usage.Input, "outputTokens": usage.Output, "cacheReadTokens": usage.CacheRead, "cacheWriteTokens": usage.CacheWrite, "reasoningTokens": usage.Reasoning} {
		if value != nil {
			out[name] = *value
		}
	}
	return out
}

func modeOptions(current string) (object, []object) {
	modes := profile.ModeChoices()
	var options []object
	for _, m := range modes {
		options = append(options, object{"value": m.ID, "name": m.Name, "description": m.Description, "_meta": object{"fx": object{"permissionMode": m.PermissionLabel}}})
	}
	return object{"currentModeId": current, "availableModes": modes}, []object{{"id": "mode", "category": "mode", "name": "Session Mode", "description": "Controls how the agent requests permission", "type": "select", "currentValue": current, "options": options}}
}
func (s *server) compact(ctx context.Context, v *active) *rpcError {
	a := v.a
	a.Print = func(string) {}
	if c, ok := a.Provider.(*provider.Client); ok && model.FromOpenAIOrAnthropic(c.Model) {
		notice := fmt.Sprintf("Compaction can drop the saved thinking of %s, so the next reply may miss some context. Stop this prompt to cancel.", c.Model)
		old := a.CompactionProgress
		defer func() { a.CompactionProgress = old }()
		a.CompactionProgress = func(stage agent.CompactionStage, n int) {
			if old != nil {
				old(stage, n)
			}
			if stage == agent.CompactionStarted {
				data := object{"sessionUpdate": "notice", "severity": "info", "title": notice}
				if !s.notices {
					data = object{"sessionUpdate": "agent_message_chunk", "messageId": newMessageID(), "content": object{"type": "text", "text": notice}}
				}
				s.update(a.Session.ID(), data)
			}
		}
	}
	changed, err := a.Compact(ctx, "")
	if errors.Is(err, agent.ErrCompactHookBlocked) {
		return &rpcError{-32600, err.Error()}
	}
	if err != nil {
		return &rpcError{-32603, "Compaction failed. Try /compact again."}
	}
	if !changed {
		return &rpcError{-32600, "No context to compact."}
	}
	return nil
}

func (s *server) prompt(ctx context.Context, v *active, text string, images []model.Image, resources []string, recovery bool, rerun ...string) error {
	a := v.a
	a.DiscardUnansweredPrompt = true
	id := a.Session.ID()
	update := func(data object) {
		s.update(id, data)
	}
	a.RetryStatus = func(status model.RetryStatus) {
		var recovery any
		if status.State != "" {
			recovery = status
		} else if !v.recoveryVisible {
			return
		}
		v.recoveryVisible = status.State != ""
		update(object{"sessionUpdate": "session_info_update", "_meta": object{"fx": object{"modelResponseRecovery": recovery}}})
	}
	a.Print = func(string) {}
	output := &editorText{update: update, breaks: 2}
	a.AssistantText = func(text string) { output.chunk(text, false) }
	a.AssistantTextDone = output.finish
	a.ReasoningSummary = func(text string) {
		update(object{"sessionUpdate": "agent_thought_chunk", "content": object{"type": "text", "text": text}})
	}
	publishNotice := func(text string) {
		if s.notices {
			output.finish()
			text = plainEditorText(text)
			title := strings.Trim(strings.TrimPrefix(text, "[context]"), " \t\r\n")
			if title == "" {
				title = strings.Trim(text, " \t\r\n")
			}
			if title != "" {
				update(object{"sessionUpdate": "notice", "severity": "info", "title": title})
			}
		} else {
			output.chunk(text, true)
		}
	}
	a.TurnFailureText = func(cause error, text string) {
		if errors.Is(cause, model.ErrOutputLimit) {
			const warning = "The response hit the provider's length limit and may be incomplete."
			if s.notices {
				update(object{"sessionUpdate": "notice", "severity": "warning", "title": warning})
			} else {
				output.chunk(warning, true)
				output.chunk("\n\n", true)
			}
		}
		id := newMessageID()
		for _, part := range []string{plainEditorText(text), "\n"} {
			update(object{"sessionUpdate": "agent_message_chunk", "messageId": id, "content": object{"type": "text", "text": part}})
		}
	}
	a.OperationalNotice = func(text string) {
		publishNotice(text)
		if !s.notices {
			output.chunk("\n", true)
		}
	}
	if a.HostInstructions != nil {
		a.UltrafastWarning = func(text string) { output.chunk(text+"\n", true) }
	}
	a.RestartAnswer = func(int) {
		publishNotice("\n\n↻ Restarted the answer\n\n")
	}
	a.ContextNotice = func(text string) {
		if _, seen := v.contextNotices.LoadOrStore(text, struct{}{}); !seen {
			publishNotice(text)
		}
	}
	if a.MCP != nil {
		a.MCP.InputNotice = publishNotice
		a.MCP.Notice = a.ContextNotice
	}
	a.MCPProgress = func(callID, text string) {
		update(object{"sessionUpdate": "tool_call_update", "toolCallId": callID, "status": "in_progress",
			"content": []object{{"type": "content", "content": object{"type": "text", "text": plainEditorText(text)}}}})
	}
	a.NewShellOutput = func() workspace.ShellOutputObserver {
		return &shellOutputProgress{update: update, tails: make(map[string][2]string)}
	}
	a.ChildReportDelivered = func(callID, text string) {
		update(object{"sessionUpdate": "tool_call_update", "toolCallId": callID, "status": "completed",
			"content": []object{{"type": "content", "content": object{"type": "text", "text": text}}}})
	}
	a.ToolExecuting = func(c model.Call) {
		update(object{"sessionUpdate": "tool_call_update", "toolCallId": c.ID, "status": "in_progress"})
	}
	a.ToolEvent = func(c model.Call, target, status, result string, _ *session.EditSummary) {
		card := toolUpdate(c, status, result)
		// SDK tool_end consumers need the search result behind the editor summary.
		if a.HostTools != nil && c.Name == "web_search" && c.HostedName != "" && status == "completed" {
			card["content"] = []object{{"type": "content", "content": object{"type": "text", "text": result}}}
		}
		if card["name"] == "read_tool_result" {
			nameOutputSource(card, a.Session.Operations(), a.Workspace.Root)
		}
		if c.Name == "shell" && status != "started" {
			if command := a.Session.CommandResult(c.ID); command != nil {
				card["command_result"] = command
			}
		}
		update(card)
	}
	a.Confirm = func(ctx context.Context, p agent.ApprovalPrompt) (answer string, err error) {
		seq := s.sequence.Add(1)
		key := fmt.Sprint(seq)
		ch := make(chan packet, 1)
		s.pending.Store(key, outboundReply{ch: ch})
		defer s.pending.Delete(key)
		card := toolUpdate(p.Call, "started", "")
		if p.AgentName != "" {
			card["title"] = p.AgentName + ": " + p.Call.Name
			if err := s.update(id, card); err != nil {
				return "", err
			}
			defer func() {
				status, result := "denied", "The parent's check refused this call."
				if err == nil && (answer == "yes" || answer == "session") {
					status, result = "completed", "The parent's check allowed this call."
				}
				update(toolUpdate(p.Call, status, result))
			}()
		}
		delete(card, "sessionUpdate")
		card["title"] = p.Label
		explanation := p.Explanation
		options := []object{{"optionId": "allow_once", "name": "Allow once", "kind": "allow_once"}}
		if p.SessionScope != "" {
			options = append(options, object{"optionId": "allow_always", "name": "Allow for this session", "kind": "allow_always"})
			explanation += "\nSession scope: " + p.SessionScope
		}
		if explanation != "" {
			card["content"] = []object{{"type": "content", "content": object{"type": "text", "text": explanation}}}
		}
		options = append(options, object{"optionId": "reject_once", "name": "Reject", "kind": "reject_once"})
		if observer := p.Observer; observer != nil {
			wait := observer.BeginApproval(p.Call.ID, p.Label, seq)
			defer func() {
				outcome := "denied"
				switch {
				case ctx.Err() != nil:
					outcome = "cancelled"
				case err != nil:
					outcome = "failed"
				case answer == "yes" || answer == "session":
					outcome = "accepted"
				}
				observer.EndApproval(wait, outcome, err)
			}()
		}
		err = s.send(object{"id": seq, "method": "session/request_permission", "params": object{"sessionId": id, "toolCall": card, "options": options}})
		if err != nil {
			return "", err
		}
		select {
		case <-ctx.Done():
			s.withdrawOutbound(key, seq)
			return "", ctx.Err()
		case reply := <-ch:
			if reply.Error != nil {
				return "no", nil
			}
			return permissionAnswer(reply.Result, p.SessionScope != ""), nil
		}
	}
	if recovery {
		if s.embeddedClient {
			answered, err := a.Session.AnswerAmbiguous(rerun)
			if err != nil {
				return err
			}
			for _, op := range answered {
				// Recovery can emit a result without a preceding start card.
				card := toolUpdate(op.Call, op.Status, op.Result)
				card["title"] = op.Call.Name
				update(card)
			}
		}
		return a.ResumeWithReruns(ctx, rerun)
	}
	return a.RunWithResources(ctx, text, images, resources)
}
