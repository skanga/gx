package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"unicode/utf8"

	"gx/internal/session"
	"gx/internal/workspace"
)

type resultSelector workspace.ResultSelector

func (a *Agent) readToolResult(ctx context.Context, action *workspace.Action, lifecycle *toolHooks) error {
	call := action.Call
	req := resultSelector(*action.ResultRead)
	var text string
	var err error
	var imageHandle string
	var opened *session.OpenedRecord
	if req.Phrases != nil {
		text, err = a.Session.SearchArchive(req.Phrases)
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
