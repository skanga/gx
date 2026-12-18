// Package mcp reads the configured server inventory without contacting servers.
package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"unicode"

	"gx/internal/cliarg"
	"gx/internal/profile"
)

type Server struct {
	folderTrusted          bool
	oauth                  oauthConfig
	oauthSecret            string
	alwaysLoaded           bool
	required               bool
	admission              *string
	endpoint               string
	headers                map[string]string
	shared                 bool
	operationTimeout       int64
	identity               [32]byte
	Name                   string `json:"name"`
	Source                 string `json:"source"`
	Mod                    string `json:"mod,omitempty"`
	modDir                 string
	File                   string  `json:"file"`
	Transport              string  `json:"transport"`
	Status                 string  `json:"status"`
	Error                  *string `json:"error"`
	toolsUnavailable       int
	ToolsError             *string    `json:"tools_error"`
	ToolsLeftOut           *omissions `json:"tools_left_out"`
	Tools                  []Tool     `json:"tools"`
	label, target, missing string
	cwd                    string
	argv                   []string
	env                    map[string]string
	timeout                int64
}

type entry struct {
	key  json.RawMessage
	name string
	raw  json.RawMessage
}

// JSON member order is the discovery order used in both list formats.
func members(data []byte) ([]entry, error) {
	return readObject(data, false)
}

// Deep metadata can exceed encoding/json's Decode limit. Walk values as
// tokens in that case so the raw server map remains available for discovery.
func readObject(data []byte, deep bool) ([]entry, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	t, err := dec.Token()
	if err != nil || t != json.Delim('{') {
		return nil, errors.New("expected object")
	}
	seen := map[string]bool{}
	var result []entry
	for dec.More() {
		start := dec.InputOffset()
		t, err = dec.Token()
		if err != nil {
			return nil, err
		}
		name := t.(string)
		key := bytes.TrimLeft(data[start:dec.InputOffset()], ", \r\t\n")
		if seen[name] {
			return nil, errDuplicate
		}
		seen[name] = true
		var value json.RawMessage
		if deep {
			start = dec.InputOffset()
			depth := 0
			for {
				token, err := dec.Token()
				if err != nil {
					return nil, err
				}
				switch token {
				case json.Delim('{'), json.Delim('['):
					depth++
				case json.Delim('}'), json.Delim(']'):
					depth--
				}
				if depth <= 0 {
					break
				}
			}
			value = bytes.TrimLeft(data[start:dec.InputOffset()], ": \r\n\t")
		} else if err = dec.Decode(&value); err != nil {
			return nil, err
		}
		result = append(result, entry{name: name, raw: value, key: key})
	}
	if _, err = dec.Token(); err != nil {
		return nil, err
	}
	if _, err = dec.Token(); err != io.EOF {
		return nil, errors.New("unexpected trailing input")
	}
	return result, nil
}

var plainArg = regexp.MustCompile(`^[A-Za-z0-9_./:@%+=,-]+$`)
var validName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
var variable = regexp.MustCompile(`\$\{([a-zA-Z_][a-zA-Z0-9_]*)(:-([^}]*))?\}`)

// Configured names are existing JSON keys. Only add and tool aliases use
// the restricted identifier grammar. Keep terminal output on one line.
func configuredName(name string) bool {
	return name != "" && strings.IndexFunc(name, nonPrinting) < 0
}

func nonPrinting(r rune) bool {
	return unicode.IsControl(r) || r >= 0x200b && r <= 0x200f || r >= 0x2028 && r <= 0x202e || r >= 0x2060 && r <= 0x206f || r == 0xfeff
}

// Bound the rendered name without cutting through a rune or visible escape.
func diagnosticName(name string) string {
	text, _ := boundedName(name)
	return text
}

func boundedName(name string) (string, bool) {
	const limit = 160
	var b strings.Builder
	boundary := 0
	for _, r := range name {
		switch {
		case !nonPrinting(r):
			b.WriteRune(r)
		case r < 128:
			fmt.Fprintf(&b, "\\x%02x", r)
		default:
			fmt.Fprintf(&b, "\\u{%04x}", r)
		}
		if b.Len() > limit {
			return b.String()[:boundary] + "...", true
		}
		if b.Len() <= limit-3 {
			boundary = b.Len()
		}
	}
	return b.String(), false
}

