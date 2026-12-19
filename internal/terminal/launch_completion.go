package terminal

import (
	"cmp"
	"slices"
	"strings"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
	"gx/internal/profile"
)

// LaunchDefaults describes a fresh sibling, independently of the selected session.
type LaunchDefaults struct {
	Profile, Model, Effort, Connection string
	ModelOverride                      bool
	ModelFromProfile                   bool // An explicit provider selected its saved model.
}

func (t *Terminal) launchOptions() []slashCommand {
	d := t.LaunchDefaults
	defaultName := cmp.Or(d.Profile, "main")
	defaultModel := d.Model
	if defaultModel == "" {
		defaultModel, _ = profile.Model(t.Storage, d.Connection)
	}
	profiles, limited := profile.AgentCompletions(t.Storage, t.launchDirectory())
	var widths [4]int
	var cells [][4]string
	var items []slashCommand
	selected := -1
	for i, p := range profiles {
		model := cmp.Or(p.Model, defaultModel)
		if d.ModelOverride {
			model = d.Model
		}
		tools := "all tools"
		if p.Tools != nil && !slices.Equal(p.Tools, []string{"*"}) {
			tools = "custom"
		}
		effort := cmp.Or(d.Effort, p.Effort, t.Agent.Workspace.DefaultEffort, "default")
		if effort == "auto" {
			effort = "default"
		}
		row := [4]string{clipPanelText(gateway.SafeLine(agentModelLabel(model, "")), 32), clipPanelText(gateway.SafeLine(effort), 16), tools, clipPanelText(gateway.SafeLine(p.Source), 32)}
		for j, cell := range row {
			widths[j] = max(widths[j], uniseg.StringWidth(cell))
		}
		cells = append(cells, row)
		items = append(items, slashCommand{name: p.Name})
		if p.Name == defaultName {
			selected = i
		}
	}
	for i, row := range cells {
		var parts []string
		for j, cell := range row {
			if widths[j] > 0 {
				parts = append(parts, cell+strings.Repeat(" ", widths[j]-uniseg.StringWidth(cell)))
			}
		}
		items[i].description = strings.TrimRight(strings.Join(parts, "  "), " ")
	}
	if selected < 0 {
		items = append([]slashCommand{{name: defaultName, description: "Not in listing; launch validates this profile"}}, items...)
	} else {
		first := items[selected]
		copy(items[1:selected+1], items[:selected])
		items[0] = first
	}
	if limited && selected < 0 {
		items[0].description = "Not in listing; list limited, type /launch <name>"
	} else if limited {
		items[0].description += "  List limited; type /launch <name>"
	}
	return items
}
