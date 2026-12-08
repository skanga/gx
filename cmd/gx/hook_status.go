package main

import (
	"fmt"
	"strings"

	"gx/internal/profile"
)

type hookSummary struct {
	Enabled      bool `json:"enabled"`
	Count        int  `json:"count"`
	Trusted      int  `json:"trusted"`
	Waiting      int  `json:"waiting"`
	Changed      int  `json:"changed"`
	Disabled     int  `json:"disabled"`
	Problems     int  `json:"problems"`
	TrustRefused bool `json:"trust_refused"`
}

func summarizeHooks(list profile.HookInventory) hookSummary {
	s := hookSummary{Enabled: list.Enabled, Count: len(list.Hooks), Problems: len(list.Problems), TrustRefused: list.Refused}
	for _, hook := range list.Hooks {
		switch hook.Status {
		case "trusted":
			s.Trusted++
		case "waiting":
			s.Waiting++
		case "changed":
			s.Changed++
		case "disabled":
			s.Disabled++
		}
	}
	return s
}

func (s hookSummary) statusText() string {
	if !s.Enabled {
		return "off (experimental.hooks)"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%d (%d trusted, %d waiting for trust", s.Count, s.Trusted, s.Waiting)
	if s.Changed > 0 {
		fmt.Fprintf(&b, ", %d changed", s.Changed)
	}
	if s.Disabled > 0 {
		fmt.Fprintf(&b, ", %d disabled", s.Disabled)
	}
	if s.Problems > 0 {
		noun := "problems"
		if s.Problems == 1 {
			noun = "problem"
		}
		fmt.Fprintf(&b, ", %d %s", s.Problems, noun)
	}
	if s.TrustRefused {
		b.WriteString("; the trust file was refused")
	}
	b.WriteByte(')')
	return b.String()
}

func (d *diagnosis) checkHooks(storage string) {
	const fix = "Run gx hook list for details."
	list, err := profile.LoadHooks(storage, d.Workspace)
	if err != nil {
		d.add("Tools", "hooks", "warn", "could not read hook configuration: "+err.Error(), fix)
		return
	}
	if !list.Enabled {
		d.add("Tools", "hooks", "ok", "experimental.hooks is off, so no hook runs", "")
		return
	}
	if len(list.Problems) > 0 {
		messages := make([]string, len(list.Problems))
		for i, p := range list.Problems {
			messages[i] = p.String()
		}
		d.add("Tools", "hooks", "warn", strings.Join(messages, "; "), fix)
		return
	}
	s := summarizeHooks(list)
	detail := "no hooks for this workspace"
	if s.Count > 0 {
		noun := "hooks"
		if s.Count == 1 {
			noun = "hook"
		}
		detail = fmt.Sprintf("%d %s: %d trusted, %d waiting for trust", s.Count, noun, s.Trusted, s.Waiting)
		if s.Changed > 0 {
			detail += fmt.Sprintf(", %d changed since trusted", s.Changed)
		}
	}
	d.add("Tools", "hooks", "ok", detail, "")
}
