package mcp

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	imagefile "gx/internal/attachment"
	"gx/internal/jsonwire"
)

var ErrCommandTool = errors.New("MCP tool returned an error")

func ValidateCommandArguments(args string) error {
	d := json.NewDecoder(strings.NewReader(args))
	d.UseNumber()
	value, why := decodeToolValue(d, 0)
	if why == toolOverLimit {
		return errors.New("the arguments nest deeper than 128 levels.")
	}
	if _, ok := value.(map[string]any); !ok || why != "" || !utf8.ValidString(args) {
		return errors.New(`the arguments must be one JSON object, such as '{"team":"ENG"}'.`)
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New(`the arguments must be one JSON object, such as '{"team":"ENG"}'.`)
	}
	return nil
}

func (r *Runtime) ResolveCommandTool(name string) error {
	if !strings.HasPrefix(name, "mcp_") || !validName.MatchString(name) || r.hidden(name) {
		return fmt.Errorf("No MCP tool named %s is available to this agent.", inline(name, 256))
	}
	_, err := r.find(name)
	return err
}

func commandText(text string) string {
	if strings.ContainsRune(text, 0) {
		text = fmt.Sprintf("binary or non-utf8 tool output omitted (%d bytes)", len(text))
	}
	return text
}

func commandLine(text string) string {
	text = commandText(text)
	if strings.HasSuffix(text, "\n") {
		return text
	}
	return text + "\n"
}

// Project strings to the same text representation used in command output while
// retaining field order and numeric tokens from the server.
func commandJSON(raw json.RawMessage) ([]byte, error) {
	return compactServerJSON(raw, 127, true)
}

func compactServerJSON(raw json.RawMessage, maxDepth int, omitBinary bool) ([]byte, error) {
	if exceedsDepth(string(raw), maxDepth) {
		return nil, errors.New("MCP server reply is nested deeper than 128 levels")
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, raw); err != nil {
		return nil, err
	}
	data := compact.Bytes()
	if !utf8.Valid(data) {
		return nil, errors.New("invalid UTF-8 in MCP result")
	}
	if !bytes.ContainsRune(data, '\\') {
		return data, nil
	}
	var out bytes.Buffer
	last := 0
	for i := 0; i < len(data); i++ {
		if data[i] != '"' {
			continue
		}
		start := i
		escaped := false
		for i++; data[i] != '"'; i++ {
			if data[i] != '\\' {
				continue
			}
			escaped = true
			i++
			if data[i] == 'u' {
				v, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
				i += 4
				if utf16.IsSurrogate(rune(v)) {
					if v > 0xdbff || len(data) < i+7 || string(data[i+1:i+3]) != "\\u" {
						return nil, errors.New("invalid surrogate in MCP result")
					}
					next, err := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
					if err != nil || next < 0xdc00 || next > 0xdfff {
						return nil, errors.New("invalid surrogate in MCP result")
					}
					i += 6
				}
			}
		}
		if !escaped {
			continue
		}
		var value string
		if err := json.Unmarshal(data[start:i+1], &value); err != nil {
			return nil, err
		}
		if omitBinary && strings.ContainsRune(value, 0) && (i+1 == len(data) || data[i+1] != ':') {
			value = fmt.Sprintf("binary or non-utf8 tool output omitted (%d bytes)", len(value))
		}
		out.Write(data[last:start])
		enc := json.NewEncoder(&out)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(value); err != nil {
			return nil, err
		}
		out.Truncate(out.Len() - 1)
		last = i + 1
	}
	if last == 0 {
		return data, nil
	}
	out.Write(data[last:])
	return out.Bytes(), nil
}

// Preserve projected items verbatim. Re-encoding them with json.Marshal
// would expand HTML characters and change the model's byte budget.
func commandArray(items []json.RawMessage) []byte {
	var arr bytes.Buffer
	arr.WriteByte('[')
	for i, item := range items {
		if i > 0 {
			arr.WriteByte(',')
		}
		arr.Write(item)
	}
	arr.WriteByte(']')
	return arr.Bytes()
}

func commandObject(fields []entry) []byte {
	var out bytes.Buffer
	out.WriteByte('{')
	for i, f := range fields {
		if i != 0 {
			out.WriteByte(',')
		}
		out.Write(f.key)
		out.WriteByte(':')
		out.Write(f.raw)
	}
	out.WriteByte('}')
	return out.Bytes()
}