// A suggested command must pass the exact configured name as one shell word.
func commandWord(name string) string {
	if plainArg.MatchString(name) {
		return name
	}
	return "'" + strings.ReplaceAll(name, "'", "'\\''") + "'"
}

func readEntries(path, label string, notes *[]string) ([]entry, error) {
	info, err := os.Stat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return nil, fmt.Errorf("invalid MCP file %s", label)
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 4<<20 {
		return nil, fmt.Errorf("invalid MCP file %s", label)
	}
	data, err := io.ReadAll(io.LimitReader(f, 4<<20+1))
	if err != nil {
		return nil, err
	}
	fields, err := readObject(data, exceedsEditDepth(data))
	if err != nil || len(data) > 4<<20 {
		return nil, fmt.Errorf("%s isn't valid JSON or repeats a key", label)
	}
	doc := configDocument{fields: fields, label: label, key: -1}
	alias := -1
	for i, field := range fields {
		switch field.name {
		case "mcp":
			if label != ".mcp.json" {
				doc.key = i
			}
		case "mcpServers":
			alias = i
		}
	}
	if doc.key < 0 {
		doc.key = alias
	}
	if why := doc.misspelledKey(""); why != "" {
		*notes = append(*notes, label+": "+why+".")
	} else if alias >= 0 && alias != doc.key {
		ignored, _ := members(fields[alias].raw)
		for _, item := range ignored {
			*notes = append(*notes, fmt.Sprintf(`%s server '%s' was skipped: the file has both "mcp" and "mcpServers", and gx reads only "mcp"; merge them into one.`, label, diagnosticName(item.name)))
		}
	}
	if doc.key < 0 {
		return nil, nil
	}
	field := fields[doc.key]
	items, err := members(field.raw)
	if err != nil {
		return nil, fmt.Errorf("invalid %s in %s", field.name, label)
	}
	return items, nil
}

func validateEndpoint(raw string) error {
	endpoint, parseErr := url.Parse(raw)
	if parseErr != nil || strings.Contains(raw, "#") || strings.IndexFunc(raw, func(c rune) bool { return unicode.IsSpace(c) || unicode.IsControl(c) }) >= 0 || endpoint.Hostname() == "" || (endpoint.Scheme != "http" && endpoint.Scheme != "https") || endpoint.User != nil {
		return errors.New("it needs an HTTP or HTTPS URL without embedded credentials")
	}
	if strings.HasPrefix(endpoint.Host, "[") {
		addr, err := netip.ParseAddr(endpoint.Hostname())
		if err != nil || !addr.Is6() {
			return errors.New("invalid HTTP endpoint address")
		}
	}
	if strings.HasSuffix(endpoint.Host, ":") {
		return errors.New("invalid HTTP endpoint port")
	}
	if port := endpoint.Port(); port != "" {
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return errors.New("invalid HTTP endpoint port")
		}
	}
	if endpoint.Scheme == "http" && !slices.Contains([]string{"localhost", "127.0.0.1", "::1"}, strings.ToLower(endpoint.Hostname())) {
		return errors.New("gx uses plain http only for localhost, 127.0.0.1 and [::1]; use https")
	}
	return nil
}

func expandConfigValue(text string) string {
	return variable.ReplaceAllStringFunc(text, func(token string) string {
		parts := variable.FindStringSubmatch(token)
		value, ok := os.LookupEnv(parts[1])
		if (!ok || value == "") && parts[2] != "" {
			return parts[3]
		}
		if !ok {
			return token
		}
		return value
	})
}

