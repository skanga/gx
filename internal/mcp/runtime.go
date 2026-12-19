package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/retrieval"
)

// Runtime owns the servers used by one interactive session or one CLI command.
// Its foreground operations are sequential. Transport listeners may run between turns.
type Runtime struct {
	WatchLogin      func(context.Context, func(context.Context) error) error
	LoginReadLine   func(context.Context) (string, error)
	LoginCommands   <-chan string
	Completions     *CompletionStatuses
	EditorInventory *EditorInventory
	editorState     *editorInventoryState
	editorWork      *editorInventoryState
	HiddenTool      func(string) bool
	ResolveLimit    func(string, int) (int, string)
	Notice          func(string)
	InputNotice     func(string)
	Confirm         Confirmation
	EditorInput     EditorInputMode
	releaseMods     func()
	WorkspaceOnly   bool
	EditorServers   []Server
	AgentServers    profile.NameList
	ctx             context.Context
	storage, cwd    string
	servers         []Server
	challenges      map[string]loginChallenge
	startupRetries  map[string]startupRetry
	starting        map[string]*serverStartup
	connections     map[string]*connection
	aliases         map[string]Match
	reserved        map[string]toolIdentity
	failures        map[string]error
}

var ErrOperationTimeout = errors.New("MCP operation timeout")

type catalogRefusal struct {
	reason      string
	unavailable int
}

func (e catalogRefusal) Error() string { return e.reason }

// A failed transport has no new catalog answer. Keep the last refusal until
// another answer replaces it or a complete list is published.
func (s *Server) recordListRefusal(err error) {
	var refusal catalogRefusal
	if errors.As(err, &refusal) {
		s.ToolsError = &refusal.reason
		s.toolsUnavailable = refusal.unavailable
	}
}

type toolIdentity struct{ server, name string }

type Match struct {
	projections      []projection
	Name             string             `json:"name"`
	Server           string             `json:"server"`
	Description      string             `json:"description"`
	Arguments        json.RawMessage    `json:"arguments,omitempty"`
	Usage            []string           `json:"usage,omitempty"`
	ContextLimit     *SearchLimitReport `json:"context_limit,omitempty"`
	OpenForArguments bool               `json:"open_for_arguments,omitempty"`
	fullDescription  string
	wireName         string
	displayTitle     string
}

func sameServer(s, v *Server) bool {
	return v != nil && v.Name == s.Name && v.Status == s.Status && v.Source == s.Source && v.File == s.File && v.identity == s.identity
}

// BeginEditorWork captures the servers available to this delegated turn.
func (r *Runtime) BeginEditorWork() func() {
	r.editorWork = r.EditorInventory.current.Load()
	return func() { r.editorWork = nil }
}

func (r *Runtime) staleEditorWork() bool {
	return r != nil && r.editorWork != nil && r.editorWork.generation != r.EditorInventory.current.Load().generation
}

func changedServers(subject string) error {
	return fmt.Errorf("%s is not available to this work: the session's MCP servers changed after it began. Work that starts later sees the current servers.", subject)
}

// Refresh reconciles the inventory without starting a server. The context
// governs this operation and later tool calls until the next refresh.
func (r *Runtime) Refresh(ctx context.Context, storage, cwd string) ([]string, error) {
	if r.EditorInventory != nil {
		state := r.editorWork
		if state == nil {
			state = r.EditorInventory.current.Load()
		}
		r.EditorServers, r.WorkspaceOnly = state.servers, state.workspaceOnly
		r.editorState = state
	}
	cwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		r.Close()
		return nil, err
	}
	mods, release := profile.PinMCPMods(storage)
	servers, notes, err := resolvedInventory(storage, cwd, mods, r.WorkspaceOnly, nil)
	if err != nil {
		release()
		r.Close()
		return notes, err
	}
	if r.cwd != cwd || r.storage != storage {
		r.Close()
	}
	if r.connections == nil {
		r.connections = map[string]*connection{}
		r.aliases = map[string]Match{}
		r.reserved = map[string]toolIdentity{}
	}
	if len(r.EditorServers) > 0 {
		editorNames := make(map[string]bool, len(r.EditorServers))
		for _, server := range r.EditorServers {
			editorNames[server.Name] = true
		}
		servers = slices.Concat(r.EditorServers, slices.DeleteFunc(servers, func(s Server) bool { return editorNames[s.Name] }))
	}
	r.servers = slices.DeleteFunc(servers, func(s Server) bool { return !r.AgentServers.Allows(s.Name) })
	for name, challenge := range r.challenges {
		s := r.server(name)
		if s == nil || challenge.key != (inventoryKey{s.identity, s.Source, s.File, s.Status}) {
			delete(r.challenges, name)
		}
	}
	for name, retry := range r.startupRetries {
		s := r.server(name)
		if s == nil || retry.key != (inventoryKey{s.identity, s.Source, s.File, s.Status}) {
			delete(r.startupRetries, name)
		}
	}
	for name, job := range r.starting {
		if !sameServer(&job.definition, r.server(name)) {
			r.discardStartup(name)
		}
	}
	for name, c := range r.connections {
		if c.dead.Load() || c.editorLifetime != nil && c.editorLifetime.Err() != nil || r.failures[name] != nil || !sameServer(&c.catalog, r.server(name)) {
			r.dropServer(name)
		}
	}

	if r.releaseMods != nil {
		r.releaseMods()
	}
	r.releaseMods = release
	r.ctx = ctx
	r.storage = storage
	r.cwd = cwd
	r.failures = map[string]error{}
	r.publishCompletions("")
	return ignoredSettings(r.servers, notes), nil
}

