package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

type Form struct {
	RequestedSchema          json.RawMessage
	Metadata                 json.RawMessage
	ConfirmBrowserCompletion bool
	Browser                  *BrowserRequest
	Message                  string
	Fields                   []FormField
}
type FormField struct {
	Name, Kind, Title, Description, Format string
	Required                               bool
	Options                                []FormOption
	Default                                json.RawMessage
	min, max                               *int
	pattern                                *regexp.Regexp
	minimum, maximum, multiple             *big.Rat
}
type FormOption struct{ Value, Label string }
type FormAnswer struct {
	// OnComplete notifies an editor when the modern MCP operation finishes after URL consent.
	OnComplete func() `json:"-"`
	Action     string
	Content    map[string]json.RawMessage
}

func parseConfirmation(raw json.RawMessage) (Form, error) {
	var form Form
	if len(raw) > 128<<10 {
		return form, malformedRound
	}
	request, err := object(raw)
	if err != nil {
		return form, malformedRound
	}
	if string(request["method"]) != `"elicitation/create"` {
		return form, unsupportedInput
	}
	return parseInputParams(request["params"], modernVersion)
}

func parseInputParams(raw json.RawMessage, version string) (Form, error) {
	var form Form
	if len(raw) > 128<<10 {
		return form, malformedRound
	}
	params, err := object(raw)
	if err != nil || !jsonString(params["message"], &form.Message) {
		return form, malformedRound
	}
	if len(form.Message) > 8192 {
		return form, malformedRound
	}
	if version == "2025-06-18" && params["mode"] != nil {
		return form, unsupportedInput
	}
	form.Metadata = params["_meta"]
	if string(params["mode"]) == `"url"` {
		var destination string
		var eid string
		if version == "2025-11-25" && (!jsonString(params["elicitationId"], &eid) || len(eid) > 256) {
			return form, malformedRound
		}
		if params["requestedSchema"] != nil || version != "2025-11-25" && params["elicitationId"] != nil {
			return form, malformedRound
		}
		// The protocol requires the URL as a plain JSON string token.
		if !jsonString(params["url"], &destination) || strings.ContainsRune(string(params["url"]), '\\') {
			return form, malformedRound
		}
		form.Browser, err = browserRequest(destination)
		if err == nil {
			form.Browser.id = eid
		}
		return form, err
	}
	if mode := params["mode"]; mode != nil && string(mode) != `"form"` {
		return form, unsupportedInput
	}
	schema, err := object(params["requestedSchema"])
	if err != nil || string(schema["type"]) != `"object"` {
		return form, malformedRound
	}
	if schema["title"] != nil || schema["description"] != nil || schema["additionalProperties"] != nil && string(schema["additionalProperties"]) != "false" {
		return form, unsupportedInput
	}
	fields, err := members(schema["properties"])
	if err != nil || len(fields) > 32 {
		return form, malformedRound
	}
	required := map[string]bool{}
	if raw := schema["required"]; raw != nil {
		var names []json.RawMessage
		if json.Unmarshal(raw, &names) != nil || names == nil {
			return form, malformedRound
		}
		for _, v := range names {
			var name string
			if !jsonString(v, &name) {
				return form, malformedRound
			}
			if required[name] {
				return form, malformedRound
			}
			required[name] = true
		}
	}
	for _, entry := range fields {
		if version == "2025-06-18" {
			field, err := object(entry.raw)
			if err != nil {
				return form, malformedRound
			}
			if string(field["type"]) == `"array"` || field["pattern"] != nil || field["oneOf"] != nil {
				return form, unsupportedInput
			}
		}
		f, err := parseFormField(entry)
		if err != nil {
			return form, err
		}
		f.Required = required[f.Name]
		delete(required, f.Name)
		form.Fields = append(form.Fields, f)
	}
	if len(required) > 0 {
		return form, malformedRound
	}
	form.RequestedSchema = params["requestedSchema"]
	return form, nil
}

