package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

type ModSend struct {
	Env    string `json:"env"`
	Header string `json:"header"`
}
type ConnectionModel struct {
	Request         map[string]json.RawMessage
	Efforts         []ConnectionEffort
	ToolUse         *bool
	OutputField     string
	ID              string
	ContextWindow   uint32 `json:"context_window"`
	MaxOutputTokens uint32 `json:"max_output_tokens"`
	Vision          *bool  `json:"supports_vision"`
}
type ConnectionTimeouts struct {
	ConnectMS, FirstResponseMS, StallMS uint32
}

type ModProvider struct {
	declaredBaseURL string

	ModName     string             `json:"-"`
	Timeouts    ConnectionTimeouts `json:"-"`
	ToolChoice  string             `json:"-"`
	WorkingDir  string             `json:"-"`
	FetchModels bool               `json:"-"`
	Models      []ConnectionModel  `json:"-"`
	Defaults    ConnectionModel    `json:"-"`
	Reviewer    string             `json:"-"`
	TitleModel  string             `json:"-"`
	VisionModel string             `json:"-"`
	HasDefaults bool               `json:"-"`

	Name     string    `json:"name"`
	Protocol string    `json:"protocol"`
	BaseURL  string    `json:"base_url"`
	Command  []string  `json:"command"`
	Sends    []ModSend `json:"sends"`
}

// DeclaredEndpoint reports the configured path. Requests and saved connection
// fingerprints use BaseURL, which gx has historically trimmed of trailing slashes.
func (p ModProvider) DeclaredEndpoint() string {
	if p.declaredBaseURL != "" {
		return strings.TrimSuffix(p.declaredBaseURL, "/")
	}
	return p.BaseURL
}

type ModHeader struct {
	Name string  `json:"name"`
	Env  *string `json:"env"`
}
type ModServer struct {
	Name      string      `json:"name"`
	Transport string      `json:"transport"`
	Command   *string     `json:"command"`
	Args      []string    `json:"args"`
	URL       *string     `json:"url"`
	Variables []string    `json:"variables"`
	Headers   []ModHeader `json:"headers"`
}

type modMember struct {
	name string
	raw  json.RawMessage
}

// Providers, servers and headers are displayed in manifest order.
func modMembers(raw json.RawMessage) ([]modMember, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if t, err := d.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("expected an object")
	}
	seen := map[string]bool{}
	var members []modMember
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		k := tok.(string)
		var v json.RawMessage
		if seen[k] {
			return nil, errors.New("duplicate member")
		}
		seen[k] = true
		if err = d.Decode(&v); err != nil {
			return nil, err
		}
		members = append(members, modMember{k, v})
	}
	return members, nil
}

func ResolveModProgram(cmd, dir string) (string, bool) {
	if cmd == "" || cmd == "." || cmd == ".." || strings.IndexByte(cmd, 0) >= 0 {
		return "", false
	}
	portable := filepath.ToSlash(cmd)
	if filepath.IsAbs(cmd) || !strings.Contains(portable, "/") {
		return cmd, true
	}
	if slices.Contains(strings.Split(portable, "/"), "..") || strings.HasSuffix(portable, "/") {
		return "", false
	}
	return filepath.Join(dir, cmd), true
}

var headerName = regexp.MustCompile("^[A-Za-z0-9!#$%&'*+.^_`|~-]{1,64}$")
var modEnv = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]*$`)
var providerID = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]*$`)

var connectionHostLabel = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)
var connectionURLPath = regexp.MustCompile(`^(/[0-9A-Za-z/._~!$&'()*+,;=:@%-]*)?$`)