type InventorySnapshot map[string]inventoryKey

type inventoryKey struct {
	Identity             [32]byte
	Source, File, Status string
}

// SnapshotInventory resolves the editor's effective inventory without opening
// transports or reading the runtime that a foreground worker is using.
func SnapshotInventory(storage, cwd string, editor []Server, workspaceOnly bool) (InventorySnapshot, error) {
	r := Runtime{EditorServers: editor, WorkspaceOnly: workspaceOnly}
	defer r.Close()
	if _, err := r.Refresh(context.Background(), storage, cwd); err != nil {
		return nil, err
	}
	keys := make(InventorySnapshot, len(r.servers))
	for _, server := range r.servers {
		keys[server.Name] = inventoryKey{server.identity, server.Source, server.File, server.Status}
	}
	return keys, nil
}

// RefreshEditor takes the latest session inventory between provider requests.
func (r *Runtime) RefreshEditor() error {
	if r.editorWork != nil || r.EditorInventory == nil || r.EditorInventory.current.Load() == r.editorState {
		return nil
	}
	_, err := r.Refresh(r.ctx, r.storage, r.cwd)
	return err
}

func (r *Runtime) dropServer(name string) {
	if c := r.connections[name]; c != nil {
		if c.borrowers == 0 {
			c.close()
		} else {
			c.retired = true
		}
		delete(r.connections, name)
	}
	for alias, id := range r.reserved {
		if id.server == name {
			delete(r.reserved, alias)
			delete(r.aliases, alias)
		}
	}
}

func (r *Runtime) Close() {
	if r != nil {
		for _, job := range r.starting {
			job.cancel()
		}
		for name := range r.starting {
			r.discardStartup(name)
		}
		for _, c := range r.connections {
			c.close()
		}
		if r.releaseMods != nil {
			r.releaseMods()
		}
		if r.Completions != nil {
			r.Completions.current.Store(nil)
		}
		*r = Runtime{WatchLogin: r.WatchLogin, LoginReadLine: r.LoginReadLine, LoginCommands: r.LoginCommands, Completions: r.Completions, EditorInventory: r.EditorInventory, editorState: r.editorState, editorWork: r.editorWork, WorkspaceOnly: r.WorkspaceOnly, EditorServers: r.EditorServers, ResolveLimit: r.ResolveLimit, AgentServers: r.AgentServers, Confirm: r.Confirm, EditorInput: r.EditorInput, Notice: r.Notice, InputNotice: r.InputNotice}
	}
}
func (r *Runtime) Configured() bool { return r != nil && len(r.servers) > 0 }

func (r *Runtime) display(s Server) Server {
	if retry, ok := r.startupRetries[s.Name]; ok {
		s.Status = retry.status()
		msg := safeText(retry.failure.Error())
		s.Error = &msg
		return s
	}
	if c := r.connections[s.Name]; c != nil && !c.dead.Load() && r.failures[s.Name] == nil {
		s.Status = "ready"
		s.Tools = c.catalog.Tools
		if s.Tools == nil {
			s.Tools = []Tool{}
		}
		s.ToolsError = c.catalog.ToolsError
		s.toolsUnavailable = c.catalog.toolsUnavailable
		s.ToolsLeftOut = c.catalog.ToolsLeftOut
	}
	return s
}

func (r *Runtime) ServerNames() []string {
	if r == nil {
		return nil
	}
	names := make([]string, 0, len(r.servers))
	for _, s := range r.servers {
		names = append(names, s.Name)
	}
	slices.Sort(names)
	return names
}

func (r *Runtime) server(name string) *Server {
	if r != nil {
		for i := range r.servers {
			if r.servers[i].Name == name {
				return &r.servers[i]
			}
		}
	}
	return nil
}
func (r *Runtime) HasServer(name string) bool { return r.server(name) != nil }

// AliasSegment spells one server or tool name as it appears in an MCP alias.
func AliasSegment(name string) string {
	buf := []byte(name)
	for i, b := range buf {
		if !(b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_' || b == '-') {
			buf[i] = '_'
		}
	}
	return string(buf)
}

