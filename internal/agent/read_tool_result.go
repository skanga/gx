package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/session"
)

type resultSelector struct {
	Search json.RawMessage `json:"search"`
	Handle string
	Query  string
	Start  *uint64 `json:"start_byte"`
	Count  *uint64 `json:"byte_count"`
}

func (a *Agent) readToolResult(ctx context.Context, call model.Call, lifecycle *toolHooks) error {
	var args map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
		return a.recordSkipped(call, "invalid", "expected an object for read_tool_result")
	}
	raw := []byte(call.Arguments)
	if nested, ok := args["request"]; ok {
		raw = nested
		var encoded string
		if json.Unmarshal(nested, &encoded) == nil {
			raw = []byte(encoded)
		}
	}
	var req resultSelector
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return a.recordSkipped(call, "invalid", err.Error())
	}
	req.Handle = strings.TrimSpace(req.Handle)
	if strings.HasPrefix(req.Handle, "image-result-") && !strings.HasSuffix(req.Handle, ".txt") {
		req.Handle += ".txt"
	}
	var phrases []string
	if req.Search != nil {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return a.recordSkipped(call, "invalid", err.Error())
		}
		if h := fields["handle"]; h != nil && string(h) != "null" {
			return a.recordSkipped(call, "invalid", "search takes no handle; use query to find text inside one handle")
		}
		var phrase string
		if json.Unmarshal(req.Search, &phrase) == nil {
			phrases = []string{phrase}
		} else if json.Unmarshal(req.Search, &phrases) != nil {
			phrases = nil
		}
		valid := len(phrases) >= 1 && len(phrases) <= 3
		for _, p := range phrases {
			if strings.TrimSpace(p) == "" {
				valid = false
			}
		}
		if !valid {
			return a.recordSkipped(call, "invalid", "search requires one to three nonempty strings")
		}
	} else if req.Handle == "" || (req.Start != nil && *req.Start == 0) || (req.Count != nil && *req.Count == 0) {
		return a.recordSkipped(call, "invalid", "read_tool_result requires a handle and positive byte positions")
	}
	if err := a.Session.Start(call, "Read previously available session output"); err != nil {
		return err
	}
	var text string
	var err error
	var imageHandle string
	var opened *session.OpenedRecord
	if phrases != nil {
		text, err = a.Session.SearchArchive(phrases)
	} else if strings.HasPrefix(req.Handle, "image-result-") {
		if req.Query != "" || req.Start != nil && *req.Start != 1 {
			err = errors.New("Stored images are read as complete images. Use the handle without a query or byte offset.")
		} else if err = a.Session.RecallToolImages(req.Handle); err == nil {
			imageHandle = req.Handle
			text = "Stored tool images attached to this result."
		}
	} else if session.IsShellReplay(req.Handle) {
		var f *os.File
		f, err = a.Session.OpenShellReplay(req.Handle)
		if err == nil {
			text, err = req.readReplay(ctx, f)
			f.Close()
		}
	} else {
		text, err = a.Session.ToolResult(req.Handle)
		if err == nil {
			opened = session.DescribeOpenedRecord(req.Handle, text)
			text, err = req.render(text)
		}
	}
	status := "completed"
	if err != nil {
		status = "error"
		text = err.Error()
	}
	text, err = lifecycle.finish(ctx, call, status, session.ToolResultRecord{Text: text, ImageHandle: imageHandle, OpenedRecord: opened})
	if err != nil {
		return err
	}
	if a.ToolEvent != nil {
		a.ToolEvent(call, "", status, text, nil)
	}
	if !a.groupsTool(call) {
		a.printToolResult(text+"\n", status != "completed")
	}
	return nil
}

func (r resultSelector) render(text string) (string, error) {
	if r.Query != "" {
		query := strings.TrimSpace(r.Query)
		if query == "" {
			return "", errors.New("InvalidQuery")
		}
		var out strings.Builder
		encoded, _ := json.Marshal(query)
		fmt.Fprintf(&out, "<tool_result_query handle=\"%s\">\nquery: %s\n", r.Handle, encoded)
		matches, line := 0, 1
		for {
			head, tail, more := strings.Cut(text, "\n")
			if strings.Contains(head, query) {
				fmt.Fprintf(&out, "%d|%s\n", line, head)
				matches++
			}
			if !more || matches >= 50 || out.Len() >= 64<<10 {
				break
			}
			text = tail
			line++
		}
		if matches == 0 {
			out.WriteString("(no matches)\n")
		}
		out.WriteString("</tool_result_query>")
		return out.String(), nil
	}
	start, count := 0, 8192
	if r.Start != nil {
		start = int(min(*r.Start-1, uint64(len(text))))
	}
	if r.Count != nil {
		count = int(min(*r.Count, uint64(64<<10)))
	}
	end := start + min(len(text)-start, count)
	for start < len(text) && !utf8.RuneStart(text[start]) {
		start++
	}
	for end > 0 && end < len(text) && !utf8.RuneStart(text[end]) {
		end--
	}
	return fmt.Sprintf("<tool_result handle=\"%s\" start_byte=\"%d\" end_byte=\"%d\" total_bytes=\"%d\">\n%s\n</tool_result>", r.Handle, start+1, max(start, end), len(text), text[start:max(end, start)]), nil
}