func loadServer(s *Server, data []byte, approved, rejected bool) error {
	var cfg struct {
		Required                  bool  `json:"required"`
		OperationTimeout          int64 `json:"operation_timeout_ms"`
		Timeout                   int64 `json:"startup_timeout_ms"`
		Type, URL, Cwd            string
		OAuth                     json.RawMessage `json:"oauth"`
		Command                   json.RawMessage
		Args                      []string
		Enabled                   *bool
		Shared                    json.RawMessage
		Headers, Env, Environment map[string]string
		HeaderEnv                 map[string]string `json:"header_env"`
		Bearer                    string            `json:"bearer_token_env"`
	}
	if _, err := members(data); err != nil {
		return errors.New("invalid server definition")
	}
	if err := json.Unmarshal(data, &cfg); err != nil {
		return errors.New("invalid server definition")
	}
	s.required = cfg.Required
	if s.Source == "project" {
		admission := "pending"
		if rejected {
			admission = "rejected"
		} else if approved {
			admission = "approved"
		}
		s.admission = &admission
	}
	s.shared = true
	if cfg.Shared != nil {
		switch string(cfg.Shared) {
		case "false":
			s.shared = false
		case "true":
		default:
			return errors.New(`its "shared" isn't valid`)
		}
	}
	var args []string
	switch cfg.Type {
	case "", "stdio", "local":
		if cfg.URL != "" && cfg.Type == "" {
			return errors.New(`it has a "url" but no "type"; add "type": "http"`)
		}
		var cmd string
		if json.Unmarshal(cfg.Command, &cmd) == nil && cmd != "" {
			args = append([]string{cmd}, cfg.Args...)
		} else if json.Unmarshal(cfg.Command, &args) != nil || len(args) == 0 || args[0] == "" {
			return errors.New(`it needs a "command", with any "args" as strings`)
		}
		if s.Mod != "" {
			command, ok := profile.ResolveModProgram(args[0], s.modDir)
			if !ok {
				return errors.New("its command must stay inside the mod")
			}
			args[0] = command
		}
		s.Transport = "stdio"
		display := make([]string, len(args))
		for i, arg := range args {
			display[i] = commandWord(arg)
		}
		s.target = strings.Join(display, " ")
	case "http", "sse", "streamable-http":
		if cfg.URL == "" {
			return errors.New("it needs a URL")
		}
		// Validate the static URL without interpolating credentials into diagnostics.
		if err := validateEndpoint(variable.ReplaceAllString(cfg.URL, "placeholder")); err != nil {
			return err
		}

		seenHeaders := map[string]bool{}
		for _, group := range []map[string]string{cfg.Headers, cfg.HeaderEnv} {
			for h, v := range group {
				k := strings.ToLower(h)
				if seenHeaders[k] || !validHTTPHeader(h, v) {
					return errors.New("invalid HTTP header")
				}
				seenHeaders[k] = true
				if s.Source != "project" && strings.EqualFold(h, "Authorization") {
					return errors.New(`gx won't send its Authorization header; put the token in "bearer_token_env", or sign in with login`)
				}
			}
		}
		if cfg.Bearer != "" && seenHeaders["authorization"] {
			return errors.New("conflicting bearer token and Authorization header")
		}
		oauth, err := parseOAuthConfig(cfg.OAuth)
		if err != nil {
			return err
		}
		s.oauth = oauth
		s.Transport = cfg.Type
		if s.Transport == "streamable-http" {
			s.Transport = "http"
		}
		s.target = cfg.URL
	default:
		return errors.New(`its "type" isn't valid`)
	}
	switch {
	case cfg.Enabled != nil && !*cfg.Enabled:
		s.Status = "disabled"
	case rejected:
		s.Status = "rejected"
	case s.Source == "project" && !approved:
		s.Status = "waiting_for_approval"
	case s.Transport == "sse":
		s.Status = "not_supported"
	default:
		s.Status = "not_started"
	}
	if s.Status == "not_started" {
		check := func(text, field string) error {
			for _, match := range variable.FindAllStringSubmatch(text, -1) {
				if _, ok := os.LookupEnv(match[1]); !ok && match[2] == "" {
					return fmt.Errorf("field %s requires environment variable '%s'; set it or use ${%s:-default}", field, match[1], match[1])
				}
			}
			return nil
		}
		for i, arg := range args {
			field := "argument"
			if i == 0 {
				field = "command"
			}
			if err := check(arg, field); err != nil {
				return err
			}
		}
		if err := check(cfg.URL, "url"); err != nil {
			return err
		}
		for _, group := range []struct {
			field  string
			values map[string]string
		}{{"environment", cfg.Environment}, {"environment", cfg.Env}, {"header", cfg.Headers}} {
			for _, v := range group.values {
				if err := check(v, group.field); err != nil {
					return err
				}
			}
		}
		s.timeout = cfg.Timeout
		s.operationTimeout = cfg.OperationTimeout
		if s.Transport == "http" {
			s.endpoint = expandConfigValue(cfg.URL)
			if err := validateEndpoint(s.endpoint); err != nil {
				return err
			}
			s.headers = map[string]string{}
			for k, v := range cfg.Headers {
				s.headers[k] = expandConfigValue(v)
			}
			setEnvHeader := func(header, variable, prefix string) bool {
				value, ok := os.LookupEnv(variable)
				if !ok {
					s.Status, s.missing = "missing_env", variable
					return false
				}
				value = prefix + value
				if !validHTTPHeader(header, value) {
					s.Status, s.missing = "invalid_env", variable
					return false
				}
				s.headers[header] = value
				return true
			}
			for k, key := range cfg.HeaderEnv {
				if !setEnvHeader(k, key, "") {
					return nil
				}
			}
			if cfg.Bearer != "" && !setEnvHeader("Authorization", cfg.Bearer, "Bearer ") {
				return nil
			}
			if s.oauth.ClientSecretEnv != "" {
				secret, ok := os.LookupEnv(s.oauth.ClientSecretEnv)
				if !ok {
					s.Status, s.missing = "missing_env", s.oauth.ClientSecretEnv
					return nil
				}
				s.oauthSecret = secret
			}
			for k, v := range s.headers {
				if !validHTTPHeader(k, v) {
					return errors.New("invalid expanded HTTP header")
				}
			}
		}
		if s.Transport == "stdio" {
			s.argv = make([]string, len(args))
			for i, arg := range args {
				s.argv[i] = expandConfigValue(arg)
			}
			s.env = map[string]string{}
			maps.Copy(s.env, cfg.Environment)
			maps.Copy(s.env, cfg.Env)
			for k, v := range s.env {
				if k == "" || strings.ContainsAny(k, "=\x00") {
					return errors.New("invalid environment variable name")
				}
				s.env[k] = expandConfigValue(v)
			}
			if err := check(cfg.Cwd, "cwd"); err != nil {
				return err
			}
			s.cwd = expandConfigValue(cfg.Cwd)
			if s.Mod != "" {
				s.cwd = s.modDir
			}
		}

	}
	return nil
}

