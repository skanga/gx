//go:build linux || darwin

package rex

import (
	"context"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"gx/internal/profile"
)

func StartRenamer(storage, workspace string) *Renamer {
	bin, block, ok := rexTarget()
	if !ok || block[0] == '-' {
		return nil
	}
	enabled, _, err := profile.RexSetting(storage, profile.RexSessionRename)
	if !enabled || err != nil {
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	r := &Renamer{make(chan string, 1), cancel, make(chan struct{})}
	go func() {
		defer close(r.done)
		last := ""
		for {
			select {
			case <-ctx.Done():
				return
			case wanted := <-r.titles:
				path := rexExecutable(bin, workspace)
				if path == "" {
					continue
				}
				c := client{executable: path, block: block}
				if c.rename(ctx, wanted, last) {
					last = wanted
				}
			}
		}
	}()
	return r
}

func namingEnabled(data []byte) bool {
	var root map[string]json.RawMessage
	var harnesses []json.RawMessage
	if json.Unmarshal(data, &root) != nil || json.Unmarshal(root["harnesses"], &harnesses) != nil {
		return false
	}
	for _, item := range harnesses {
		var h map[string]json.RawMessage
		if json.Unmarshal(item, &h) == nil && string(h["session_naming"]) == "true" {
			return true
		}
	}
	return false
}

func (c client) label(ctx context.Context) (string, bool) {
	data, ok := c.capture(ctx, 1<<20, "session", "inspect", "--json", "--", c.block)
	var root map[string]json.RawMessage
	var label *string
	if !ok || !utf8.Valid(data) || json.Unmarshal(data, &root) != nil || json.Unmarshal(root["label"], &label) != nil || label == nil || len(*label) > 512 {
		return "", false
	}
	return *label, true
}

func automaticLabel(name string) bool {
	a, b, ok := strings.Cut(name, "-")
	return ok && a != "" && b != "" && strings.Trim(a, "abcdefghijklmnopqrstuvwxyz") == "" && strings.Trim(b, "abcdefghijklmnopqrstuvwxyz") == ""
}

func (c client) rename(ctx context.Context, wanted, last string) bool {
	status, ok := c.run(ctx, "skill", "status", "--json")
	if !ok || !namingEnabled(status) {
		return false
	}
	current, ok := c.label(ctx)
	if !ok || current == wanted || !(automaticLabel(current) || last != "" && current == last) {
		return false
	}
	if _, ok := c.capture(ctx, 4096, "session", "rename", "--", c.block, wanted); ok {
		return true
	}
	// A Rex process can apply the name before returning an error.
	current, ok = c.label(ctx)
	return ok && current == wanted
}