// Check the original authority and path before the HTTP client normalizes them.
func validConnectionURL(raw string, u *url.URL) bool {
	if len(raw) > 2048 || u.User != nil || strings.ContainsAny(raw, "?#") || u.Host == "" {
		return false
	}
	_, rest, ok := strings.Cut(raw, "://")
	if !ok {
		return false
	}
	authority, path, _ := strings.Cut(rest, "/")
	if authority != u.Host || !connectionURLPath.MatchString("/"+path) || strings.IndexFunc(u.Path, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return false
	}
	host := u.Hostname()
	if strings.HasPrefix(authority, "[") {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Is6() || ip.Zone() != "" {
			return false
		}
		host = "[" + host + "]"
	} else {
		if len(host) > 253 {
			return false
		}
		for _, label := range strings.Split(host, ".") {
			if !connectionHostLabel.MatchString(label) {
				return false
			}
		}
	}
	if authority == host {
		return true
	}
	port := u.Port()
	number, err := strconv.ParseUint(port, 10, 16)
	return err == nil && number != 0 && len(port) <= 5 && authority == host+":"+port
}

func modProviders(raw json.RawMessage, dir string) ([]ModProvider, *string) {
	return parseProviderDefinitions(raw, dir, nil)
}

// Saved settings can predate a built-in provider name. Warn and skip that
// entry while retaining its siblings. Mod and SDK definitions reject it.
func parseProviderDefinitions(raw json.RawMessage, dir string, settingsWarnings *[]string) ([]ModProvider, *string) {
	empty := []ModProvider{}
	result := empty
	members, err := modMembers(raw)
	if err != nil {
		msg := "providers: this must be a JSON object."
		return empty, &msg
	}
	for _, m := range members {
		if settingsWarnings != nil && strings.EqualFold(m.name, "google") {
			*settingsWarnings = append(*settingsWarnings, "providers."+m.name+": google is now gx's own provider; rename this connection to keep using it")
			continue
		}
		var cfg struct {
			ToolChoice  string          `json:"tool_choice_mode"`
			FetchModels bool            `json:"fetch_models"`
			Metadata    json.RawMessage `json:"model_metadata"`
			Defaults    json.RawMessage `json:"model_defaults"`
			Reviewer    string          `json:"reviewer_model"`
			TitleModel  string          `json:"-"`
			VisionModel string          `json:"-"`
			Timeouts    json.RawMessage `json:"timeouts"`
			Protocol    string
			BaseURL     string `json:"base_url"`
			Auth        struct {
				Type, Env string
				Command   []string
			}
			Headers json.RawMessage
		}
		fail := func(field, why string) ([]ModProvider, *string) {
			s := fmt.Sprintf("providers.%s%s: %s.", m.name, field, why)
			return empty, &s
		}
		if !providerID.MatchString(m.name) {
			return fail("", "a connection's name starts with a letter and uses letters, digits, _, and -")
		}
		if slices.Contains([]string{"gateway", "google", "codex", "grok"}, strings.ToLower(m.name)) {
			return fail("", "gateway, google, codex, and grok are fx's own providers; give the connection another name")
		}
		fields, err := modMembers(m.raw)
		if err != nil {
			return fail("", "this must be a JSON object")
		}
		for _, field := range fields {
			if field.name == "vision_model" || field.name == "title_model" {
				var id string
				if err := json.Unmarshal(field.raw, &id); err != nil || id == "" || len(id) > 1024 || strings.TrimSpace(id) != id || strings.IndexFunc(id, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
					return fail("."+field.name, "expected a model ID")
				}
				if field.name == "title_model" {
					cfg.TitleModel = id
				} else {
					cfg.VisionModel = id
				}
			}
			if !slices.Contains([]string{"protocol", "base_url", "auth", "tool_choice_mode", "reviewer_model", "title_model", "vision_model", "headers", "timeouts", "fetch_models", "model_defaults", "model_metadata"}, field.name) {
				return fail("."+field.name, "gx doesn't know this field; check its spelling or remove it")
			}
		}
		if json.Unmarshal(m.raw, &cfg) != nil {
			return fail("", "this must be a JSON object")
		}
		if cfg.Protocol == "" {
			return fail(".protocol", "this field is required; add it")
		}
		if !slices.Contains([]string{"openai-chat-completions", "openai-responses", "anthropic-messages"}, cfg.Protocol) {
			return fail(".protocol", "the protocol is openai-chat-completions, openai-responses, or anthropic-messages")
		}
		if cfg.BaseURL == "" {
			return fail(".base_url", "this field is required; add it")
		}
		u, err := url.Parse(cfg.BaseURL)
		if err != nil || u.Scheme != "https" && u.Scheme != "http" || !validConnectionURL(cfg.BaseURL, u) {
			return fail(".base_url", "base_url is an http or https URL with no user, query, or fragment")
		}
		if u.Scheme == "http" && !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, strings.ToLower(u.Hostname())) {
			return fail(".base_url", "base_url uses https, or http only for localhost, 127.0.0.1, or [::1]")
		}
		p := ModProvider{declaredBaseURL: cfg.BaseURL, WorkingDir: dir, Name: m.name, Protocol: cfg.Protocol, BaseURL: strings.TrimRight(cfg.BaseURL, "/"), Sends: []ModSend{}}
		if cfg.ToolChoice != "" && cfg.ToolChoice != "send" && cfg.ToolChoice != "omit" {
			return fail(".tool_choice_mode", "expected send or omit")
		}
		if cfg.Timeouts != nil {
			fields, err := modMembers(cfg.Timeouts)
			if err != nil {
				return fail(".timeouts", "expected an object with distinct timeout settings")
			}
			for _, field := range fields {
				var ms uint32
				if json.Unmarshal(field.raw, &ms) != nil || ms < 1 || ms > 86400000 {
					return fail(".timeouts."+field.name, "expected an integer from 1 through 86400000 milliseconds")
				}
				switch field.name {
				case "connect_ms":
					p.Timeouts.ConnectMS = ms
				case "first_response_ms":
					p.Timeouts.FirstResponseMS = ms
				case "stall_ms":
					p.Timeouts.StallMS = ms
				default:
					return fail(".timeouts."+field.name, "unknown timeout setting")
				}
			}
		}
		p.ToolChoice = cfg.ToolChoice
		p.TitleModel = cfg.TitleModel
		p.VisionModel = cfg.VisionModel
		p.HasDefaults = len(cfg.Defaults) > 0
		p.FetchModels, p.Reviewer = cfg.FetchModels, cfg.Reviewer
		p.Defaults, err = parseConnectionModel(cfg.Protocol, cfg.Defaults, ConnectionModel{})
		if err != nil {
			return fail(".model_defaults", err.Error())
		}
		models, err := modMembers(cfg.Metadata)
		if err != nil {
			return fail(".model_metadata", "this must be a JSON object")
		}
		if len(models) > 256 {
			return fail(".model_metadata", "too many declared models")
		}
		for _, item := range models {
			model, err := parseConnectionModel(cfg.Protocol, item.raw, p.Defaults)
			if err != nil {
				return fail(".model_metadata."+item.name, err.Error())
			}
			if item.name == "" || len(item.name) > 1024 || strings.TrimSpace(item.name) != item.name || strings.IndexFunc(item.name, unicode.IsControl) >= 0 {
				return fail(".model_metadata", "invalid model metadata")
			}
			model.ID = item.name
			p.Models = append(p.Models, model)
		}
		switch cfg.Auth.Type {
		case "none":
		case "bearer":
			if !modEnv.MatchString(cfg.Auth.Env) {
				return fail(".auth.env", "a variable's name uses letters, digits, and _, and does not start with a digit")
			}
			p.Sends = append(p.Sends, ModSend{cfg.Auth.Env, "Authorization"})
		case "command":
			if len(cfg.Auth.Command) == 0 {
				return fail(".auth.command", "this field is required; add it")
			}
			raw := cfg.Auth.Command[0]
			if dir == "" && !filepath.IsAbs(raw) && strings.Contains(filepath.ToSlash(raw), "/") {
				return fail(".auth.command", "a relative program path needs a mod directory")
			}
			cmd, ok := ResolveModProgram(raw, dir)
			if !ok {
				return fail(".auth.command", "a mod's program must stay inside the mod")
			}
			p.Command = cfg.Auth.Command
			p.Command[0] = cmd
		default:
			return fail(".auth", "this field is required; add it")
		}
		headers, err := modMembers(cfg.Headers)
		if err != nil {
			return fail(".headers", "this must be a JSON object")
		}
		seenHeaders := map[string]bool{}
		for _, h := range headers {
			key := strings.ToLower(h.name)
			if !headerName.MatchString(h.name) || seenHeaders[key] {
				return fail(".headers", "invalid or repeated header name")
			}
			seenHeaders[key] = true
			if slices.Contains([]string{"authorization", "content-type", "content-length", "host", "accept", "accept-encoding", "user-agent", "connection", "transfer-encoding"}, strings.ToLower(h.name)) {
				return fail(".headers."+h.name, "gx sets this header itself; remove it")
			}
			var value struct{ Env string }
			if json.Unmarshal(h.raw, &value) != nil || !modEnv.MatchString(value.Env) {
				return fail(".headers."+h.name, "a header's value is {\"env\": \"VARIABLE\"}, the environment variable that holds it")
			}
			p.Sends = append(p.Sends, ModSend{value.Env, h.name})
		}
		result = append(result, p)
	}
	return result, nil
}