// Bind reuse and approvals to both the definition and the values it resolved
// to. Canonical JSON keeps an unrelated config edit from restarting a server.
func (s *Server) setIdentity(raw json.RawMessage) error {
	var definition any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&definition); err != nil {
		return err
	}
	values := []any{definition, s.argv, s.env, s.cwd, s.endpoint, s.headers}
	if s.oauth.ClientSecretEnv != "" {
		values = append(values, s.oauthSecret)
	}
	if s.Mod != "" {
		values = append(values, s.modDir)
	}
	data, err := json.Marshal(values)
	if err != nil {
		return err
	}
	s.identity = sha256.Sum256(data)
	return nil
}

func Inventory(storage, cwd string) ([]Server, []string, error) {
	mods, release := profile.PinMCPMods(storage)
	defer release()
	return inventory(storage, cwd, mods)
}

func inventory(storage, cwd string, mods []profile.PinnedMod) ([]Server, []string, error) {
	return scopedInventory(storage, cwd, mods, false, nil)
}

func scopedInventory(storage, cwd string, mods []profile.PinnedMod, workspaceOnly bool, clash func(string)) ([]Server, []string, error) {
	cwd, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return nil, nil, err
	}
	return resolvedInventory(storage, cwd, mods, workspaceOnly, clash)
}