func parseFormField(entry entry) (FormField, error) {
	f := FormField{Name: entry.name}
	obj, err := object(entry.raw)
	if err != nil || !jsonString(obj["type"], &f.Kind) {
		return f, malformedRound
	}
	for key, dst := range map[string]*string{"title": &f.Title, "description": &f.Description, "format": &f.Format} {
		if obj[key] != nil && !jsonString(obj[key], dst) {
			return f, malformedRound
		}
	}
	if f.Name == "" || len(f.Name) > 256 || len(f.Title) > 1024 || len(f.Description) > 1024 {
		return f, malformedRound
	}
	if secretFieldText(f.Name) || secretFieldText(f.Title) {
		return f, unsupportedInput
	}
	lower, upper := "", ""
	switch f.Kind {
	case "boolean":
	case "number", "integer":
		for key, dst := range map[string]**big.Rat{"minimum": &f.minimum, "maximum": &f.maximum, "multipleOf": &f.multiple} {
			if raw := obj[key]; raw != nil {
				*dst = decimal(raw)
				if *dst == nil {
					return f, malformedRound
				}
			}
		}
		if f.multiple != nil && f.multiple.Sign() <= 0 || f.minimum != nil && f.maximum != nil && f.minimum.Cmp(f.maximum) > 0 {
			return f, malformedRound
		}
	case "string":
		switch f.Format {
		case "", "uri", "email", "date", "date-time":
		default:
			return f, unsupportedInput
		}
		if raw := obj["pattern"]; raw != nil {
			var pattern string
			if !jsonString(raw, &pattern) || len(pattern) > 512 {
				return f, malformedRound
			}
			f.pattern, err = regexp.Compile(pattern)
			if err != nil {
				return f, unsupportedInput
			}
		}
		lower, upper = "minLength", "maxLength"
		if obj["enum"] != nil || obj["oneOf"] != nil {
			f.Options, err = formOptions(obj, "oneOf")
		}
	case "array":
		items, e := object(obj["items"])
		if e != nil || (items["type"] != nil || items["anyOf"] == nil) && string(items["type"]) != `"string"` {
			return f, malformedRound
		}
		f.Options, err = formOptions(items, "anyOf")
		lower, upper = "minItems", "maxItems"
	default:
		return f, unsupportedInput
	}
	if err != nil {
		return f, err
	}
	for key, dst := range map[string]**int{lower: &f.min, upper: &f.max} {
		if key == "" || obj[key] == nil {
			continue
		}
		n, e := strconv.Atoi(string(obj[key]))
		if e != nil || n < 0 || n > 65536 || f.Kind == "array" && n > 64 {
			return f, malformedRound
		}
		*dst = &n
	}
	if f.min != nil && f.max != nil && *f.min > *f.max {
		return f, malformedRound
	}
	if raw := obj["default"]; raw != nil {
		if f.Check(raw) != nil {
			return f, malformedRound
		}
		f.Default = raw
	}
	return f, nil
}

func formOptions(obj map[string]json.RawMessage, alternatives string) ([]FormOption, error) {
	raw := obj["enum"]
	plain := raw != nil
	if !plain {
		raw = obj[alternatives]
	}
	var items []json.RawMessage
	if json.Unmarshal(raw, &items) != nil || len(items) == 0 || len(items) > 64 {
		return nil, malformedRound
	}
	var labels []json.RawMessage
	if raw := obj["enumNames"]; raw != nil && (json.Unmarshal(raw, &labels) != nil || len(labels) != len(items)) {
		return nil, malformedRound
	}
	seen := map[string]bool{}
	opts := make([]FormOption, 0, len(items))
	for i, v := range items {
		var opt FormOption
		if !plain {
			item, err := object(v)
			if err != nil {
				return nil, malformedRound
			}
			if item["description"] != nil || !jsonString(item["title"], &opt.Label) {
				return nil, malformedRound
			}
			v = item["const"]
		} else if i < len(labels) {
			if !jsonString(labels[i], &opt.Label) {
				return nil, malformedRound
			}
		}
		if !jsonString(v, &opt.Value) {
			return nil, malformedRound
		}
		if opt.Label == "" {
			opt.Label = opt.Value
		}
		if seen[opt.Value] || len(opt.Label) > 1024 {
			return nil, malformedRound
		}
		seen[opt.Value] = true
		opts = append(opts, opt)
	}
	return opts, nil
}