func modTemplateVariables(v string, add func(string)) bool {
	for {
		i := strings.Index(v, "${")
		if i < 0 {
			return true
		}
		escaped := i > 0 && v[i-1] == '$'
		v = v[i+2:]
		if escaped {
			continue
		}
		expr, rest, ok := strings.Cut(v, "}")
		key, _, _ := strings.Cut(expr, ":-")
		if !ok || !modEnv.MatchString(key) {
			return false
		}
		add(key)
		v = rest
	}
}

func modServers(raw json.RawMessage) []ModServer {
	empty := []ModServer{}
	result := empty
	members, err := modMembers(raw)
	if err != nil {
		return empty
	}
	for _, m := range members {
		var cfg struct {
			Type, URL                 string
			Command                   json.RawMessage
			Enabled, Shared, Required *bool
			Environment               json.RawMessage
			Args                      []string
			Env, Headers              json.RawMessage
			HeaderEnv                 json.RawMessage `json:"header_env"`
			Bearer                    string          `json:"bearer_token_env"`
			OAuth                     struct {
				ClientID string `json:"client_id"`
				Secret   string `json:"client_secret_env"`
			}
		}
		if m.name == "" || json.Unmarshal(m.raw, &cfg) != nil {
			return empty
		}
		s := ModServer{Name: m.name, Args: []string{}, Headers: []ModHeader{}, Variables: []string{}}
		add := func(v string) {
			if v != "" && !slices.Contains(s.Variables, v) {
				s.Variables = append(s.Variables, v)
			}
		}
		switch cfg.Type {
		case "", "stdio", "local":
			var program string
			if json.Unmarshal(cfg.Command, &program) != nil {
				var argv []string
				if json.Unmarshal(cfg.Command, &argv) != nil || len(argv) == 0 {
					return empty
				}
				program = argv[0]
				cfg.Args = argv[1:]
			}
			cmd, ok := ResolveModProgram(program, "")
			if !ok {
				return empty
			}
			s.Transport = "stdio"
			s.Command = &cmd
			s.Args = append(s.Args, cfg.Args...)
			if !modTemplateVariables(cmd, add) {
				return empty
			}
			for _, arg := range s.Args {
				if !modTemplateVariables(arg, add) {
					return empty
				}
			}
		case "http", "sse", "streamable-http":
			u, err := url.Parse(cfg.URL)
			if err != nil || u.User != nil || u.Fragment != "" || strings.ContainsAny(cfg.URL, " \t\r\n") || u.Hostname() == "" || u.Scheme != "https" && !(u.Scheme == "http" && slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, strings.ToLower(u.Hostname()))) {
				return empty
			}
			s.Transport = cfg.Type
			if s.Transport == "streamable-http" {
				s.Transport = "http"
			}
			s.URL = &cfg.URL
		default:
			return empty
		}
		if cfg.Environment != nil {
			cfg.Env = cfg.Environment
		}
		groups := []json.RawMessage{cfg.Env}
		if s.Transport != "stdio" {
			groups = append(groups, cfg.Headers, cfg.HeaderEnv)
		}
		for i, raw := range groups {
			items, err := modMembers(raw)
			if err != nil {
				return empty
			}
			for _, item := range items {
				var v string
				if json.Unmarshal(item.raw, &v) != nil {
					return empty
				}
				if i != 0 && strings.EqualFold(item.name, "Authorization") {
					return empty
				}
				switch i {
				case 0:
					if !modTemplateVariables(v, add) {
						return empty
					}
				case 1:
					if !modTemplateVariables(v, add) {
						return empty
					}
					s.Headers = append(s.Headers, ModHeader{Name: item.name})
				case 2:
					if !modEnv.MatchString(v) {
						return empty
					}
					add(v)
					s.Headers = append(s.Headers, ModHeader{item.name, &v})
				}
			}
		}
		if s.Transport != "stdio" {
			if cfg.Bearer != "" && !modEnv.MatchString(cfg.Bearer) {
				return empty
			}
			add(cfg.Bearer)
			if cfg.OAuth.Secret != "" && (!modEnv.MatchString(cfg.OAuth.Secret) || cfg.OAuth.ClientID == "") {
				return empty
			}
			add(cfg.OAuth.Secret)
		}
		result = append(result, s)
	}
	return result
}

