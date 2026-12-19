package workspace

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

const toolboxIntro = "Skills, MCP servers, and tools you can use through the toolbox tool are listed below; they are not in your tool list.\n" +
	"Use toolbox with open to read a skill's instructions, see a tool's arguments, or list an MCP server's tools; with search to find skills and tools by what you need, each tool with its arguments; with run to run a tool by its name with its arguments. To use an MCP server, search it with its name as server, then run what you find. To open a name listed under two headings, add kind.\n" +
	"Use named skills and clearly matching skills before substantive work, and read a selected skill completely, including its required references. A listed server is not a reason to use MCP.\n"

const toolboxBridgeHint = "When an MCP tool's result would be large or needs filtering, run it from a shell command instead: gx mcp call TOOL_NAME '<JSON arguments>' > FILE. Only what the command prints returns to you. It works until that command ends. If the shell call returns while the command still runs, its gx mcp call commands wait until you check on it with shell interact.\n"
const asciiSpaces = " \t\n\r\v\f"

type menuEntry struct{ name, openAs, description string }
type menuSection struct {
	title, noun string
	entries     []menuEntry
}

func menuPrefix(text string, n int) string {
	if n >= len(text) {
		return text
	}
	for n > 0 && !utf8.RuneStart(text[n]) {
		n--
	}
	return text[:n]
}

func menuDescription(text string, limit int) string {
	text = strings.Trim(text, asciiSpaces)
	for i := 0; i < len(text); i++ {
		if text[i] == '.' && (i+1 == len(text) || strings.IndexByte(asciiSpaces, text[i+1]) >= 0) {
			text = text[:i+1]
			break
		}
	}
	cut := len(text) > limit
	if cut {
		prefix := menuPrefix(text, limit)
		if strings.IndexByte(asciiSpaces, text[len(prefix)]) < 0 {
			if at := strings.LastIndexAny(prefix, asciiSpaces); at > len(prefix)/2 {
				prefix = prefix[:at]
			}
		}
		text = strings.TrimRight(prefix, ",;:"+asciiSpaces)
	}
	if text == "" {
		return ""
	}
	words := strings.FieldsFunc(text, func(r rune) bool { return strings.ContainsRune(asciiSpaces, r) })
	line := model.ContextScalar(strings.Join(words, " "))
	if cut {
		line += "…"
	}
	return line
}

func renderMenu(sections []menuSection, perKind, lineBytes int) string {
	var out strings.Builder
	out.WriteString(toolboxIntro)
	for _, s := range sections {
		if s.title == "MCP servers" && len(s.entries) > 0 {
			out.WriteString(toolboxBridgeHint)
		}
	}
	out.WriteString("<toolbox>\n")
	for _, s := range sections {
		if len(s.entries) == 0 {
			continue
		}
		out.WriteString(s.title + "\n")
		listed := min(perKind, len(s.entries))
		for _, entry := range s.entries[:listed] {
			out.WriteString("- " + model.ContextScalar(entry.name))
			if entry.openAs != "" {
				out.WriteString(" (open as " + model.ContextScalar(entry.openAs) + ")")
			}
			if desc := menuDescription(entry.description, lineBytes); desc != "" {
				out.WriteString(": " + desc)
			}
			out.WriteByte('\n')
		}
		if left := len(s.entries) - listed; left > 0 {
			fmt.Fprintf(&out, "- and %d more %s: find them with toolbox search\n", left, s.noun)
		}
	}
	out.WriteString("</toolbox>\n")
	return out.String()
}

// InitialToolboxMenu returns the frozen prefix and any user-visible shortening notices.
func (w *Workspace) InitialToolboxMenu(window uint32, skills []Skill, servers []string, behind []model.Tool) (string, []string) {
	if len(skills)+len(servers)+len(behind) == 0 {
		return "", nil
	}
	sections := []menuSection{{title: "Skills", noun: "skills"}, {title: "MCP servers", noun: "MCP servers"}, {title: "Tools", noun: "tools"}}
	counts := map[string]int{}
	for _, s := range skills {
		counts[s.Name]++
	}
	var notices []string
	shortened := 0
	for _, s := range distinctMenuSkills(skills) {
		desc := w.promptDescription(s.Description)
		if lim, ok := w.ContextLimits[skillDescription]; ok {
			used := 0
			for i, r := range desc {
				used += len(model.ContextScalar(string(r)))
				if used > lim.bytes {
					desc = desc[:i]
					break
				}
			}
		}
		if desc != s.Description {
			shortened++
		}
		entry := menuEntry{name: s.Name, description: desc}
		if counts[s.Name] > 1 {
			entry.openAs = s.modelLocation()
		}
		sections[0].entries = append(sections[0].entries, entry)
	}
	if shortened > 0 {
		_, source := w.ContextLimits.Resolve(skillDescription, 0)
		notices = append(notices, fmt.Sprintf("[context] skill descriptions shortened: %d; source=%s", shortened, source))
	}
	for _, name := range servers {
		sections[1].entries = append(sections[1].entries, menuEntry{name: name})
	}
	for _, tool := range behind {
		sections[2].entries = append(sections[2].entries, menuEntry{name: tool.Name, description: tool.Description})
	}
	budget, chars := w.skillListBudget(window)
	bound := min(model.MaxToolboxMenuBytes, budget)
	perKind, lineBytes := 60, 100
	for {
		text := renderMenu(sections, perKind, lineBytes)
		if len(text) <= bound || perKind == 0 {
			if lineBytes != 100 || perKind != 60 {
				unit := "bytes"
				if chars {
					unit = "characters"
				}
				_, source := w.ContextLimits.Resolve(skillCatalog, 0)
				notices = append(notices, fmt.Sprintf("[context] toolbox menu shortened to fit skill_catalog_bytes: effective=%d %s source=%s", budget, unit, source))
			}
			return menuPrefix(text, bound), notices
		}
		switch {
		case lineBytes > 24:
			lineBytes /= 2
		case lineBytes > 0:
			lineBytes = 0
		default:
			perKind /= 2
		}
	}
}
