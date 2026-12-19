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

type ServerDetails struct {
	Server
	SignedIn bool    `json:"-"`
	Version  *string `json:"version"`
	URL      *string `json:"url"`
	Command  *string `json:"command"`
}

// Inspect reads the selected server through the session's existing catalog connection.
func (r *Runtime) Inspect(ctx context.Context, storage, cwd string, selected ServerCompletion) (ServerDetails, error) {
	s, err := r.selectedServer(ctx, storage, cwd, selected)
	if err != nil {
		return ServerDetails{}, err
	}
	result, err := r.inspect(ctx, *s)
	if err == nil && s.Transport == "http" && s.Source != "acp" && s.Status != "waiting_for_approval" && s.Status != "rejected" {
		_, result.SignedIn, _ = storedCredential(ctx, storage, cwd, *s, nil)
	}
	return result, err
}

func (r *Runtime) selectedServer(ctx context.Context, storage, cwd string, selected ServerCompletion) (*Server, error) {
	if _, err := r.Refresh(ctx, storage, cwd); err != nil {
		return nil, err
	}
	s := r.server(selected.Name)
	if s == nil || !selected.matches(*s) {
		return nil, fmt.Errorf("MCP server %q changed; reopen it", selected.Name)
	}
	return s, nil
}

func (r *Runtime) MenuAuth(ctx context.Context, storage, cwd string, selected ServerCompletion, verb string, out io.Writer) error {
	s, err := r.selectedServer(ctx, storage, cwd, selected)
	if err != nil {
		return err
	}
	switch verb {
	case "login":
		return r.login(ctx, storage, cwd, *s, out, true)
	case "logout":
		return r.logout(ctx, storage, cwd, *s, out)
	default:
		return fmt.Errorf("unknown MCP sign-in action %q", verb)
	}
}

func (r *Runtime) inspect(ctx context.Context, s Server) (ServerDetails, error) {
	result := ServerDetails{Server: s}
	result.Tools = []Tool{}
	if s.Transport == "stdio" {
		result.Command = &s.target
	} else {
		result.URL = &s.target
	}
	if s.Status == "not_started" {
		if s.Transport == "stdio" || s.Transport == "http" {
			err := r.load(&s)
			needsLogin := s.Transport == "http" && s.Source != "acp" && needsHTTPLogin(err)
			if connectedWithoutCatalog(r.connections[s.Name], err) {
				err = nil
			}
			if ctx.Err() != nil {
				return result, ctx.Err()
			}
			if err != nil {
				msg := safeText(err.Error())
				result.Status = "failed"
				if retry, ok := r.startupRetries[s.Name]; ok {
					result.Status = retry.status()
				}
				result.Error = &msg
			} else {
				result.Server = r.display(s)
				result.Status = "ready"
				result.Version = &r.connections[s.Name].version
				if result.Tools == nil {
					result.Tools = []Tool{}
				}
			}
			if needsLogin {
				result.Status = "needs_login"
				result.Error = nil
				var refused loginRefusal
				if errors.As(err, &refused) {
					msg := refused.Error() + "."
					result.Error = &msg
				}
			}
		} else {
			result.Status = "not_supported"
		}
	}
	return result, nil
}

func (r *Runtime) show(ctx context.Context, s Server, out io.Writer, asJSON bool) error {
	result, err := r.inspect(ctx, s)
	if err != nil {
		return err
	}
	if asJSON {
		if err := json.NewEncoder(out).Encode(result); err != nil {
			return err
		}
	} else {
		var b strings.Builder
		fmt.Fprintf(&b, "%s\n  status     %s\n", s.Name, result.statusText())
		if result.ToolsError != nil {
			why := safeText(*result.ToolsError)
			if len(result.Tools) > 0 {
				fmt.Fprintf(&b, "  tool list  newer list %s: %s. gx still uses the older list of %s.\n", result.listFault(), why, toolCount(len(result.Tools)))
			} else {
				fmt.Fprintf(&b, "  tool list  %s: %s\n", result.listFault(), why)
			}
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
		if result.Status == "needs_login" {
			fmt.Fprintf(&b, "  next       gx mcp login %s\n", commandWord(s.Name))
		}
		if result.Status == "waiting_for_approval" {
			fmt.Fprintf(&b, "  next       gx mcp approve %s\n", commandWord(s.Name))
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
func (s Server) listFault() string {
	if s.toolsUnavailable != 0 {
		return "unavailable"
	}
	return "refused"
}

func (s Server) statusText() string {
	if s.Status == "invalid_env" && s.missing != "" {
		return "can't use $" + safeText(s.missing)
	}
	if s.missing != "" {
		return "needs $" + safeText(s.missing)
	}
	if s.Status != "ready" {
		return strings.ReplaceAll(s.Status, "_", " ")
	}
	count := toolCount(len(s.Tools))
	if s.ToolsError == nil {
		return "ready, " + count
	}
	fault := s.listFault()
	if s.toolsUnavailable != 0 {
		fault += fmt.Sprintf(" (HTTP %d)", s.toolsUnavailable)
	}
	if len(s.Tools) == 0 {
		return "ready, tool list " + fault
	}
	return "ready, " + count + ", newer list " + fault
}

func toolCount(n int) string {
	if n == 1 {
		return "1 tool"
	}
	return fmt.Sprintf("%d tools", n)
}

// A live server may decline tools/list after a successful handshake.
// Show and doctor report connection health separately from tool availability.
func connectedWithoutCatalog(c *connection, err error) bool {
	return c != nil && !c.dead.Load() && c.initialListError != nil && errors.Is(err, c.initialListError) &&
		!needsHTTPLogin(err) && !storeUnreadable(err) && !errors.Is(err, errRefreshUnavailable)
}
