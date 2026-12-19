package terminal

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gx/internal/mcp"
	"gx/internal/profile"
)

func (t *Terminal) folderTrust(ctx context.Context, args []string) (bool, error) {
	if len(args) > 1 || len(args) == 1 && args[0] != "yes" {
		return false, errors.New("/trust takes no words but yes: run /trust to list what it trusts, then /trust yes.")
	}
	if os.Getenv("AI_AGENT") == "gx" {
		return false, errors.New("/trust needs a person, so it does not run inside gx's own agent.")
	}
	review := t.folderReview
	t.folderReview = nil
	if len(args) > 0 && review == nil {
		return false, errors.New("Run /trust first: it lists the hooks that /trust yes turns on.")
	}
	repo, err := filepath.EvalSymlinks(t.Agent.Workspace.LaunchDirectory)
	if err != nil {
		return false, err
	}
	if profile.FolderTrustRefused(t.Storage, repo) {
		return false, errors.New("gx doesn't trust this folder as a whole. Approve one server with /mcp approve NAME.")
	}
	if len(args) > 0 {
		if review.Workspace != repo {
			return false, errors.New("Run /trust again in this folder.")
		}
		lockCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		if err := review.Confirm(lockCtx, t.Storage); err != nil {
			if errors.Is(err, context.DeadlineExceeded) {
				return false, errors.New("Another gx is saving the trust file. Run /trust again.")
			}
			return false, err
		}
	}
	servers, _, err := mcp.Inventory(t.Storage, repo)
	if err != nil {
		return false, err
	}
	hasServers := slices.ContainsFunc(servers, func(s mcp.Server) bool { return s.Source == "project" })
	if len(args) == 0 {
		enabled, err := t.Agent.HookActivation.Enabled(t.Storage, repo)
		if err != nil {
			return false, err
		}
		if enabled {
			list, err := t.Agent.HookActivation.Load(t.Storage, repo)
			if err != nil {
				return false, err
			}
			if list.Refused {
				return false, errors.New("gx can't read its trust file, so /trust changes nothing. Run gx hook list to see why.")
			}
			next := list.FolderReview()
			if len(next.Hooks) > 0 {
				t.folderReview = &next
				t.print(reviewHookListing(next, hasServers))
				return false, nil
			}
			if !hasServers {
				t.print("Nothing in this folder waits for trust.\n")
				return false, nil
			}
		}
	}
	if hasServers {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		if err := profile.TrustWorkspaceMCP(t.Storage, repo); err != nil {
			return false, err
		}
		t.print("Trusted this folder. gx starts the servers in its .mcp.json now, and servers added later when gx next starts.\n")
	}
	if len(args) > 0 {
		t.print("Trusted this folder. Its hooks run from now on.\n")
	} else if !hasServers {
		t.print("This folder's .mcp.json has no servers to trust.\n")
	}
	return hasServers, nil
}

func reviewHookListing(review profile.FolderHookReview, servers bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "/trust turns on these hooks in %s:\n", terminalFieldText(review.Workspace))
	last, lastLayer := "", ""
	for _, h := range review.Hooks {
		if last != h.File || lastLayer != h.Layer {
			path := h.File
			if rel, err := filepath.Rel(review.Workspace, path); err == nil && filepath.IsLocal(rel) {
				path = rel
			}
			fmt.Fprintf(&b, "  %s\n", terminalFieldText(path))
			last, lastLayer = h.File, h.Layer
		}
		fmt.Fprintf(&b, "    %s", h.Event)
		if h.Matcher != nil {
			fmt.Fprintf(&b, " %s", terminalFieldText(*h.Matcher))
		}
		fmt.Fprintf(&b, ": %s\n", terminalFieldText(h.Command))
	}
	if servers {
		b.WriteString("It also trusts the servers in .mcp.json.\n")
	}
	b.WriteString("Run /trust yes to trust this folder.\n")
	return b.String()
}
