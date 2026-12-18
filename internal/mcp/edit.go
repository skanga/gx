package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/filelock"
)

const addUsage = `gx mcp add [--global | --project] [--no-login] [--header K=V]... NAME URL
       gx mcp add [--global | --project] [--env K=V]... NAME -- COMMAND [ARGS...]
       gx mcp add [--global | --project] [--no-login] slack
  --global    write ~/.gx/mcp.json, the default
  --project   write ./.mcp.json
  --no-login  don't sign in to an HTTP server that needs a login`
const removeUsage = "gx mcp remove [--global | --project] NAME"

var headerToken = regexp.MustCompile("^[!#$%&'*+.^_`|~A-Za-z0-9-]+$")

func validHTTPHeader(key, value string) bool {
	normalized := strings.ToLower(key)
	reserved := slices.Contains([]string{"accept", "accept-encoding", "connection", "content-length", "content-type", "host", "last-event-id", "mcp-method", "mcp-name", "mcp-protocol-version", "mcp-session-id", "transfer-encoding"}, normalized) || strings.HasPrefix(normalized, "mcp-param-")
	badValue := strings.IndexFunc(value, func(c rune) bool { return c < 32 && c != '\t' || c == 127 }) >= 0
	return !reserved && !badValue && headerToken.MatchString(key)
}

type editRequest struct {
	name, scope string
	checkLogin  bool
	definition  json.RawMessage
}

func parseEdit(op string, args []string) (editRequest, error) {
	var r editRequest
	var noLogin bool
	var words, command []string
	if end := slices.Index(args, "--"); end >= 0 {
		if op != "add" {
			return r, UsageError{"gx mcp remove takes no command after --."}
		}
		command, args = args[end+1:], args[:end]
	}
	headers, env := map[string]string{}, map[string]string{}
	for i := 0; i < len(args); i++ {
		arg, attached, hasValue := splitOption(args[i])
		switch {
		case arg == "--profile":
			return r, UsageError{"gx mcp " + op + ": --profile was removed; use --global"}
		case arg == "--global" || arg == "--project" || op == "add" && arg == "--no-login":
			if hasValue {
				return r, UsageError{"gx mcp " + op + ": " + arg + " doesn't take a value"}
			}
			if arg == "--no-login" {
				noLogin = true
				continue
			}
			if r.scope != "" && r.scope != arg {
				return r, UsageError{"Use --project or --global, not both."}
			}
			r.scope = arg
		case op == "add" && (arg == "--header" || arg == "--env"):
			if !hasValue {
				i++
				if i >= len(args) {
					return r, UsageError{"gx mcp add: " + arg + " needs a value"}
				}
				attached = args[i]
			}
			if arg == "--env" && len(headers) > 0 || arg == "--header" && len(env) > 0 {
				return r, UsageError{"--env is for stdio servers and --header for HTTP ones."}
			}
			key, value, ok := strings.Cut(attached, "=")
			if !ok || key == "" {
				return r, UsageError{arg + " needs KEY=VALUE."}
			}
			if strings.Contains(variable.ReplaceAllString(value, ""), "${") {
				return r, errors.New("invalid environment variable reference")
			}
			if arg == "--env" {
				env[key] = value
				continue
			}
			for existing := range headers {
				if strings.EqualFold(existing, key) {
					return r, errors.New("duplicate HTTP header")
				}
			}
			if !validHTTPHeader(key, value) {
				return r, errors.New("invalid HTTP header")
			}
			headers[key] = value
		case arg != "-" && strings.HasPrefix(arg, "-"):
			return r, UsageError{"gx mcp " + op + ": " + flagDiagnostic(op, arg, false)}
		default:
			words = append(words, arg)
		}
	}
	if op == "remove" && len(words) != 1 {
		return r, UsageError{"gx mcp remove needs one server NAME."}
	}
	if len(words) == 0 {
		return r, UsageError{"gx mcp add needs a NAME."}
	}
	r.name = words[0]
	if !configuredName(r.name) || (op == "add" && !validName.MatchString(r.name)) {
		return r, UsageError{"'" + safeText(r.name) + "' can't be a server name: use letters, digits, '-' and '_'."}
	}
	if op == "remove" {
		return r, nil
	}
	cfg := map[string]any{}
	if command != nil {
		if len(words) != 1 {
			return r, UsageError{"gx mcp add takes a URL or a command after --, not both."}
		}
		if len(command) == 0 || command[0] == "" {
			return r, UsageError{"gx mcp add needs a command after --."}
		}
		if len(headers) > 0 {
			return r, UsageError{"--header is for HTTP servers; use --env for a command."}
		}
		for _, arg := range command {
			if strings.Contains(variable.ReplaceAllString(arg, ""), "${") {
				return r, errors.New("invalid environment variable reference")
			}
		}
		cfg["command"] = command[0]
		if len(command) > 1 {
			cfg["args"] = command[1:]
		}
		if len(env) > 0 {
			cfg["env"] = env
		}
	} else {
		if len(words) == 1 && r.name == "slack" {
			words = append(words, "https://mcp.slack.com/mcp")
		}
		if len(words) != 2 {
			return r, UsageError{"gx mcp add needs a URL, or -- and a command."}
		}
		endpoint := words[1]
		if !strings.HasPrefix(endpoint, "https://") && !strings.HasPrefix(endpoint, "http://") {
			return r, UsageError{"'" + safeText(endpoint) + "' isn't a URL. A stdio server's command goes after --."}
		}
		if len(env) > 0 {
			return r, UsageError{"--env is for stdio servers; use --header for HTTP."}
		}
		if strings.Contains(variable.ReplaceAllString(endpoint, ""), "${") {
			return r, errors.New("invalid environment variable reference")
		}
		if strings.Contains(endpoint, "#") || strings.IndexFunc(endpoint, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return r, errors.New("invalid space, control character or fragment in MCP URL")
		}
		r.checkLogin = !noLogin && r.scope != "--project"
		cfg["type"] = "http"
		cfg["url"] = endpoint
		if len(headers) > 0 {
			cfg["headers"] = headers
		}
	}
	r.definition, _ = json.Marshal(cfg)
	// Validate static fields without requiring referenced variables to be set yet.
	source := "profile"
	if r.scope == "--project" {
		source = "project"
	}
	return r, loadServer(&Server{Source: source}, r.definition, false, true)
}

