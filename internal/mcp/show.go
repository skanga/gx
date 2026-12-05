package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"unicode/utf8"
)

var ErrReported = errors.New("MCP server is not ready")

func show(ctx context.Context, cwd string, s Server, out io.Writer, asJSON bool) error {
	result := struct {
		Server
		Version *string `json:"version"`
		URL     *string `json:"url"`
		Command *string `json:"command"`
	}{Server: s}
	result.Tools = []Tool{}
	if s.Transport == "stdio" {
		result.Command = &s.target
	} else {
		result.URL = &s.target
	}
	if s.Status == "not_started" {
		if s.Transport == "stdio" || s.Transport == "http" {
			ver, err := inspectServer(ctx, cwd, &result.Server)
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if err != nil {
				msg := safeText(err.Error())
				result.Status = "failed"
				result.Error = &msg
			} else {
				result.Status = "ready"
				result.Version = &ver
			}
		} else {
			result.Status = "not_supported"
		}
	}
	if asJSON {
		if err := json.NewEncoder(out).Encode(result); err != nil {
			return err
		}
	} else {
		var b strings.Builder
		status := strings.ReplaceAll(result.Status, "_", " ")
		if result.Status == "ready" {
			if result.ToolsError != nil {
				status += ", tool list refused"
			} else {
				status += ", " + toolCount(len(result.Tools))
			}
		}
		fmt.Fprintf(&b, "%s\n  status     %s\n", s.Name, status)
		if result.ToolsError != nil {
			fmt.Fprintf(&b, "  tool list  refused: %s\n", safeText(*result.ToolsError))
		}
		if n := result.ToolsLeftOut; n != nil {
			fmt.Fprintf(&b, "  left out   %s: %s\n", toolCount(n.Count), n.Reason)
		}
		if result.Version != nil {
			fmt.Fprintf(&b, "  version    %s\n", *result.Version)
		}
		fmt.Fprintf(&b, "  transport  %s\n", s.Transport)
		if result.Command != nil {
			fmt.Fprintf(&b, "  command    %s\n", safeText(*result.Command))
		} else {
			fmt.Fprintf(&b, "  url        %s\n", safeText(s.target))
		}
		fmt.Fprintf(&b, "  source     %s\n", s.label)
		if result.Error != nil {
			fmt.Fprintf(&b, "  error      %s\n", *result.Error)
		}
		if result.Status == "waiting_for_approval" {
			fmt.Fprintf(&b, "  next       gx mcp approve %s\n", s.Name)
		}
		if len(result.Tools) > 0 {
			fmt.Fprintf(&b, "  tools      %d\n", len(result.Tools))
			width := 0
			for _, t := range result.Tools {
				width = max(width, utf8.RuneCountInString(t.Name))
			}
			for _, t := range result.Tools {
				if t.Description == "" {
					fmt.Fprintf(&b, "    %s\n", safeText(t.Name))
				} else {
					fmt.Fprintf(&b, "    %-*s  %s\n", width, safeText(t.Name), safeText(t.Description))
				}
			}
		}
		if _, err := io.WriteString(out, b.String()); err != nil {
			return err
		}
	}
	if result.Status != "ready" {
		return ErrReported
	}
	return nil
}
func toolCount(n int) string {
	if n == 1 {
		return "1 tool"
	}
	return fmt.Sprintf("%d tools", n)
}