// cwd is the resolved workspace used to identify the live server catalog.
func resolvedInventory(storage, cwd string, mods []profile.PinnedMod, workspaceOnly bool, clash func(string)) ([]Server, []string, error) {
	layers, err := profile.SettingsLayers(storage, cwd)
	if err != nil {
		return nil, nil, err
	}
	var trust profile.SettingsLayer
	for _, layer := range layers {
		if layer.Origin == "workspace" {
			trust = layer
		}
	}
	servers := []Server{}
	var notes []string
	seen := map[string]bool{}
	for _, src := range []struct{ origin, path, label string }{{"profile", filepath.Join(storage, "mcp.json"), "$GX_HOME/mcp.json"}, {"project", filepath.Join(cwd, ".mcp.json"), ".mcp.json"}} {
		if workspaceOnly && src.origin == "profile" {
			continue
		}
		if src.origin == "project" && !workspaceOnly {
			added, issues := modInventory(storage, mods, seen, clash)
			servers = append(servers, added...)
			notes = append(notes, issues...)
		}
		items, err := readEntries(src.path, src.label, &notes)
		if err != nil {
			return nil, nil, err
		}
		for _, e := range items {
			if !configuredName(e.name) {
				notes = append(notes, fmt.Sprintf("%s server '%s' was skipped: its name has a character gx won't print.", src.label, diagnosticName(e.name)))
				continue
			}
			if seen[e.name] {
				continue
			}
			s := Server{Name: e.name, Source: src.origin, File: src.path, label: src.label}
			project := src.origin == "project"
			s.folderTrusted = project && trust.AllMCP
			err := loadServer(&s, e.raw, project && (trust.AllMCP || slices.Contains(trust.EnabledMCP, e.name)), project && slices.Contains(trust.DisabledMCP, e.name))
			if err != nil {
				why := err.Error()
				if !strings.HasPrefix(why, "field ") {
					why = "was skipped: " + why
				}
				notes = append(notes, fmt.Sprintf("%s server '%s' %s.", src.label, diagnosticName(e.name), why))
				continue
			}
			if err := s.setIdentity(e.raw); err != nil {
				return nil, nil, err
			}
			seen[e.name] = true
			servers = append(servers, s)
		}
	}
	return servers, notes, nil
}

func modInventory(storage string, mods []profile.PinnedMod, seen map[string]bool, clash func(string)) ([]Server, []string) {
	type candidate struct {
		server Server
		raw    json.RawMessage
	}
	var ordered []candidate
	owners := make(map[string][]string)
	for _, mod := range mods {
		items, err := members(mod.MCP)
		if err != nil {
			continue
		}
		for _, item := range items {
			if seen[item.name] {
				continue
			}
			s := Server{Name: item.name, Mod: mod.Name, Source: "mod", File: filepath.Join(storage, "mods", mod.Name, "mod.json"), label: "mod " + mod.Name, modDir: mod.Path}
			owners[s.Name] = append(owners[s.Name], mod.Name)
			ordered = append(ordered, candidate{s, item.raw})
		}
	}
	var servers []Server
	var notes []string
	for _, c := range ordered {
		s := c.server
		names := owners[s.Name]
		if len(names) > 1 {
			if names[0] == s.Mod {
				detail := fmt.Sprintf("MCP server '%s' is defined by multiple mods (%s), so neither loads", safeText(s.Name), strings.Join(names, ", "))
				if clash != nil {
					clash(detail)
				} else {
					notes = append(notes, detail+".")
				}
			}
			continue
		}
		if !configuredName(s.Name) {
			continue
		}
		seen[s.Name] = true
		if err := loadServer(&s, c.raw, false, false); err != nil {
			notes = append(notes, fmt.Sprintf("mods/%s/mod.json server '%s' %s.", s.Mod, s.Name, err))
			continue
		}
		if err := s.setIdentity(c.raw); err != nil {
			continue
		}
		servers = append(servers, s)
	}
	return servers, notes
}