func prefix(s string) string {
	p := "mcp_" + AliasSegment(s) + "_"
	return p[:min(len(p), 64)]
}
func (r *Runtime) owner(alias string) (*Server, error) {
	if r.staleEditorWork() {
		return nil, changedServers(model.ContextScalar(alias))
	}
	if r != nil {
		if id, ok := r.reserved[alias]; ok {
			return r.server(id.server), nil
		}
	}
	var owner *Server
	if r != nil {
		for i := range r.servers {
			if strings.HasPrefix(alias, prefix(r.servers[i].Name)) {
				if owner != nil {
					return nil, errors.New("ambiguous MCP alias; search the intended server first")
				}
				owner = &r.servers[i]
			}
		}
	}
	if owner == nil {
		return nil, model.ToolNotInToolbox(alias)
	}
	return owner, nil
}

// Use the configured server identity in both the approval target and a remembered grant.
func (r *Runtime) Target(alias string) (string, error) {
	s, err := r.owner(alias)
	if err != nil {
		return "", err
	}
	target := fmt.Sprintf("MCP server %s · %s · %x", s.Name, s.File, s.identity[:8])
	if m, ok := r.aliases[alias]; ok {
		target += fmt.Sprintf(" · tool %q", m.wireName)
	}
	return target, nil
}

func (r *Runtime) ReviewSchema(alias string) string {
	m, ok := r.aliases[alias]
	if !ok || len(m.Arguments) == 0 {
		return ""
	}
	schema, err := r.selectedSchema(r.Selected(m))
	if err != nil {
		return ""
	}
	return schema
}

// AdvertisedTools returns editor tools in catalog order within the shared
// schema budget. Other tools remain accessible through toolbox discovery.
func (r *Runtime) AdvertisedTools(visible func(string) bool) ([]model.Tool, string) {
	if r.staleEditorWork() {
		return nil, ""
	}
	var tools []model.Tool
	remaining, _ := r.limit("mcp_selected_schema_bytes", 64<<10)
	omitted := 0
	for i := range r.servers {
		s := &r.servers[i]
		if !s.alwaysLoaded || r.load(s) != nil {
			continue
		}
		for _, tool := range r.connections[s.Name].catalog.Tools {
			if !visible(tool.alias) {
				continue
			}
			if omitted > 0 {
				omitted++
				continue
			}
			m := r.Selected(r.aliases[tool.alias])
			schema, err := r.selectedSchema(m)
			if err != nil {
				continue
			}
			if len(schema) > remaining {
				omitted++
				continue
			}
			parameters, ok := argumentValue(string(m.Arguments)).(map[string]any)
			if !ok {
				continue
			}
			tools = append(tools, model.Tool{Name: m.Name, Description: m.Description, Parameters: parameters})
			remaining -= len(schema)
		}
	}
	if omitted > 0 {
		plural := "s"
		if omitted == 1 {
			plural = ""
		}
		return tools, fmt.Sprintf("[context] %d always-loaded MCP tool%s exceeded the mcp_selected_schema_bytes budget and stay available through toolbox", omitted, plural)
	}
	return tools, ""
}

// ToolNames reads a previously discovered identity without starting the server.
func (r *Runtime) ToolNames(alias string) (server, tool, title string) {
	m := r.aliases[alias]
	return m.Server, m.wireName, m.displayTitle
}