const maxConfigEditBytes = 1 << 20

type configDocument struct {
	path, label     string
	info            os.FileInfo
	fields, servers []entry
	key             int
	tooDeep         bool
}

// Count only container delimiters outside JSON strings. The parser still
// validates the document before any entry is used.
func exceedsEditDepth(data []byte) bool {
	depth := 0
	quoted := false
	for i := 0; i < len(data); i++ {
		if quoted {
			switch data[i] {
			case '\\':
				i++
			case '"':
				quoted = false
			}
			continue
		}
		switch data[i] {
		case '"':
			quoted = true
		case '[', '{':
			depth++
			if depth > 64 {
				return true
			}
		case ']', '}':
			depth--
		}
	}
	return false
}

func (d *configDocument) read() error {
	info, err := os.Lstat(d.path)
	d.key = -1
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(d.path)
		if err != nil {
			return err
		}
		return fmt.Errorf("%s links to %s; edit the target directly", d.label, safeText(target))
	}
	if !info.Mode().IsRegular() || info.Size() > maxConfigEditBytes {
		return fmt.Errorf("invalid MCP file %s", d.label)
	}
	f, err := os.Open(d.path)
	if err != nil {
		return err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, opened) {
		return errors.New("MCP file changed during edit")
	}
	linked, err := hasHardLinks(f, opened)
	if err != nil {
		return err
	}
	if linked {
		return fmt.Errorf("%s has another hard link; edit it by hand", d.label)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxConfigEditBytes+1))
	if err != nil {
		return err
	}
	d.info = opened
	if len(data) <= maxConfigEditBytes && len(bytes.Trim(data, " \t\r\n")) == 0 {
		return nil
	}
	d.tooDeep = exceedsEditDepth(data)
	if len(data) > maxConfigEditBytes || (!d.tooDeep && !json.Valid(data)) {
		return fmt.Errorf("%s isn't valid MCP configuration", d.label)
	}
	if !d.tooDeep {
		if err = uniqueKeys(data); err != nil {
			return fmt.Errorf("%s: %w", d.label, err)
		}
	}
	d.fields, err = readObject(data, d.tooDeep)
	if err != nil {
		return err
	}
	for i, e := range d.fields {
		if e.name != "mcpServers" && (e.name != "mcp" || d.label == ".mcp.json") {
			continue
		}
		if d.key >= 0 {
			return fmt.Errorf("%s has both mcp and mcpServers; merge them into one", d.label)
		}
		d.key = i
		d.servers, err = members(e.raw)
		if err != nil {
			return fmt.Errorf("%s: %w", d.label, err)
		}
	}
	return nil
}