func (f Form) valid(values map[string]json.RawMessage) bool {
	if values == nil {
		return false
	}
	seen := 0
	for _, field := range f.Fields {
		raw, ok := values[field.Name]
		if !ok {
			if field.Required {
				return false
			}
			continue
		}
		if field.Check(raw) != nil {
			return false
		}
		seen++
	}
	return seen == len(values)
}

var uriScheme = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9+.\-]*:.+`)

func validFormString(format, s string) bool {
	switch format {
	case "date":
		_, err := time.Parse("2006-01-02", s)
		return err == nil
	case "date-time":
		_, err := time.Parse(time.RFC3339, strings.ToUpper(s))
		return err == nil
	case "uri", "email":
		if strings.IndexFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
			return false
		}
		if format == "uri" {
			return uriScheme.MatchString(s)
		}
		local, domain, ok := strings.Cut(s, "@")
		return ok && local != "" && domain != "" && !strings.Contains(domain, "@")
	}
	return true
}
func (f FormField) Check(raw json.RawMessage) error {
	var size int
	switch f.Kind {
	case "boolean":
		if string(raw) != "true" && string(raw) != "false" {
			return errors.New("Choose Yes or No.")
		}
		return nil
	case "integer", "number":
		if !argumentNumber(string(raw), f.Kind == "integer") {
			return fmt.Errorf("Enter a JSON %s.", f.Kind)
		}
		n := decimal(raw)
		if n == nil {
			return errors.New("Number is out of range.")
		}
		if f.minimum != nil && n.Cmp(f.minimum) < 0 {
			return errors.New("Number is below the minimum.")
		}
		if f.maximum != nil && n.Cmp(f.maximum) > 0 {
			return errors.New("Number exceeds the maximum.")
		}
		if f.multiple != nil && !new(big.Rat).Quo(n, f.multiple).IsInt() {
			return errors.New("Number must be a multiple of the specified increment.")
		}
		return nil
	case "string", "array":
		var values []string
		if f.Kind == "string" {
			var v string
			if !jsonString(raw, &v) {
				return errors.New("Enter text.")
			}
			values = []string{v}
			size = utf8.RuneCountInString(v)
			if len(v) > 65536 {
				return errors.New("Text exceeds the size limit.")
			}
			if f.pattern != nil && !f.pattern.MatchString(v) {
				return errors.New("Text does not match the requested pattern.")
			}
			if !validFormString(f.Format, v) {
				return fmt.Errorf("Enter a valid %s.", f.Format)
			}
		} else {
			seen := map[string]bool{}
			var arr []json.RawMessage
			if json.Unmarshal(raw, &arr) != nil || arr == nil {
				return errors.New("Select a list of choices.")
			}
			for _, elem := range arr {
				var v string
				if !jsonString(elem, &v) {
					return errors.New("Select a listed choice.")
				}
				if seen[v] {
					return errors.New("Select each choice only once.")
				}
				seen[v] = true
				values = append(values, v)
			}
			size = len(values)
		}
		for _, v := range values {
			if f.Options != nil && !slices.ContainsFunc(f.Options, func(o FormOption) bool { return o.Value == v }) {
				return errors.New("Select a listed choice.")
			}
		}
	default:
		return unsupportedInput
	}
	if f.min != nil && size < *f.min {
		return fmt.Errorf("Minimum is %d.", *f.min)
	}
	if f.max != nil && size > *f.max {
		return fmt.Errorf("Maximum is %d.", *f.max)
	}
	return nil
}

// Bound decimal expansion before constructing an exact rational.
func decimal(raw json.RawMessage) *big.Rat {
	s := string(raw)
	if !argumentNumber(s, false) {
		return nil
	}
	if i := strings.IndexAny(s, "Ee"); i >= 0 {
		e, _ := strconv.Atoi(s[i+1:])
		if e > 8192 || e < -8192 {
			return nil
		}
	}
	n, ok := new(big.Rat).SetString(s)
	if !ok {
		return nil
	}
	return n
}