// PermissionIdentity binds a saved decision to a discovered definition.
// Never connect to a server or populate the catalog while preparing a rule.
func (r *Runtime) PermissionIdentity(alias string) string {
	m, ok := r.aliases[alias]
	if !ok || r.hidden(alias) {
		return ""
	}
	server, err := r.owner(alias)
	if err != nil || server == nil || server.Name != m.Server {
		return ""
	}
	data, err := json.Marshal([]any{server.identity, server.Source, server.File, m.Server, m.wireName, m.Description, m.Arguments})
	if err != nil {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (r *Runtime) KnownTool(alias string) bool {
	_, ok := r.aliases[alias]
	return ok
}

func (s *Server) environmentProblem() string {
	switch s.Status {
	case "missing_env":
		return fmt.Sprintf("MCP server '%s' needs %s set before gx starts.", s.Name, s.missing)
	case "invalid_env":
		return fmt.Sprintf("MCP server '%s' can't use %s: its value holds a line break or another character a header can't carry. Fix it, then restart gx.", s.Name, s.missing)
	}
	return ""
}

func (r *Runtime) load(s *Server) (loadErr error) {
	var lifetime context.Context
	if r.EditorInventory != nil {
		state := r.EditorInventory.current.Load()
		if r.editorWork != nil && r.editorWork.generation != state.generation {
			return changedServers("MCP server " + model.ContextScalar(s.Name))
		}
		entry, ok := state.entries[s.Name]
		if !ok || entry.key != (inventoryKey{s.identity, s.Source, s.File, s.Status}) {
			return fmt.Errorf("MCP server %q changed during editor reload", s.Name)
		}
		lifetime = entry.ctx
	}
	if problem := s.environmentProblem(); problem != "" {
		return errors.New(problem)
	}
	if s.Status != "not_started" || (s.Transport != "stdio" && s.Transport != "http") {
		return fmt.Errorf("MCP server %q is unavailable (%s, %s)", s.Name, s.Transport, s.Status)
	}
	// Recheck workspace approval and launch configuration before each access.
	current := r.EditorServers
	var err error
	if s.Source != "acp" {
		mods, release := profile.PinMCPMods(r.storage)
		defer release()
		current, _, err = scopedInventory(r.storage, r.cwd, mods, r.WorkspaceOnly, nil)
		if err != nil {
			return err
		}
	}
	valid := false
	for _, v := range current {
		if sameServer(s, &v) {
			valid = true
			break
		}
	}
	if !valid {
		r.dropServer(s.Name)
		r.publishCompletions("")
		return fmt.Errorf("MCP server %q changed; start a new turn", s.Name)
	}
	retry, wasRetrying := r.startupRetries[s.Name]
	if wasRetrying {
		if !retry.due() {
			if s.Transport == "stdio" {
				return retry.failure
			}
			_, encoded, err := readGrant(r.ctx, r.storage, r.cwd, *s)
			if err == nil && sha256.Sum256([]byte(encoded)) == retry.grantHash {
				return errRefreshUnavailable
			}
			delete(r.startupRetries, s.Name)
		}
		delete(r.failures, s.Name)
		r.dropServer(s.Name)
	}
	if challenge, ok := r.challenges[s.Name]; ok {
		grant, encoded, err := readGrant(r.ctx, r.storage, r.cwd, *s)
		if err != nil && !errors.Is(challenge.err, errMoreScopes) {
			r.observeLogin(s, err)
			r.failures[s.Name] = err
			r.publishCompletions("")
			return err
		}
		if !storeUnreadable(challenge.err) && !challenge.newlySaved(grant, encoded) {
			return challenge.err
		}
		// A newly saved login needs fresh discovery, even when the previous
		// connection had a catalog or a background probe still owns it.
		if needsHTTPLogin(r.failures[s.Name]) || storeUnreadable(r.failures[s.Name]) {
			delete(r.failures, s.Name)
		}
		r.dropServer(s.Name)
		if r.starting[s.Name] != nil {
			r.discardStartup(s.Name)
		}
	}
	if err := r.failures[s.Name]; err != nil {
		return err
	}
	defer func() {
		r.observeLogin(s, loadErr)
		if wasRetrying || errors.Is(loadErr, errRefreshUnavailable) {
			r.publishCompletions("")
		}
	}()
	copy := *s
	c := r.connections[s.Name]
	if c != nil && c.editorLifetime != lifetime {
		r.dropServer(s.Name)
		c = nil
	}
	if c != nil {
		expired := !c.expires.IsZero() && !time.Now().Before(c.expires)
		if c.initialListError == nil && !expired && c.listedGeneration == c.generation.Load() {
			return nil
		}
		defer r.publishCompletions("")
		err := c.withTimeout(r.ctx, startupTimeout(s), func() error { return c.list(&copy) })
		if err != nil {
			// Keep the complete last good catalog. Retry on the next operation.
			if c.dead.Load() {
				r.dropServer(s.Name)
				r.failures[s.Name] = err
				return err
			}
			if r.ctx.Err() != nil {
				return r.ctx.Err()
			}
			c.catalog.recordListRefusal(err)
			if c.initialListError != nil || errors.Is(err, errRefreshUnavailable) {
				c.initialListError = err
				return err
			}
			return nil
		}
	} else {
		r.publishCompletions(s.Name)
		defer r.publishCompletions("")
		startup := r.ctx
		if lifetime != nil {
			var cancel context.CancelFunc
			startup, cancel = context.WithCancel(startup)
			stop := context.AfterFunc(lifetime, cancel)
			defer func() { stop(); cancel() }()
		}
		if job := r.starting[s.Name]; job != nil {
			select {
			case <-startup.Done():
				r.discardStartup(s.Name)
				return startup.Err()
			case <-job.done:
				delete(r.starting, s.Name)
				c, err, copy = job.connection, job.err, job.catalog
			}
		} else {
			c, err = startServer(startup, r.storage, r.cwd, &copy, r.Confirm != nil, r.EditorInput)
		}
		if s.Transport == "stdio" && s.Source != "acp" && lifetime == nil {
			if err == nil {
				delete(r.startupRetries, s.Name)
			} else if startup.Err() == nil && !errors.Is(err, context.Canceled) {
				r.recordStartupRetry(s, err, [sha256.Size]byte{})
			}
		}
		if err != nil {
			r.failures[s.Name] = err
			return err
		}
		if lifetime != nil {
			c.editorLifetime = lifetime
			stop := context.AfterFunc(lifetime, c.interrupt)
			closeConnection := c.close
			c.close = func() { stop(); closeConnection() }
		}
		r.connections[s.Name] = c
	}
	c.catalog = copy
	if c.initialListError != nil {
		return c.initialListError
	}
	for alias, m := range r.aliases {
		if m.Server == s.Name {
			delete(r.aliases, alias)
		}
	}
	for i, t := range copy.Tools {
		name := "mcp_" + AliasSegment(s.Name) + "_" + AliasSegment(t.Name)
		base := name[:min(64, len(name))]
		alias := base
		identity := toolIdentity{s.Name, t.Name}
		for n := 2; r.reserved[alias] != (toolIdentity{}) && r.reserved[alias] != identity; n++ {
			suffix := fmt.Sprintf("_%d", n)
			alias = base[:min(len(base), 64-len(suffix))] + suffix
		}
		c.catalog.Tools[i].alias = alias
		r.reserved[alias] = identity
		r.aliases[alias] = Match{projections: t.projections, Name: alias, Server: s.Name, Description: t.Description, Arguments: t.schema, fullDescription: t.fullDescription, wireName: t.Name, displayTitle: t.displayTitle}
	}
	return nil
}

func (r *Runtime) find(alias string) (Match, error) {
	s, err := r.owner(alias)
	if err != nil {
		return Match{}, err
	}
	if err = r.load(s); err != nil {
		return Match{}, r.accessError(s, err)
	}
	m, ok := r.aliases[alias]
	if !ok {
		if _, wasKnown := r.reserved[alias]; wasKnown {
			return Match{}, fmt.Errorf("%s is no longer available. Use toolbox search to find current tools.", alias)
		}
		return Match{}, model.ToolNotInToolbox(alias)
	}
	return m, nil
}

func (r *Runtime) hidden(alias string) bool { return r.HiddenTool != nil && r.HiddenTool(alias) }

func (r *Runtime) Open(name string) (string, error) {
	if s := r.server(name); s != nil {
		if r.staleEditorWork() {
			return "", changedServers("MCP server " + model.ContextScalar(name))
		}
		if err := r.load(s); err != nil {
			return "", r.accessError(s, err)
		}
		tools := []Match{}
		for _, m := range r.aliases {
			if m.Server == name && !r.hidden(m.Name) {
				tools = append(tools, m)
			}
		}
		sort.Slice(tools, func(i, j int) bool { return tools[i].Name < tools[j].Name })
		if len(tools) > 0 && len(tools) <= 10 {
			page, err := r.SearchPage(tools, len(tools), 0, "", 8192)
			if err != nil {
				return "", err
			}
			if page.ContextLimit == nil && !slices.ContainsFunc(page.Tools, func(m Match) bool { return m.OpenForArguments }) {
				page.Report(tools, r.Notice)
				data, err := encodeSearchPage(page)
				if err != nil {
					return "", err
				}
				return fmt.Sprintf("Tools of MCP server %s, each with its arguments:\n%s\nRun one with toolbox run: its name and arguments matching its schema.", name, data), nil
			}
		}
		var b strings.Builder
		fmt.Fprintf(&b, "Tools of MCP server %s, one per line with what it does:\n", name)
		for _, m := range tools {
			fmt.Fprintf(&b, "%s: %s\n", m.Name, m.Description)
		}
		fmt.Fprintf(&b, "Search this server with toolbox search and server %q for tool arguments.", name)
		return b.String(), nil
	}
	if r.hidden(name) {
		return "", fmt.Errorf("no tool named %q in toolbox", name)
	}
	m, err := r.find(name)
	if err != nil {
		return "", err
	}
	selected := r.Selected(m)
	if _, err := r.selectedSchema(selected); err != nil {
		return "", err
	}
	data, err := json.Marshal(selected)
	return string(data), err
}

type AuthenticationRequired struct {
	Server      string `json:"server"`
	Interactive bool   `json:"interactive"`
	Environment string `json:"environment,omitempty"`
	Message     string `json:"message"`
}

type SearchResult struct {
	State          string
	Failure        string
	Authentication *AuthenticationRequired
	Matches        []Match
	Unavailable    []string
	CursorPrefix   string
}

// Bind the cursor to all searchable fields, including tools outside the
// current page. Wire order alone does not change the catalog.
func catalogCursor(query, server string, docs []retrieval.Document) string {
	ordered := slices.Clone(docs)
	sort.Slice(ordered, func(i, j int) bool { return ordered[i].Key < ordered[j].Key })
	sum := sha256.New()
	enc := json.NewEncoder(sum)
	enc.Encode(server)
	enc.Encode(query)
	for _, doc := range ordered {
		enc.Encode(doc)
	}
	return fmt.Sprintf("m:%x:", sum.Sum(nil)[:12])
}

// Model and shell lookups share the same sign-in guidance. A terminal
// session can accept the slash command without leaving the conversation.
func (r *Runtime) loginGuidance(s *Server, err error) string {
	if s == nil || s.Source == "acp" || !needsHTTPLogin(err) {
		return ""
	}
	why := fmt.Sprintf("MCP server '%s' needs a login", s.Name)
	var refused loginRefusal
	if errors.As(err, &refused) {
		why += ": " + refused.Error()
	}
	if r.Completions != nil {
		return why + ". Ask the user to run /mcp login " + commandWord(s.Name) + ", then try again."
	}
	return why + ". Ask the user to run gx mcp login " + commandWord(s.Name) + " in a terminal, then try again."
}

func (r *Runtime) accessError(s *Server, err error) error {
	if why := r.loginGuidance(s, err); why != "" {
		return errors.New(why)
	}
	return err
}

func (s *Server) failureMessage(err error) string {
	why := err.Error()
	// Process launch errors may quote a command or path expanded from the environment.
	var refusal catalogRefusal
	var diagnostic *startupDiagnostic
	if s.Transport == "stdio" && !errors.As(err, &diagnostic) && !errors.As(err, &refusal) && !errors.Is(err, context.DeadlineExceeded) {
		why = "the server did not complete startup or tool discovery"
	}
	return fmt.Sprintf("MCP server '%s' is unavailable: %s", s.Name, model.RedactDiagnostic(why))
}

func (r *Runtime) Search(query, server string) (SearchResult, error) {
	if r.staleEditorWork() {
		return SearchResult{State: "servers_changed", Failure: changedServers("MCP search").Error()}, nil
	}
	if server != "" && !r.HasServer(server) {
		return SearchResult{State: "server_not_found"}, nil
	}
	var docs []retrieval.Document
	var candidates []Match
	var unavailable []string
	var authentication *AuthenticationRequired
	for i := range r.servers {
		s := &r.servers[i]
		if server != "" && server != s.Name {
			continue
		}
		switch s.Status {
		case "missing_env", "invalid_env":
			if s.Status == "missing_env" && authentication == nil && (server != "" || retrieval.ContainsIdentity(query, s.Name)) {
				authentication = &AuthenticationRequired{
					Server: model.ContextScalar(s.Name), Environment: model.ContextScalar(s.missing),
					Message: "Set this environment variable before starting gx.",
				}
			}
			unavailable = append(unavailable, model.ContextScalar(s.environmentProblem()))
			continue
		case "disabled", "rejected", "waiting_for_approval", "not_supported":
			continue
		}
		if err := r.load(s); err != nil {
			if r.ctx.Err() != nil {
				return SearchResult{}, r.ctx.Err()
			}
			if why := r.loginGuidance(s, err); why != "" {
				detail := model.ContextScalar(why)
				if authentication == nil && (server != "" || retrieval.ContainsIdentity(query, s.Name)) {
					authentication = &AuthenticationRequired{Server: model.ContextScalar(s.Name), Interactive: true, Message: detail}
				}
				unavailable = append(unavailable, detail)
				continue
			}
			detail := model.ContextScalar(s.failureMessage(err))
			if server != "" {
				return SearchResult{State: "server_failed", Failure: detail}, nil
			}
			unavailable = append(unavailable, detail)
			continue
		}
		var instructions string
		if p := r.connections[s.Name].instructions; p != nil {
			instructions = utf8Prefix(*p, defaultInstructionBytes)
		}
		for _, t := range r.connections[s.Name].catalog.Tools {
			if r.hidden(t.alias) {
				continue
			}
			m := r.aliases[t.alias]
			document := retrieval.Document{
				Key:        m.Name,
				Identities: []string{s.Name, m.wireName, m.Name},
			}
			if query != "" || server != "" {
				document.Primary = append([]string{s.Name, m.wireName, m.Name, t.title}, usageTags(s.Name, m.wireName)...)
				document.Secondary = []string{utf8Prefix(m.fullDescription, 2<<10), string(utf8Prefix(m.Arguments, 4<<10)), instructions}
			}
			docs = append(docs, document)
			candidates = append(candidates, m)
		}
	}
	if authentication != nil {
		return SearchResult{Authentication: authentication}, nil
	}
	positions := retrieval.Rank(query, docs, server != "")
	matches := make([]Match, len(positions))
	for i, pos := range positions {
		matches[i] = candidates[pos]
	}
	result := SearchResult{Matches: matches}
	if len(matches) == 0 && server == "" {
		result.Unavailable = unavailable
	}
	if server != "" {
		result.CursorPrefix = catalogCursor(query, server, docs)
	}
	return result, nil
}

// PrepareArguments uses an already discovered definition for the review
// screen. It does not start a server before the user approves the call.
func (r *Runtime) PrepareArguments(alias, args string) (string, string, error) {
	m, ok := r.aliases[alias]
	if !ok {
		return args, "", nil
	}
	if _, err := r.selectedSchema(r.Selected(m)); err != nil {
		return "", "", err
	}
	return RepairArguments(m.Arguments, args), string(m.Arguments), nil
}

func (r *Runtime) Run(ctx context.Context, alias, args string) (string, error) {
	return r.RunPrepared(ctx, alias, args, "")
}

func (r *Runtime) RunPrepared(ctx context.Context, alias, args, reviewedSchema string) (string, error) {
	return r.runPrepared(ctx, alias, args, reviewedSchema, false, nil, nil)
}

// RunPreparedMedia returns the image attachments alongside the projected text.
func (r *Runtime) RunPreparedMedia(ctx context.Context, alias, args, reviewedSchema string) (string, []model.Image, error) {
	var images toolImageList
	text, err := r.runPrepared(ctx, alias, args, reviewedSchema, false, nil, &images)
	return text, images.items, err
}

// RunCommand enters and returns with gate held when called by a shell follower.
func (r *Runtime) RunCommand(ctx context.Context, alias, args, reviewedSchema string, gate sync.Locker) (string, error) {
	return r.runPrepared(ctx, alias, args, reviewedSchema, true, gate, nil)
}

var nextObservedRequest atomic.Uint64

func (r *Runtime) runPrepared(ctx context.Context, alias, args, reviewedSchema string, command bool, gate sync.Locker, images *toolImageList) (output string, resultErr error) {
	if _, err := object([]byte(args)); err != nil {
		return "", errors.New("MCP tool arguments must be an object with unique fields")
	}
	m, err := r.find(alias)
	if err != nil {
		return "", err
	}
	if _, err := r.selectedSchema(r.Selected(m)); err != nil {
		return "", err
	}
	if reviewedSchema == "" {
		args = RepairArguments(m.Arguments, args)
	} else if reviewedSchema != string(m.Arguments) && !reflect.DeepEqual(argumentValue(reviewedSchema), argumentValue(string(m.Arguments))) {
		return "", fmt.Errorf("MCP tool %q changed after review; request a new action", alias)
	}
	c := r.connections[m.Server]
	var result map[string]json.RawMessage
	timeout := 5 * time.Minute
	if ms := r.server(m.Server).operationTimeout; ms > 0 {
		timeout = time.Duration(min(ms, int64(1<<63-1)/int64(time.Millisecond))) * time.Millisecond
	}
	opCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	clock := &requestTimeout{idle: timeout, hard: max(10*time.Minute, timeout), cancel: cancel}
	opCtx = context.WithValue(opCtx, requestTimeoutKey{}, clock)
	notice := r.InputNotice
	if notice == nil {
		notice = r.Notice
	}
	if notice != nil {
		var once sync.Once
		opCtx = context.WithValue(opCtx, declinedInputKey{}, func(reason string) {
			once.Do(func() {
				notice(fmt.Sprintf("MCP server '%s' asked for input, and gx declined it: %s.", safeText(m.Server), reason))
			})
		})
	}
	var ask Confirmation
	var completions []func()
	if confirm := r.Confirm; confirm != nil {
		ask = func(ctx context.Context, server string, form Form) (FormAnswer, error) {
			defer clock.pause()()
			if gate != nil && c.independentCalls() {
				gate.Lock()
				defer gate.Unlock()
			}
			if err := ctx.Err(); err != nil {
				return FormAnswer{}, err
			}
			answer, err := confirm(ctx, server, form)
			if c.modern && err == nil && answer.Action == "accept" && answer.OnComplete != nil {
				completions = append(completions, answer.OnComplete)
			}
			return answer, err
		}
	}
	if observer := ObserverFrom(ctx); observer != nil {
		transport := "stdio"
		if c.http != nil {
			transport = "http"
		}
		id := observer.BeginMCP(ToolCallID(ctx), m.Server, m.wireName, transport)
		observer.MCPRequest(id, nextObservedRequest.Add(1))
		defer func() {
			status, errorName := "success", ""
			switch {
			case context.Cause(opCtx) == ErrOperationTimeout:
				status = "failure"
			case opCtx.Err() != nil || errors.Is(err, ErrInputCancelled):
				status, errorName = "cancelled", "Cancelled"
			case resultErr != nil:
				status = "failure"
			}
			observer.EndMCP(id, status, errorName)
		}()
	}
	if c.independentCalls() {
		if c.http != nil {
			stop := context.AfterFunc(c.http.ctx, func() { cancel(context.Canceled) })
			defer stop()
		}
		if gate != nil {
			c.borrowers++
			gate.Unlock()
		}
		result, err = c.callTool(opCtx, m, json.RawMessage(args), ask)
		if gate != nil {
			gate.Lock()
			c.borrowers--
			if c.borrowers == 0 && c.retired {
				c.close()
			}
		}
		if opCtx.Err() != nil {
			err = opCtx.Err()
		}
	} else {
		err = c.withContext(opCtx, func() error {
			var e error
			result, e = c.callTool(opCtx, m, json.RawMessage(args), ask)
			return e
		})
	}
	if c.editorLifetime != nil && c.editorLifetime.Err() != nil && err != nil {
		return "", fmt.Errorf("MCP server %q changed during editor reload; the call was cancelled", m.Server)
	}
	if err != nil {
		if errors.Is(err, ErrInputCancelled) {
			// An editor cancellation answers this MCP operation. The ACP
			// prompt continues unless its own context was cancelled.
			if c.editorInput != 0 && opCtx.Err() == nil {
				return "", fmt.Errorf("MCP server %q: the editor cancelled the input request", m.Server)
			}
			return "", err
		}
		var round inputRoundError
		if errors.As(err, &round) {
			if round == unsafeDestination || round == unshowableForm {
				reportDeclinedInput(opCtx, string(round))
				round = unsupportedInput
			}
			return "", fmt.Errorf("MCP server '%s' ended the call: %s.", m.Server, round)
		}
		if context.Cause(opCtx) == ErrOperationTimeout {
			err = fmt.Errorf("gx stopped waiting for MCP server '%s': it did not answer within its operation timeout. The tool may have run. Raise operation_timeout_ms for this server in its MCP config if it needs longer.", m.Server)
		}
		// Interrupting the turn releases its stdio process. A cancellation
		// local to a shell request leaves sibling calls and the catalog alive.
		if c.independentCalls() && !c.dead.Load() && opCtx.Err() != nil && (c.http != nil || command && r.ctx.Err() == nil) {
			return "", err
		}
		var lost *lostToolCall
		if errors.Is(err, errMessageTooLarge) && c.http == nil {
			err = fmt.Errorf("MCP server %q: %w. gx discarded the reply and will reconnect on the next call. The tool may have run.", m.Server, errMessageTooLarge)
		} else if errors.As(err, &lost) {
			err = fmt.Errorf("MCP server '%s' ended the call: the server went away. %w", m.Server, lost)
		}
		var rpc *responseError
		if !errors.As(err, &rpc) {
			if r.connections[m.Server] == c {
				if s := r.server(m.Server); s != nil {
					r.observeLogin(s, err)
				}
				r.dropServer(m.Server)
				if !errors.Is(err, errMessageTooLarge) {
					r.failures[m.Server] = err
				}
				r.publishCompletions("")
			}
		} else if rpc.Code == -32601 || rpc.Code == -32602 {
			// The server may have replaced this tool or its argument schema.
			c.generation.Add(1)
		}
		if rpc != nil {
			failure := newToolProtocolError(rpc)
			if command {
				return "", errors.New(failure.Diagnostic())
			}
			return "", failure
		}
		return "", r.accessError(r.server(m.Server), err)
	}
	var text string
	if command {
		text, err = commandData(m, result, maxMessageBytes)
	} else {
		text, err = formatCallResult(m, result, images)
	}
	// A completed tool may report isError. The server still consumed the consent.
	if opCtx.Err() == nil && (err == nil || errors.Is(err, errToolReported) || errors.Is(err, ErrCommandTool)) {
		for _, complete := range completions {
			complete()
		}
	}
	return text, err
}

var errToolReported = errors.New("MCP tool reported an error")

func formatCallResult(m Match, result map[string]json.RawMessage, images *toolImageList) (string, error) {
	if raw := result["resultType"]; raw != nil {
		var kind string
		if json.Unmarshal(raw, &kind) != nil || kind != "complete" {
			return "", errors.New("MCP tool did not return a complete result")
		}
	}
	content := result["content"]
	if len(content) == 0 || content[0] != '[' {
		return "", errors.New("MCP tool result must contain a content array")
	}
	var failed bool
	switch string(result["isError"]) {
	case "", "false":
	case "true":
		failed = true
	default:
		return "", errors.New("MCP tool result isError must be a boolean")
	}
	var collected toolImageList
	content, _, err := projectToolContent(content, &collected)
	if err != nil {
		return "", err
	}
	structured := result["structuredContent"]
	if structured != nil {
		structured, err = commandJSON(structured)
		if err != nil {
			return "", err
		}
	}
	payload := struct {
		Content    json.RawMessage `json:"content"`
		Structured json.RawMessage `json:"structuredContent,omitempty"`
		Failed     bool            `json:"isError"`
	}{content, structured, failed}
	out, err := json.Marshal(struct {
		Server string `json:"server"`
		Tool   string `json:"tool"`
		Result any    `json:"result"`
	}{m.Server, m.Name, payload})
	if err != nil {
		return "", err
	}
	if images != nil {
		*images = collected
	}
	if failed {
		return string(out), errToolReported
	}
	return string(out), nil
}