func writeList(out io.Writer, servers []Server, asJSON bool, prog string) error {
	if asJSON {
		return json.NewEncoder(out).Encode(map[string]any{"servers": servers})
	}
	if len(servers) == 0 {
		_, err := fmt.Fprintln(out, "No MCP servers configured. Add one with: "+prog+" add NAME URL")
		return err
	}
	w := tabwriter.NewWriter(out, 0, 1, 2, ' ', 0)
	fmt.Fprintln(w, "NAME\tSOURCE\tTRANSPORT\tSTATUS")
	for _, s := range servers {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", s.Name, s.label, s.Transport, s.statusText())
	}
	return w.Flush()
}

const Usage = `usage: gx mcp COMMAND

  list [--json]               configured servers; never connects
  show NAME [--json]          connect to NAME: status, version, tools
  add NAME URL                add an HTTP server
  add NAME -- CMD [ARGS...]   add a stdio server
  add slack                   add Slack's server
  remove NAME                 remove a server and its login
  login NAME                  sign in to an HTTP server
  logout NAME                 sign out and delete the login
  approve NAME | --all        approve project servers from .mcp.json
  reject NAME                 reject a project server
  call TOOL [JSON | -]        run an MCP tool from a command gx runs
  call list | search | help   find MCP tools and their arguments

Run 'gx mcp COMMAND -h' for a command's flags.`

func flagDiagnostic(op, arg string, shell bool) string {
	var flags []string
	switch op {
	case "list", "show":
		if !shell {
			flags = []string{"--json"}
		}
	case "login":
		flags = []string{"--no-browser"}
	case "approve":
		flags = []string{"--all"}
	case "add":
		flags = []string{"--global", "--project", "--no-login", "--header", "--env"}
	case "remove":
		flags = []string{"--global", "--project"}
	}
	msg := "unknown flag " + safeText(arg)
	if near := cliarg.NearestName(arg, flags, 2); near != "" {
		msg += " (did you mean " + near + "?)"
	}
	return msg
}

// Keep attached option values out of diagnostics. Positional arguments
// such as URLs can also contain equals signs and must stay intact.
func splitOption(arg string) (string, string, bool) {
	if strings.HasPrefix(arg, "--") {
		return strings.Cut(arg, "=")
	}
	return arg, "", false
}

type UsageError struct{ Message string }

func (e UsageError) Error() string { return e.Message }

func Command(ctx context.Context, storage, cwd string, args []string, out, notesOut io.Writer) error {
	var runtime Runtime
	defer runtime.Close()
	err := runtime.Command(ctx, storage, cwd, args, out, notesOut)
	if errors.Is(err, errAgentApproval) {
		if _, err := fmt.Fprintln(notesOut, "gx mcp", err); err != nil {
			return err
		}
		return ErrReported
	}
	return err
}

var errAgentApproval = errors.New("approve needs a person, so it does not run inside gx's own agent.")

func (r *Runtime) Command(ctx context.Context, storage, cwd string, args []string, out, notesOut io.Writer) error {
	return r.command(ctx, storage, cwd, args, out, notesOut, false)
}

// ShellCommand handles the interactive /mcp surface. JSON output and the
// command bridge are only available to the standalone executable.
func (r *Runtime) ShellCommand(ctx context.Context, storage, cwd string, args []string, out, notesOut io.Writer) error {
	err := r.command(ctx, storage, cwd, args, out, notesOut, true)
	var problem UsageError
	if len(args) > 0 && errors.As(err, &problem) {
		if hint := problem.Hint(args[0], true); hint != "" {
			return UsageError{problem.Message + "\n" + hint}
		}
	}
	return err
}

// WantsHelp stops at the stdio command boundary so a server's own help
// flag is passed through. Help does not start a login or refresh servers.
func WantsHelp(args []string) bool {
	options := args
	if end := slices.Index(options, "--"); end >= 0 {
		options = options[:end]
	}
	return len(args) == 0 || args[0] == "help" || slices.Contains(options, "--help") || slices.Contains(options, "-h")
}

