package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

// ToolProtocolError keeps the server's optional data for the model and shell
// caller. Terminal status lines can use Error without printing that payload.
type ToolProtocolError struct {
	message string
	cause   string
	data    string
}

func newToolProtocolError(e *responseError) *ToolProtocolError {
	message := e.Message
	if strings.ContainsRune(message, 0) {
		message = fmt.Sprintf("binary or non-utf8 tool output omitted (%d bytes)", len(message))
	}
	failure := &ToolProtocolError{message: fmt.Sprintf("MCP protocol error %d: %s", e.Code, message)}
	if e.Code == -32602 {
		failure.cause = rejectedArguments(message)
	}
	if e.Code != -32042 {
		failure.data = boundErrorData(e.Data)
	}
	return failure
}

func (e *ToolProtocolError) Error() string {
	if e.cause != "" {
		return e.cause
	}
	return CommandDiagnostic(model.RedactDiagnostic(e.message))
}

func (e *ToolProtocolError) Diagnostic() string {
	if e.data == "" {
		return e.message
	}
	return e.message + "; data=" + e.data
}

const errorDataLimit = 8 << 10

// The host writes floats in decimal. A six-byte number like 5e-324 can
// expand to 326 bytes. Count the whole result but retain only its prefix.
func compactErrorData(raw json.RawMessage) ([]byte, int) {
	data, err := compactServerJSON(raw, 128, false)
	if err != nil || string(data) == "null" {
		return nil, 0
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var objects []map[string]bool
	head := make([]byte, 0, min(len(data), errorDataLimit))
	total, last := 0, 0
	emit := func(part []byte) {
		total += len(part)
		head = append(head, part[:min(len(part), errorDataLimit-len(head))]...)
	}
	var scratch [330]byte
	for int(dec.InputOffset()) < len(data) {
		tok, err := dec.Token()
		if err != nil {
			return nil, 0
		}
		end := int(dec.InputOffset())
		switch v := tok.(type) {
		case json.Delim:
			switch v {
			case '{':
				objects = append(objects, map[string]bool{})
			case '}':
				objects = objects[:len(objects)-1]
			}
		case string:
			if end < len(data) && data[end] == ':' {
				keys := objects[len(objects)-1]
				if keys[v] {
					return nil, 0
				}
				keys[v] = true
			}
		case json.Number:
			if !strings.ContainsAny(string(v), ".eE") {
				continue
			}
			f, err := v.Float64()
			if err != nil {
				continue
			} // fx preserves numbers outside finite float range.
			emit(data[last : end-len(v)])
			emit(strconv.AppendFloat(scratch[:0], f, 'f', -1, 64))
			last = end
		}
	}
	emit(data[last:])
	return head, total
}

func boundErrorData(raw json.RawMessage) string {
	const limit = errorDataLimit
	total := len(raw)
	if total <= 2*limit {
		raw, total = compactErrorData(raw)
		if total <= limit {
			return string(raw)
		}
	}
	// Quote a UTF-8 prefix as a JSON string, counting its escape sequences.
	// The marker is outside the prefix budget.
	var out strings.Builder
	out.WriteByte('"')
	for pos := 0; pos < len(raw) && out.Len()+1 < limit; {
		r, n := utf8.DecodeRune(raw[pos:])
		if r == utf8.RuneError && n == 1 {
			if total > len(raw) && !utf8.FullRune(raw[pos:]) {
				break
			}
			return ""
		}
		var escape string
		switch r {
		case '"':
			escape = `\"`
		case '\\':
			escape = `\\`
		case '\b':
			escape = `\b`
		case '\f':
			escape = `\f`
		case '\n':
			escape = `\n`
		case '\r':
			escape = `\r`
		case '\t':
			escape = `\t`
		default:
			if r < 32 {
				escape = fmt.Sprintf(`\u%04x`, r)
			}
		}
		if escape != "" {
			if out.Len()+len(escape)+1 > limit {
				break
			}
			out.WriteString(escape)
		} else {
			if out.Len()+n+1 > limit {
				break
			}
			out.Write(raw[pos : pos+n])
		}
		pos += n
	}
	fmt.Fprintf(&out, ` ... [data truncated: %d bytes, cap is %d]"`, total, limit)
	return out.String()
}

var goArgumentError = regexp.MustCompile(`validating /properties/([^\n]+?): [^\n]*?has type "([^"\n]+)"[^\n]*?, want [ \t]*(?:"([^"\n]+)"|(\[[^\]\n]*\])|([^"\[\s,;][^\s,;]*))`)

func argumentType(name string) string {
	switch name {
	case "string", "number", "boolean":
		return "a " + name
	case "integer", "array", "object":
		return "an " + name
	}
	return name
}

func rejectedArguments(message string) string {
	var causes []string
	add := func(path, actual, want string) {
		cause := path + " must be " + argumentType(want)
		if actual != "" {
			cause = path + " is " + argumentType(actual) + ", the schema wants " + argumentType(want)
		}
		causes = append(causes, cause)
	}
	for _, m := range goArgumentError.FindAllStringSubmatch(message, 4) {
		add(strings.ReplaceAll(m[1], "/properties/", "."), m[2], m[3]+m[4]+m[5])
	}
	if len(causes) == 0 {
		open, close := strings.IndexByte(message, '['), strings.LastIndexByte(message, ']')
		if open >= 0 && close > open && !exceedsDepth(message[open:close+1], 128) {
			data := []byte(message[open : close+1])
			// Validate the tail even when we stop reading after four causes.
			if json.Valid(data) {
				dec := json.NewDecoder(bytes.NewReader(data))
				dec.UseNumber()
				_, _ = dec.Token()
				for len(causes) < 4 && dec.More() {
					var entry any
					if dec.Decode(&entry) != nil {
						break
					}
					issue, _ := entry.(map[string]any)
					expected, _ := issue["expected"].(string)
					if expected == "" {
						continue
					}
					received, _ := issue["received"].(string)
					parts, _ := issue["path"].([]any)
					add(issuePath(parts), received, expected)
				}
			}
		}
	}
	if len(causes) == 0 {
		return "the server rejected the call's parameters (-32602)"
	}
	if len(causes) > 3 {
		causes[3] = "and more"
	}
	cause := model.RedactDiagnostic("arguments rejected: " + strings.Join(causes, "; "))
	fields := strings.FieldsFunc(cause, func(r rune) bool { return r == ' ' || r >= '\t' && r <= '\r' })
	return model.SafeCallText(strings.Join(fields, " "), 240)
}

func issuePath(parts []any) string {
	var path strings.Builder
	for _, part := range parts {
		switch v := part.(type) {
		case string:
			if path.Len() > 0 {
				path.WriteByte('.')
			}
			path.WriteString(v)
		case json.Number:
			if index, err := v.Int64(); err == nil {
				fmt.Fprintf(&path, "[%d]", index)
			}
		}
	}
	if path.Len() == 0 {
		return "the arguments object"
	}
	return path.String()
}
