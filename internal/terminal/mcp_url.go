package terminal

import (
	"context"
	"fmt"
	"os/exec"
	"runtime"
	"strings"

	"gx/internal/mcp"
)

func openExternalURL(ctx context.Context, destination string) bool {
	var name string
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "linux":
		name = "xdg-open"
	default:
		return false
	}
	return exec.CommandContext(ctx, name, destination).Run() == nil
}

func (p formPresenter) confirmURL(ctx context.Context, server string, target *mcp.BrowserRequest) (mcp.FormAnswer, error) {
	details := fmt.Sprintf("MCP server %s requests an external browser action. Target host: %s\nComplete URL: %s", formLabel(server), formLabel(target.Host), formLabel(target.URL))
	warning := ""
	for _, label := range strings.Split(strings.ToLower(target.Host), ".") {
		if strings.HasPrefix(label, "xn--") {
			warning = "This host uses Punycode and may disguise its destination."
			break
		}
	}
	if warning == "" && strings.IndexFunc(target.Host, func(r rune) bool { return r > 127 }) >= 0 {
		warning = "This host contains non-ASCII characters and may be visually ambiguous."
	}
	if warning != "" {
		details += "\nWarning: " + warning
	}
	prompt := "Open this URL in your browser?"
	if p.urlNotice != nil {
		// Keep the full destination in scrollback even when it exceeds the panel height.
		p.urlNotice(details + "\n")
	} else {
		prompt = details + "\n" + prompt
	}
	selection, err := p.selectAnswer(ctx, prompt, []string{"Open URL", "Decline"}, false)
	if err != nil || selection.index < 0 {
		return mcp.FormAnswer{Action: "cancel"}, err
	}
	if selection.index == 1 {
		return mcp.FormAnswer{Action: "decline"}, nil
	}
	for attempts := 1; ; attempts++ {
		if err := ctx.Err(); err != nil {
			return mcp.FormAnswer{}, err
		}
		if openExternalURL(ctx, target.URL) {
			return mcp.FormAnswer{Action: "accept"}, nil
		}
		if attempts == 4 {
			return mcp.FormAnswer{Action: "cancel"}, ctx.Err()
		}
		q := fmt.Sprintf("gx could not open the browser for %s. Continue manually, retry the browser, or cancel?", formLabel(target.Host))
		decision, err := p.selectAnswer(ctx, q, []string{"Continue manually", "Retry browser", "Cancel"}, false)
		if err != nil || decision.index < 0 || decision.index == 2 {
			return mcp.FormAnswer{Action: "cancel"}, err
		}
		if decision.index == 0 {
			return mcp.FormAnswer{Action: "accept"}, nil
		}
	}
}