// Hint omits syntax help for retired commands that already explain the replacement.
func (e UsageError) Hint(op string, shell bool) string {
	switch op {
	case "auth", "trust", "path", "reload", "resource", "prompt", "call":
		return ""
	case "list":
		if e.Message == connectNotice("gx mcp") || e.Message == connectNotice("/mcp") {
			return ""
		}
	}
	return commandUsage(op, shell)
}

func connectNotice(prog string) string {
	return prog + " list --connect is now " + prog + " show NAME."
}

func commandUsage(op string, shell bool) string {
	usage := Usage

	switch op {
	case "add":
		usage = "usage: " + addUsage
	case "remove":
		usage = "usage: " + removeUsage
	case "login":
		usage = LoginUsage
	case "logout", "reject":
		usage = "usage: gx mcp " + op + " NAME"
	case "approve":
		usage = "usage: gx mcp approve NAME | --all"
	case "list":
		usage = "usage: gx mcp list [--json]"
	case "show":
		usage = "usage: gx mcp show NAME [--json]"
	case "call":
		usage = "usage: gx mcp call TOOL [JSON | -] | list SERVER | search QUERY... | help TOOL"
	}
	if shell {
		usage = strings.ReplaceAll(usage, "gx mcp", "/mcp")
		usage = strings.ReplaceAll(usage, " [--json]", "")
	}
	return usage
}

