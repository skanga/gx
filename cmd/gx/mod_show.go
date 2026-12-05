package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"gx/internal/filelock"
	"gx/internal/profile"
)

func (ui modConsole) showModCommand(storage string, args []string, out io.Writer) error {
	asJSON := slices.Contains(args, "--json")
	var names []string
	var problem string
	for _, arg := range args {
		if arg == "--json" {
			continue
		}
		if strings.HasPrefix(arg, "-") {
			problem = "unknown flag " + transcriptLabel(arg)
			break
		}
		names = append(names, arg)
	}
	if len(names) != 1 && problem == "" {
		problem = ui.program + " show needs one mod NAME."
	}
	if problem != "" {
		err := &usageError{problem + "\nusage: " + ui.verbUsage("show")}
		if !asJSON {
			return err
		}
		return errors.Join(err, modShowFailure(out, problem, "InvalidLocalSurfaceArgs"))
	}
	name := names[0]
	s, err := profile.ShowMod(storage, name)
	if err != nil {
		var code, msg string
		switch {
		case errors.Is(err, profile.ErrModMissing):
			code = "ModNotFound"
			msg = fmt.Sprintf("No mod named %s. Run %s list to see installed mods.", transcriptLabel(name), ui.program)
		case errors.Is(err, profile.ErrModName):
			code = "ModNotFound"
			msg = err.Error()
		case errors.Is(err, filelock.ErrBusy):
			code = "ModBusy"
			msg = fmt.Sprintf("another gx is changing mod '%s'; try again.", name)
		default:
			return err
		}
		if asJSON {
			return modShowFailure(out, msg, code)
		}
		return errors.New(msg)
	}
	if asJSON {
		err = json.NewEncoder(out).Encode(s)
	} else {
		err = renderModShow(out, s)
	}
	if err == nil && s.Status == "broken" {
		return errReported
	}
	return err
}
func modShowFailure(out io.Writer, msg, code string) error {
	if err := json.NewEncoder(out).Encode(map[string]string{"kind": "mod_show", "error": msg, "code": code}); err != nil {
		return err
	}
	return errReported
}
func renderModShow(out io.Writer, s profile.ModShow) error {
	var b strings.Builder
	fmt.Fprintln(&b, modCell(s.Name, 128))
	field := func(label string, v *string, n int) {
		if v != nil {
			fmt.Fprintf(&b, "  %-13s%s\n", label, modCell(*v, n))
		}
	}
	field("status", &s.Status, 16)
	field("version", s.Version, 128)
	if strings.TrimSpace(s.Description) != "" {
		field("description", &s.Description, 512)
	}
	field("source", s.Source, 1024)
	field("ref", s.Ref, 256)
	field("commit", s.Commit, 64)
	field("path", s.Path, 1024)
	field("error", s.Error, 256)
	writeModAssets(&b, s)
	_, err := io.WriteString(out, b.String())
	return err
}

func writeModAssets(b *strings.Builder, s profile.ModShow) {
	if len(s.Providers) > 0 {
		fmt.Fprintf(b, "  providers    %d\n", len(s.Providers))
	}
	for _, p := range s.Providers {
		fmt.Fprintf(b, "    %s  %s  %s\n", modCell(p.Name, 128), p.Protocol, modCell(p.BaseURL, 1024))
		if len(p.Command) > 0 {
			b.WriteString("      runs")
			for _, arg := range p.Command {
				fmt.Fprintf(b, " %s", modCell(arg, 1024))
			}
			b.WriteByte('\n')
		}
		for _, send := range p.Sends {
			fmt.Fprintf(b, "      sends $%s in header %s\n", modCell(send.Env, 128), modCell(send.Header, 128))
		}
	}
	names := func(label string, items []string, more int) {
		total := len(items) + more
		if total == 0 {
			return
		}
		fmt.Fprintf(b, "  %-13s%d\n", label, total)
		shown := min(32, len(items))
		for _, name := range items[:shown] {
			fmt.Fprintln(b, "   ", name)
		}
		if total > shown {
			fmt.Fprintf(b, "    and %d more\n", total-shown)
		}
	}
	labels := func(items []string) []string {
		v := make([]string, len(items))
		for i, name := range items {
			v[i] = modCell(name, 128)
		}
		return v
	}
	names("skills", labels(s.Skills), s.SkillsMore)
	var agents []string
	for _, p := range s.Profiles {
		name := modCell(p.Name, 128)
		if p.Ignored {
			name += "  (gx ignores its permission_mode)"
		}
		agents = append(agents, name)
	}
	names("profiles", agents, s.ProfilesMore)
	names("themes", labels(s.Themes), s.ThemesMore)
	if len(s.MCP) > 0 {
		fmt.Fprintf(b, "  mcp          %d\n", len(s.MCP))
	}
	for _, server := range s.MCP {
		fmt.Fprintf(b, "    %s  %s  ", modCell(server.Name, 128), server.Transport)
		if server.Command != nil {
			b.WriteString(modCell(*server.Command, 1024))
			for _, arg := range server.Args {
				fmt.Fprintf(b, " %s", modCell(arg, 1024))
			}
		} else if server.URL != nil {
			b.WriteString(modCell(*server.URL, 1024))
		}
		b.WriteByte('\n')
		if len(server.Variables) > 0 {
			v := labels(server.Variables)
			shown := min(len(v), 32)
			fmt.Fprintf(b, "      uses $%s", strings.Join(v[:shown], ", $"))
			if len(v) > shown {
				fmt.Fprintf(b, ", and %d more", len(v)-shown)
			}
			b.WriteByte('\n')
		}
		headers := server.Headers[:min(32, len(server.Headers))]
		for _, h := range headers {
			fmt.Fprintf(b, "      header %s", modCell(h.Name, 128))
			if h.Env != nil {
				fmt.Fprintf(b, " from $%s", modCell(*h.Env, 128))
			}
			b.WriteByte('\n')
		}
		if len(server.Headers) > len(headers) {
			fmt.Fprintf(b, "      and %d more headers\n", len(server.Headers)-len(headers))
		}
	}
}