// A profile can contain arbitrary metadata. Only flag a lookalike key when
// its value actually contains a server-shaped entry.
func (d *configDocument) misspelledKey(name string) string {
	if d.label == ".mcp.json" {
		return ""
	}
	for _, field := range d.fields {
		if field.name == "mcpServers" || field.name == "mcp" {
			continue
		}
		normalized := strings.Map(func(c rune) rune {
			switch {
			case c >= 'A' && c <= 'Z':
				return c + 'a' - 'A'
			case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
				return c
			}
			return -1
		}, field.name)
		switch normalized {
		case "mcpserver", "mcpservers", "modelcontextprotocol", "modelcontextprotocolserver", "modelcontextprotocolservers", "servers":
		default:
			continue
		}
		entries, err := members(field.raw)
		if err != nil {
			continue
		}
		for _, candidate := range entries {
			if name != "" && name != candidate.name {
				continue
			}
			var obj map[string]json.RawMessage
			if json.Unmarshal(candidate.raw, &obj) != nil {
				continue
			}
			cmd, url := obj["command"], obj["url"]
			var kind string
			_ = json.Unmarshal(obj["type"], &kind)
			if !(len(cmd) > 0 && (cmd[0] == '"' || cmd[0] == '[') || len(url) > 0 && url[0] == '"' || slices.Contains([]string{"local", "stdio", "http", "streamable-http", "sse"}, kind)) {
				continue
			}
			real := "mcpServers"
			if d.key >= 0 {
				real = d.fields[d.key].name
			}
			key := field.name
			cut := len(key) > 128
			if cut {
				key = key[:128]
				for !utf8.ValidString(key) {
					key = key[:len(key)-1]
				}
			}
			shown, truncated := boundedName(key)
			if cut || truncated {
				return fmt.Sprintf(`the key that starts with "%s" looks like a misspelling of "%s", so gx doesn't read it. Move its servers into "%s", then delete that key`, shown, real, real)
			}
			return fmt.Sprintf(`the key "%s" looks like a misspelling of "%s", so gx doesn't read it. Move its servers into "%s", then delete "%s"`, shown, real, real, shown)
		}
	}
	return ""
}