func (r *Runtime) command(ctx context.Context, storage, cwd string, args []string, out, notesOut io.Writer, shell bool) error {
	prog := "gx mcp"
	if shell {
		prog = "/mcp"
	}
	if WantsHelp(args) {
		op := ""
		if len(args) > 0 {
			op = args[0]
		}
		usage := commandUsage(op, shell)
		_, err := fmt.Fprintln(out, usage)
		return err
	}
	if args[0] == "add" || args[0] == "remove" {
		edit, err := parseEdit(args[0], args[1:])
		if err != nil {
			var usage UsageError
			if shell && errors.As(err, &usage) && strings.HasPrefix(usage.Message, "gx mcp ") {
				return UsageError{prog + strings.TrimPrefix(usage.Message, "gx mcp")}
			}
			return err
		}
		err = editConfig(ctx, storage, cwd, args[0], edit, out)
		if args[0] == "remove" {
			r.refreshAfterEdit(ctx, storage, cwd, notesOut)
			return err
		}
		if err != nil {
			return err
		}
		if edit.checkLogin {
			return r.withLoginContext(ctx, func(ctx context.Context) error {
				return r.signInAfterAdd(ctx, storage, cwd, edit, out, notesOut)
			})
		}
		r.refreshAfterEdit(ctx, storage, cwd, notesOut)
		return nil
	}
	browser := true
	var showName string
	op := args[0]
	args = args[1:]
	switch op {
	case "auth":
		return UsageError{prog + " auth is now " + prog + " login NAME."}
	case "trust":
		return UsageError{prog + " trust is now " + prog + " approve NAME and " + prog + " reject NAME."}
	case "path":
		return UsageError{prog + " path is gone: " + prog + " list shows each server's file."}
	case "reload":
		return UsageError{prog + " reload is gone: gx loads MCP config changes at your next prompt or /mcp command."}
	case "resource", "prompt":
		return UsageError{prog + " " + op + " is gone: gx doesn't support MCP resources and prompts yet."}
	case "list", "show", "login", "logout", "approve", "reject":
		var names []string
		all := false
		for _, raw := range args {
			arg, _, attached := splitOption(raw)
			switch {
			case raw == "--":
				return UsageError{prog + " " + op + " takes no command after --."}
			case arg == "--no-browser" && op == "login":
				browser = false
			case arg == "--all" && op == "approve":
				all = true
			case !shell && arg == "--json" && (op == "list" || op == "show"):
			case raw == "--connect" && op == "list":
				return UsageError{connectNotice(prog)}
			case raw != "-" && strings.HasPrefix(raw, "-"):
				return UsageError{prog + " " + op + ": " + flagDiagnostic(op, arg, shell)}
			default:
				names = append(names, raw)
				continue
			}
			if attached {
				return UsageError{prog + " " + op + ": " + arg + " doesn't take a value"}
			}
		}
		switch {
		case op == "list":
			if len(names) > 0 {
				return UsageError{prog + " list takes no server name."}
			}
		case all:
			if len(names) > 0 {
				return UsageError{prog + " approve takes a NAME or --all, not both."}
			}
			showName = "--all"
		case len(names) != 1:
			return UsageError{prog + " " + op + " needs one server NAME."}
		default:
			showName = names[0]
		}
		if op == "approve" && os.Getenv("AI_AGENT") == "gx" {
			return errAgentApproval
		}
	default:
		if shell {
			if op == "call" {
				return UsageError{"/mcp call runs only in a command that gx's shell tool runs: gx mcp call TOOL [JSON]."}
			}
			return UsageError{"'" + safeText(op) + "' isn't a /mcp command."}
		}
		return UsageError{Usage}
	}
	notes, err := r.Refresh(ctx, storage, cwd)
	servers := r.servers
	if err != nil {
		return err
	}
	cwd = r.cwd
	for _, n := range notes {
		fmt.Fprintln(notesOut, "note:", safeText(n))
	}
	if op == "list" {
		display := slices.Clone(servers)
		for i, s := range servers {
			if r.challenges[s.Name].err != nil {
				if err := r.load(&s); err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					display[i].Status = "failed"
					if needsHTTPLogin(err) {
						display[i].Status = "needs_login"
					}
					continue
				}
			}
			display[i] = r.display(s)
			if display[i].Status == "not_started" {
				grant, _, _ := readGrant(ctx, storage, cwd, s)
				if grant.Access != "" && (!grant.expired() || grant.Refresh != "") {
					display[i].Status = "saved_login"
				}
			}
		}
		return writeList(out, display, slices.Contains(args, "--json"), prog)
	}
	if op == "show" || op == "logout" || op == "login" {
		for _, server := range servers {
			if server.Name == showName {
				if op == "login" {
					return r.withLoginContext(ctx, func(ctx context.Context) error {
						return r.login(ctx, storage, cwd, server, out, browser)
					})
				}
				if op == "logout" {
					return r.logout(ctx, storage, cwd, server, out)
				}
				return r.show(ctx, server, out, slices.Contains(args, "--json"))
			}
		}
		return fmt.Errorf("No MCP server named %s. %s list shows them.", safeText(showName), prog)
	}
	var names, lines []string
	for _, s := range servers {
		if s.Source != "project" {
			continue
		}
		if showName == "--all" {
			if s.Status == "rejected" {
				continue
			}
		} else if s.Name != showName {
			continue
		}
		names = append(names, s.Name)
		line := "Rejected " + s.Name + ". gx won't start it in this project."
		if op == "approve" {
			what := "runs"
			if s.Transport != "stdio" {
				what = "connects to"
			}
			line = fmt.Sprintf("Approved %s, which %s: %s", s.Name, what, safeText(s.target))
		}
		lines = append(lines, line)
	}
	if len(names) == 0 {
		if showName == "--all" {
			return errors.New("No project servers are waiting for approval.")
		}
		return fmt.Errorf("No project server named %s in .mcp.json.", safeText(showName))
	}
	if err := profile.DecideMCP(storage, cwd, names, op == "approve"); err != nil {
		return err
	}
	r.refreshAfterEdit(ctx, storage, cwd, notesOut)
	_, err = fmt.Fprintln(out, strings.Join(lines, "\n"))
	return err
}

// The edit already succeeded; report any inventory error separately.
func (r *Runtime) refreshAfterEdit(ctx context.Context, storage, cwd string, out io.Writer) {
	if len(r.connections) == 0 {
		return
	}
	if _, err := r.Refresh(ctx, storage, cwd); err != nil {
		fmt.Fprintln(out, "note:", safeText(err.Error()))
	}
}

func safeText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '�'
		}
		return r
	}, s)
}