// The model projection removes inline bytes and appends a delivery description.
func commandMedia(raw json.RawMessage, binaryField, delivery string) ([]byte, error) {
	fields, err := members(raw)
	if err != nil {
		return nil, err
	}
	for i, f := range fields {
		if f.name == binaryField {
			fields[i] = fields[len(fields)-1]
			fields = fields[:len(fields)-1]
			break
		}
	}
	value, _ := json.Marshal(delivery)
	for i, f := range fields {
		if f.name == "delivery" {
			fields[i].raw = value
			return commandObject(fields), nil
		}
	}
	return commandObject(append(fields, entry{key: []byte(`"delivery"`), raw: value})), nil
}

func commandData(m Match, result map[string]json.RawMessage, limit int) (string, error) {
	if kind := result["resultType"]; kind != nil && string(kind) != `"complete"` {
		return "", errors.New("MCP tool did not return a complete result")
	}
	var outcome error
	flag := "false"
	switch string(result["isError"]) {
	case "", "false":
	case "true":
		flag = "true"
		outcome = ErrCommandTool
	default:
		return "", errors.New("MCP tool result isError must be a boolean")
	}
	content, texts, err := projectToolContent(result["content"], nil)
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
	// Server and tool names are part of the envelope whose size fx compares.
	server, _ := json.Marshal(m.Server)
	tool, _ := json.Marshal(m.Name)
	envelope := len(`{"server":,"tool":,"result":{"content":,"isError":}}`) + len(server) + len(tool) + len(content) + len(flag)
	if structured != nil {
		envelope += len(`,"structuredContent":`) + len(structured)
	}
	if envelope > limit {
		text := strings.Join(texts, "\n")
		return commandLine(fitCommandText(text, m, envelope, limit)), outcome
	}
	if len(structured) > 0 && string(structured) != "null" {
		if fields, err := members(structured); err == nil && len(fields) == 1 && fields[0].name == "result" && len(fields[0].raw) > 0 && fields[0].raw[0] == '"' {
			var value string
			if json.Unmarshal(fields[0].raw, &value) == nil {
				return commandLine(value), outcome
			}
		}
		return string(structured) + "\n", outcome
	}
	if len(texts) > 0 {
		var lines strings.Builder
		for _, t := range texts {
			lines.WriteString(commandLine(t))
		}
		return lines.String(), outcome
	}
	return `{"content":` + string(content) + `,"isError":` + flag + "}\n", outcome
}

// Count the encoded text inside the truncated JSON envelope. Keep only whole
// UTF-8 characters and reserve room for the marker before choosing the prefix.
func fitCommandText(text string, m Match, original, limit int) string {
	marker := fmt.Sprintf("\n... [mcp tool result truncated for %s/%s: original %d bytes; cap is %d bytes]\n", m.Server, m.Name, original, limit)
	header := fmt.Sprintf(`{"server":%q,"tool":%q,"result":{"content":[{"type":"text","text":""}],"truncated":true,"original_bytes":%d,"cap_bytes":%d}}`, m.Server, m.Name, original, limit)
	if text == "" {
		return marker
	}
	budget := limit - len(header)
	markerBytes := len(marker) + 2 // Both newlines become two-byte JSON escapes.
	length, keep := 0, 0
	for i, r := range text {
		length += jsonRuneBytes(r)
		if length <= budget-markerBytes {
			keep = i + utf8.RuneLen(r)
		}
		if length > budget {
			return text[:keep] + marker
		}
	}
	return text
}

func jsonRuneBytes(r rune) int {
	switch r {
	case '"', '\\', '\n', '\r', '\t', '\b', '\f':
		return 2
	}
	if r < 32 {
		return 6
	}
	return utf8.RuneLen(r)
}