// ProviderConnections snapshots profile and enabled mod definitions at launch.
func ProviderConnections(storage string) ([]ModProvider, []string, func(), error) {
	var settings struct{ Providers json.RawMessage }
	data, settingsErr := SettingsJSON(storage)
	if settingsErr != nil {
		settingsErr = errors.New("could not load settings")
	} else if len(data) > 0 {
		settingsErr = json.Unmarshal(data, &settings)
	}
	var notes []string
	connections, problem := parseProviderDefinitions(settings.Providers, "", &notes)
	if problem != nil {
		settingsErr = fmt.Errorf("%s: %s", filepath.Join(storage, SettingsFile), *problem)
		notes = append(notes, *problem)
	}
	fromSettings := make(map[string]bool)
	for _, c := range connections {
		fromSettings[c.Name] = true
	}
	type candidate struct {
		connection ModProvider
		mod        string
	}
	var candidates []candidate
	owners := make(map[string][]string)
	release := pinModEntries(storage, func(mod PinnedMod) bool {
		defs, problem := modProviders(mod.Providers, mod.Path)
		if problem != nil {
			notes = append(notes, "mod "+mod.Name+": "+*problem)
			return false
		}
		for _, c := range defs {
			if fromSettings[c.Name] {
				continue
			}
			owners[c.Name] = append(owners[c.Name], mod.Name)
			candidates = append(candidates, candidate{c, mod.Name})
		}
		return len(defs) > 0
	})
	for _, item := range candidates {
		name := item.connection.Name
		if len(owners[name]) > 1 {
			if item.mod == owners[name][0] {
				notes = append(notes, fmt.Sprintf("provider %s is defined by multiple mods (%s)", name, strings.Join(owners[name], ", ")))
			}
			continue
		}
		if len(connections) < 32 {
			item.connection.ModName = item.mod
			connections = append(connections, item.connection)
		}
	}
	return connections, notes, release, settingsErr
}

// ParseSDKProvider reads the settings-style definition produced by the host SDK.
// Credentials belong to the host. Embedded definitions cannot select a local
// credential command, environment header, or remote model catalog.
func ParseSDKProvider(raw json.RawMessage) (*ModProvider, error) {
	providers, problem := modProviders(raw, "")
	if problem != nil {
		return nil, errors.New(*problem)
	}
	if len(providers) != 1 {
		return nil, errors.New("expected one custom SDK provider")
	}
	p := &providers[0]
	if p.Protocol != "openai-chat-completions" || len(p.Command) != 0 || len(p.Sends) != 0 || p.FetchModels {
		return nil, errors.New("custom SDK providers require a chat endpoint and host-managed credentials")
	}
	p.BaseURL = p.DeclaredEndpoint()
	return p, nil
}