func uniqueKeys(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var visit func() error
	visit = func() error {
		t, err := dec.Token()
		if err != nil {
			return err
		}
		delim, ok := t.(json.Delim)
		if !ok {
			return nil
		}
		var keys map[string]bool
		if delim == '{' {
			keys = map[string]bool{}
		}
		for dec.More() {
			if keys != nil {
				k, err := dec.Token()
				if err != nil {
					return err
				}
				name := k.(string)
				if keys[name] {
					return errDuplicate
				}
				keys[name] = true
			}
			if err := visit(); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	}
	return visit()
}

func objectBytes(entries []entry) []byte {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, e := range entries {
		if i > 0 {
			b.WriteByte(',')
		}
		key, _ := json.Marshal(e.name)
		b.Write(key)
		b.WriteByte(':')
		b.Write(e.raw)
	}
	b.WriteByte('}')
	return b.Bytes()
}

func (d *configDocument) save() error {
	if d.key < 0 {
		d.key = len(d.fields)
		d.fields = append(d.fields, entry{name: "mcpServers"})
	}
	d.fields[d.key].raw = objectBytes(d.servers)
	var buf bytes.Buffer
	if err := json.Indent(&buf, objectBytes(d.fields), "", "  "); err != nil {
		return err
	}
	buf.WriteByte('\n')
	if buf.Len() > maxConfigEditBytes {
		return errors.New("edited MCP configuration exceeds 1 MiB")
	}
	dir := filepath.Dir(d.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(dir, ".gx-mcp-*")
	if err != nil {
		return err
	}
	defer os.Remove(stage)
	mode := os.FileMode(0600)
	if d.label == ".mcp.json" {
		mode = 0666
	}
	f, err := os.OpenFile(filepath.Join(stage, "mcp.json"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if d.info != nil && d.label == ".mcp.json" {
		if err = f.Chmod(d.info.Mode().Perm()); err != nil {
			return err
		}
	}
	if _, err = f.Write(buf.Bytes()); err != nil {
		return err
	}
	if err = f.Sync(); err != nil {
		return err
	}
	if err = f.Close(); err != nil {
		return err
	}
	if d.info == nil {
		if err = os.Link(f.Name(), d.path); err != nil {
			return err
		}
	} else {
		current, err := os.Lstat(d.path)
		if err != nil {
			return err
		}
		if !os.SameFile(d.info, current) || d.info.Size() != current.Size() || d.info.ModTime() != current.ModTime() {
			return errors.New("MCP file changed during edit")
		}
		if err = os.Rename(f.Name(), d.path); err != nil {
			return err
		}
	}
	return filelock.SyncDir(dir)
}

func editConfig(ctx context.Context, storage, cwd, op string, r editRequest, out io.Writer) error {
	docs := []configDocument{{path: filepath.Join(storage, "mcp.json"), label: "$GX_HOME/mcp.json"}, {path: filepath.Join(cwd, ".mcp.json"), label: ".mcp.json"}}
	switch {
	case r.scope == "--project":
		docs = docs[1:]
	case r.scope == "--global" || op == "add":
		docs = docs[:1]
	}
	var target *configDocument
	index := -1
	for i := range docs {
		d := &docs[i]
		dir := filepath.Dir(d.path)
		if canonical, err := filepath.EvalSymlinks(dir); err == nil {
			dir = canonical
		}
		path, err := filepath.Abs(filepath.Join(dir, filepath.Base(d.path)))
		if err != nil {
			return err
		}
		lock, err := filelock.ForPath(ctx, path)
		if err != nil {
			return err
		}
		defer lock.Close()
		if err = d.read(); err != nil {
			return err
		}
		pos := slices.IndexFunc(d.servers, func(e entry) bool { return e.name == r.name })
		if op == "add" {
			if pos >= 0 {
				return fmt.Errorf("Couldn't add %s to %s: that name is already in the file; remove it first.", r.name, d.label)
			}
			target = d
			break
		}
		if pos >= 0 {
			if target != nil {
				return UsageError{r.name + " is in both $GX_HOME/mcp.json and .mcp.json. Add --global or --project."}
			}
			target = d
			index = pos
		}
	}
	if target == nil {
		label := docs[0].label
		if len(docs) > 1 {
			label += " or " + docs[1].label
		}
		msg := fmt.Sprintf("No MCP server named %s in %s.", r.name, label)
		if why := docs[0].misspelledKey(r.name); why != "" {
			msg += "\n" + why + "."
		}
		return errors.New(msg)
	}
	var removed struct{ URL string }
	action, prep := "Added", "to"
	if op == "add" {
		target.servers = append(target.servers, entry{name: r.name, raw: r.definition})
	} else {
		action, prep = "Removed", "from"
		_ = json.Unmarshal(target.servers[index].raw, &removed)
		target.servers = slices.Delete(target.servers, index, index+1)
	}
	if target.tooDeep {
		return fmt.Errorf("Couldn't %s %s %s %s: the file is nested more than 64 levels deep; flatten it by hand first.", op, r.name, prep, target.label)
	}
	if why := target.misspelledKey(""); why != "" {
		return fmt.Errorf("Couldn't %s %s %s %s: %s.", op, r.name, prep, target.label, why)
	}
	if err := target.save(); err != nil {
		return err
	}
	suffix := ""
	if removed.URL != "" {
		s := Server{Name: r.name, Source: "profile", endpoint: expandConfigValue(removed.URL)}
		if target.path == filepath.Join(cwd, ".mcp.json") {
			s.Source = "project"
		}
		deleted, err := forgetRemovedLogin(ctx, storage, cwd, s)
		if err != nil {
			return fmt.Errorf("Removed %s from %s, but couldn't delete its saved login: %w. Once that's fixed, add it back and run gx mcp logout %s to delete it.", r.name, target.label, err, commandWord(r.name))
		}
		if deleted {
			suffix = ", and deleted its login"
		}
	}
	_, err := fmt.Fprintf(out, "%s %s %s %s%s.\n", action, r.name, prep, target.label, suffix)
	return err
}