// Error output can go directly to a terminal. Preserve lines while making
// control characters visible, including a lone carriage return.
func CommandDiagnostic(text string) string {
	text = strings.TrimSuffix(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	var out strings.Builder
	for _, r := range text {
		switch {
		case r == '\n':
			out.WriteRune(r)
		case r < 32 || r == 127:
			fmt.Fprintf(&out, "\\x%02x", r)
		case r >= 0x80 && r <= 0x9f, r >= 0x200b && r <= 0x200f, r >= 0x2028 && r <= 0x202e, r >= 0x2060 && r <= 0x206f, r == 0xfeff:
			fmt.Fprintf(&out, "\\u{%04x}", r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

const maxContentTextBytes = 8 << 20

func projectToolContent(content []byte, images *toolImageList) ([]byte, []string, error) {
	if exceedsDepth(string(content), 127) {
		return nil, nil, errors.New("MCP server reply is nested deeper than 128 levels")
	}
	if !jsonwire.Valid(content) {
		return nil, nil, errors.New("invalid JSON in MCP tool result")
	}
	var items []json.RawMessage
	if json.Unmarshal(content, &items) != nil || items == nil {
		return nil, nil, errors.New("MCP tool result must contain a content array")
	}
	if len(items) > 256 {
		return nil, nil, errors.New("MCP tool result exceeds 256 content items")
	}
	var texts []string
	changed := false
	for i, raw := range items {
		fields, err := object(raw)
		var kind, mime string
		if err != nil || json.Unmarshal(fields["type"], &kind) != nil || kind == "" {
			return nil, nil, errors.New("invalid MCP content item")
		}
		if _, err := resultMetadata(fields["_meta"]); err != nil {
			return nil, nil, err
		}
		if err := validateResultAnnotations(fields["annotations"]); err != nil {
			return nil, nil, err
		}
		switch kind {
		case "text":
			var text *string
			if json.Unmarshal(fields["text"], &text) != nil || text == nil || len(*text) > maxContentTextBytes {
				return nil, nil, errors.New("invalid MCP text item")
			}
			if images == nil {
				texts = append(texts, commandText(*text))
			}
		case "image", "audio":
			if e := images.add(fields, kind); e != nil {
				return nil, nil, e
			}
			delivery := "unsupported media; content was not sent to the model"
			if kind == "image" && json.Unmarshal(fields["mimeType"], &mime) == nil && imagefile.SupportedImageType(mime) {
				delivery = "image content"
			}
			items[i], err = commandMedia(raw, "data", delivery)
			changed = true
		case "resource":
			resource, e := object(fields["resource"])
			if e != nil {
				return nil, nil, errors.New("invalid MCP embedded resource")
			}
			if e := images.add(resource, "resource"); e != nil {
				return nil, nil, e
			}
			if resource["blob"] != nil {
				delivery := "binary resource content was not sent to the model"
				_ = json.Unmarshal(resource["mimeType"], &mime)
				if imagefile.SupportedImageType(mime) {
					delivery = "image content"
				}
				projected, e := commandMedia(fields["resource"], "blob", delivery)
				if e != nil {
					return nil, nil, e
				}
				fields, e := members(raw)
				if e != nil {
					return nil, nil, e
				}
				for j := range fields {
					if fields[j].name == "resource" {
						fields[j].raw = projected
					}
				}
				items[i] = commandObject(fields)
				changed = true
			}
		case "resource_link":
			if !validResourceLink(raw) {
				return nil, nil, errors.New("invalid MCP resource link")
			}
		default:
			return nil, nil, errors.New("unsupported MCP content item type")
		}
		if err != nil {
			return nil, nil, err
		}
	}
	if changed {
		content = commandArray(items)
	}
	content, err := commandJSON(content)
	return content, texts, err
}

func validResourceLink(raw json.RawMessage) bool {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var link map[string]any
	if d.Decode(&link) != nil {
		return false
	}
	uri, hasURI := link["uri"].(string)
	name, hasName := link["name"].(string)
	if !hasURI || len(uri) > 1<<20 || !hasName || len(name) > titleLimit ||
		!optionalText(link, "title", titleLimit) || !optionalText(link, "description", 64<<10) ||
		!optionalText(link, "mimeType", titleLimit) {
		return false
	}
	if icons, ok := link["icons"]; ok && !validToolIcons(icons) {
		return false
	}
	if size, ok := link["size"]; ok {
		n, ok := size.(json.Number)
		if !ok || !argumentNumber(n.String(), true) {
			return false
		}
		mantissa, _, _ := strings.Cut(strings.ToLower(n.String()), "e")
		if strings.Trim(mantissa, "-.0") == "" {
			return true
		}
		value := decimal(json.RawMessage(n))
		return value != nil && value.IsInt() && value.Num().IsUint64()
	}
	return true
}
