package terminal

import (
	"cmp"
	"fmt"
	"hash/maphash"
	"slices"
	"strings"
	"time"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
	"gx/internal/mcp"
	"gx/internal/syntax"
	"gx/internal/workspace"
)

type slashCommand struct {
	name, description, usage, category string
	skill                              *workspace.Skill
	rank                               int
	gatewayAlias                       bool
}

var slashAliases = map[string]string{
	"/credits": "/balance",
	"/hook":    "/hooks",
	"/image":   "/img",
	"/quit":    "/exit",
}

func canonicalSlashName(name string) string {
	for command, alias := range slashAliases {
		if name == alias {
			return command
		}
	}
	return name
}

var slashCommands = func() []slashCommand {
	var commands []slashCommand
	for _, line := range strings.Split(help, "\n") {
		if !strings.HasPrefix(line, "/") {
			break
		}
		usage, description, _ := strings.Cut(line, "  ")
		item := slashCommand{name: strings.Fields(usage)[0], usage: usage, description: strings.TrimSpace(description)}
		if canonicalSlashName(item.name) != item.name || slices.ContainsFunc(commands, func(c slashCommand) bool { return c.name == item.name }) {
			continue
		}
		for _, g := range helpGroups {
			if slices.Contains(strings.Fields(g.commands), item.name) {
				item.category = g.label
				break
			}
		}
		commands = append(commands, item)
	}
	return commands
}()

type slashMenu struct {
	recalled                string
	skillCatalog            []workspace.Skill
	hasSkills               bool
	items                   []slashCommand
	selected, first         int
	dismissed               bool
	command                 string
	moreArguments           bool
	tabOnly                 bool
	suffix                  string
	suffixVisible           bool
	servers                 []mcp.ServerCompletion
	copySnapshot            *copyPickerSnapshot
	copyLabels              []string
	launchRows              []slashCommand
	themeRows               []slashCommand
	loaded                  time.Time
	watchServers            bool
	catalogRequested        bool
	effortAnchor            bool
	modelPrefix, modelStage string
	modelFlow               bool
	keepModelEffort         bool
	explicitModelEffort     bool
	modelAnchor             bool
	modelNotice             string
	modelCatalogFailed      bool
	effortHasLevels         bool
}

// Keep the labels and fingerprints, so an open picker need not retain the replies.
var copyHashSeed = maphash.MakeSeed()

type copyPickerSnapshot struct {
	session, query string
	hashes         []uint64
	stale, moved   bool
}

func (s *copyPickerSnapshot) matches(owner string, replies []string) bool {
	if s.stale {
		return false
	}
	s.stale = owner != s.session || len(replies) != len(s.hashes)
	if !s.stale {
		for i, r := range replies {
			if maphash.String(copyHashSeed, r) != s.hashes[i] {
				s.stale = true
				break
			}
		}
	}
	return !s.stale
}

func (c *composer) checkCopySnapshot() ([]string, bool) {
	s := c.slash.copySnapshot
	if s == nil {
		return nil, true
	}
	owner, replies := c.copyReplies()
	if !s.matches(owner, replies) {
		c.slash.items = nil
		return nil, false
	}
	if replies == nil {
		replies = []string{}
	}
	return replies, true
}

func (m *slashMenu) update(c *composer) {
	// History owns the arrows until the recalled command is edited.
	if m.recalled != "" {
		if string(c.text) == m.recalled {
			return
		}
		m.recalled = ""
	}
	m.items = nil
	m.hasSkills = false
	m.selected, m.first = 0, 0
	query := strings.TrimLeft(string(c.text), " \t\r\n")
	spelling, arg, hasArg := pickerArgument(query)
	name := canonicalSlashName(spelling)
	providerMenu := hasArg && (name == "/provider" || name == "/login") && c.providerOptions != nil
	previous, _, _ := strings.Cut(m.command, " ")
	if (previous == "/provider" || previous == "/login") != providerMenu {
		m.dismissed = false
	}
	copyMenu := name == "/copy" && c.copyReplies != nil
	if (m.command == "/copy") != copyMenu {
		m.dismissed = false
		m.copySnapshot = nil
		m.copyLabels = nil
	}
	effortMenu := name == "/effort" && hasArg && c.effortOptions != nil
	if (m.command == "/effort") != effortMenu {
		m.dismissed = false
	}
	modelMenu := name == "/model" && hasArg && c.modelOptions != nil
	if (m.command == "/model") != modelMenu {
		m.dismissed = false
	}
	if !effortMenu && !modelMenu {
		m.catalogRequested = false
	}
	if !effortMenu {
		m.effortAnchor = false
	}
	if !modelMenu {
		m.modelAnchor, m.modelFlow, m.modelCatalogFailed = false, false, false
		m.keepModelEffort, m.explicitModelEffort = false, false
	}
	m.modelNotice = ""
	m.effortHasLevels = false
	if name != "/launch" || !hasArg {
		m.launchRows = nil
	}
	if name != "/theme" || !hasArg {
		m.themeRows = nil
	}
	m.command = ""
	m.watchServers = false
	m.moreArguments = false
	m.tabOnly = false
	m.suffix, m.suffixVisible = "", false
	argumentMenu := modelMenu || effortMenu || copyMenu || hasArg && (providerMenu || name == "/mods" && c.mods || name == "/hook" || name == "/sandbox" || name == "/shell" || name == "/permissions" || name == "/mcp" || name == "/allowlist" || name == "/launch" || name == "/theme" || name == "/sound" || name == "/statusline")
	lastSpace := strings.LastIndexAny(query, " \t\r\n")
	inlineSlash := lastSpace >= 0 && strings.HasPrefix(query[lastSpace+1:], "/")
	if !strings.HasPrefix(query, "/") || inlineSlash && !argumentMenu {
		m.skillCatalog = nil
		prefix := query[lastSpace+1:]
		if c.cursor != len(c.text) || len(prefix) < 2 || prefix[0] != '/' {
			m.dismissed = false
			return
		}
		if !m.dismissed {
			for _, item := range slashCommands {
				if item.name == "/mods" && !c.mods {
					continue
				}
				for _, spelling := range []string{item.name, slashAliases[item.name]} {
					if suffix, ok := strings.CutPrefix(spelling, prefix); ok && suffix != "" {
						m.suffix = suffix
						break
					}
				}
				if m.suffix != "" {
					break
				}
			}
		}
		return
	}
	if slashNameEndsAtNewline(query) {
		return
	}
	if hasArg && !argumentMenu && slices.ContainsFunc(slashCommands, func(cmd slashCommand) bool { return cmd.name == name }) {
		m.dismissed = false
		return
	}
	if copyMenu {
		m.command = spelling
		if m.dismissed && m.copySnapshot != nil && m.copySnapshot.query != arg {
			m.copySnapshot = nil
			m.copyLabels = nil
		}
	}
	if effortMenu || modelMenu || providerMenu {
		m.command = spelling
	}
	if m.dismissed || !copyMenu && !modelMenu && !effortMenu && !providerMenu && c.cursor != len(c.text) {
		return
	}
	if argumentMenu {
		m.command = spelling
		if modelMenu {
			oldPrefix := m.modelPrefix
			m.updateModelCompletions(c, arg)
			if m.modelPrefix != oldPrefix || m.modelStage != "speed" {
				m.keepModelEffort = false
			}
		} else if effortMenu {
			levels, current := c.effortOptions()
			m.effortHasLevels = len(levels) > 1
			m.items, m.selected = effortCompletions(levels, current, arg, m.effortAnchor)
		} else if providerMenu {
			filter := strings.TrimSpace(arg)
			names, current := c.providerOptions()
			provider, rest, hasMethod := pickerArgument(arg)
			hasVercelConnection := slices.Contains(names, "vercel")
			gatewayName := "gateway"
			if provider == "vercel" && !hasVercelConnection {
				gatewayName = "vercel"
			}
			showAlias := c.gatewayMethods && filter != ""
			if hasMethod && provider == "google" && c.googleMethods {
				names = []string{"plan", "api-key"}
				m.command += " google"
				current = ""
				filter = strings.TrimSpace(rest)
			} else if hasMethod && provider == gatewayName && c.gatewayMethods {
				names = []string{"oauth", "api-key"}
				m.command += " " + gatewayName
				current = ""
				filter = strings.TrimSpace(rest)
				if method, keys, ok := pickerArgument(rest); ok && method == "api-key" {
					names = c.gatewayKeys
					current = c.gatewayActiveKey
					m.command += " api-key"
					filter = strings.TrimSpace(keys)
				}
			}
			// A configured connection can share the built-in Gateway's fx name.
			// Keep both rows, with the built-in first for an exact typed match.
			showAlias = showAlias && m.command == spelling
			if showAlias {
				names = append([]string{"vercel"}, names...)
			}
			for i, provider := range names {
				alias := showAlias && i == 0
				if filter == "" && m.command == spelling && provider == "gateway" && c.gatewayMethods {
					provider, alias = "vercel", true
				}
				score := menuMatch(filter, 1, provider)
				if score > 0 {
					row := slashCommand{name: provider, rank: score, gatewayAlias: alias}
					active := provider == current
					if row.gatewayAlias {
						active = current == "gateway"
						if hasVercelConnection {
							row.description = "Vercel AI Gateway"
						}
					} else if m.command == spelling {
						row.description = c.providerSources[provider]
					}
					if strings.HasSuffix(m.command, " api-key") {
						switch provider {
						case "env":
							row.description = "AI_GATEWAY_API_KEY"
						case "saved":
							row.description = "saved by gx"
						case "new":
							row.description = "paste a key"
						}
					}
					if active {
						if row.description == "" {
							row.description = "current"
						} else {
							row.description += " · current"
						}
					}
					m.items = append(m.items, row)
				}
			}
			// fx keeps fuzzy matches only when there is no direct text match.
			if slices.ContainsFunc(m.items, func(item slashCommand) bool { return item.rank >= 3 }) {
				m.items = slices.DeleteFunc(m.items, func(item slashCommand) bool { return item.rank < 3 })
			}
			for i, item := range m.items {
				if strings.EqualFold(item.name, filter) || filter == "" && (item.gatewayAlias && current == "gateway" || !item.gatewayAlias && item.name == current) {
					m.selected = i
					break
				}
			}
		} else if name == "/launch" {
			if c.launchOptions == nil {
				return
			}
			if m.launchRows == nil {
				m.launchRows = c.launchOptions()
			}
			filter := strings.ToLower(strings.TrimLeft(arg, " "))
			for _, item := range m.launchRows {
				if strings.HasPrefix(item.name, filter) {
					m.items = append(m.items, item)
				}
			}
		} else if name == "/theme" && c.themeOptions != nil {
			filter := strings.ToLower(arg)
			if m.themeRows == nil {
				m.themeRows = c.themeOptions()
			}
			exact := false
			for _, item := range m.themeRows {
				if filter == "" && (item.name == "dark" || item.name == "light") {
					continue
				}
				if strings.HasPrefix(strings.ToLower(item.name), filter) {
					if !exact && strings.EqualFold(item.name, filter) {
						exact = true
						m.selected = len(m.items)
					}
					m.items = append(m.items, item)
				}
			}
		} else if name == "/copy" {
			owner, replies := c.copyReplies()
			if snap := m.copySnapshot; snap != nil && snap.query != arg {
				snap.query, snap.moved = arg, false
				if !snap.matches(owner, replies) {
					m.copySnapshot = nil
				}
			}
			if m.copySnapshot == nil {
				s := &copyPickerSnapshot{session: owner, query: arg, hashes: make([]uint64, len(replies))}
				for i, r := range replies {
					s.hashes[i] = maphash.String(copyHashSeed, r)
				}
				m.copySnapshot = s
				m.copyLabels = nil
				for _, item := range copyTargets(replies) {
					m.copyLabels = append(m.copyLabels, item.name)
				}
			} else if !m.copySnapshot.matches(owner, replies) {
				return
			}
			filter := strings.ToLower(strings.TrimSpace(arg))
			direct := slices.ContainsFunc(m.copyLabels, func(label string) bool { return strings.Contains(label, filter) })
			for _, label := range m.copyLabels {
				if strings.Contains(label, filter) || !direct && modelMatch(label, filter) > 0 {
					if label == filter {
						m.selected = len(m.items)
					}
					m.items = append(m.items, slashCommand{name: label})
				}
			}
		} else {
			m.arguments(strings.TrimLeft(arg, " "), c.loadServers)
		}
		return
	}
	for _, command := range slashCommands {
		if command.name == "/mods" && !c.mods {
			continue
		}
		command.rank = modelMatch(command.name[1:], query[1:])
		if alias := slashAliases[command.name]; alias != "" {
			if score := modelMatch(alias[1:], query[1:]); score > command.rank {
				command.name, command.rank = alias, score
			}
		}
		if command.rank > 0 {
			m.items = append(m.items, command)
		}
	}
	slices.SortStableFunc(m.items, func(a, b slashCommand) int { return cmp.Compare(b.rank, a.rank) })
	if c.loadSkills == nil {
		return
	}
	if m.skillCatalog == nil {
		m.skillCatalog = c.loadSkills()
		if m.skillCatalog == nil {
			m.skillCatalog = []workspace.Skill{}
		}
	}
	firstSkill := len(m.items)
	skillQuery := query[1:]
	for i := range m.skillCatalog {
		s := &m.skillCatalog[i]
		score := skillScore(*s, skillQuery)
		if score > 0 {
			m.items = append(m.items, slashCommand{name: gateway.SafeLine(s.Name), description: gateway.SafeLine(s.MenuDescription), category: gateway.SafeLine(s.MenuSource), skill: s, rank: score})
		}
	}
	m.hasSkills = firstSkill < len(m.items)
	slices.SortStableFunc(m.items[firstSkill:], func(a, b slashCommand) int {
		if a.rank != b.rank {
			return cmp.Compare(b.rank, a.rank)
		}
		return cmp.Compare(a.skill.MenuGroup(), b.skill.MenuGroup())
	})
}

var mcpVerbs = []slashCommand{
	{name: "list", description: "List configured servers"},
	{name: "show", description: "Connect to a server and list its tools"},
	{name: "add", description: "Add a server"},
	{name: "remove", description: "Remove a server and its login"},
	{name: "login", description: "Sign in to an HTTP server"},
	{name: "logout", description: "Sign out of an HTTP server"},
	{name: "approve", description: "Approve a project server"},
	{name: "reject", description: "Reject a project server"},
}

func (m *slashMenu) arguments(query string, load func() []mcp.ServerCompletion) {
	command := canonicalSlashName(m.command)
	if command == "/mods" || command == "/hook" || command == "/shell" || command == "/sandbox" {
		m.tabOnly = true
		verbs := []string{"list", "show", "add", "update", "enable", "disable", "remove"}
		if command == "/hook" {
			verbs = []string{"list", "show", "enable", "disable", "trust", "untrust", "test", "log"}
		} else if m.command == "/sandbox" {
			verbs = []string{"setup"}
		} else if m.command == "/shell" {
			verbs = []string{"reload"}
		}
		for _, verb := range verbs {
			if strings.HasPrefix(verb, strings.ToLower(query)) {
				m.items = append(m.items, slashCommand{name: verb})
			}
		}
		return
	}
	if m.command == "/allowlist" {
		m.allowlistArguments(query)
		return
	}
	var options []string
	switch m.command {
	case "/permissions":
		options = []string{"ask", "auto", "remember", "revoke", "full-access", "reset"}
	case "/sound":
		options = []string{"on", "off", "max"}
	case "/statusline":
		options = []string{"context", "session", "workspace"}
	}
	if options != nil {
		for _, mode := range options {
			if strings.HasPrefix(mode, strings.ToLower(strings.TrimSpace(query))) {
				m.items = append(m.items, slashCommand{name: mode})
			}
		}
		return
	}
	verb, target, hasTarget := pickerArgument(query)
	verb = strings.ToLower(verb)
	if !hasTarget {
		for _, item := range mcpVerbs {
			if strings.HasPrefix(item.name, verb) {
				m.items = append(m.items, item)
			}
		}
		return
	}
	if load == nil || strings.ContainsAny(target, `'"\`) || slices.ContainsFunc(strings.Fields(target), func(word string) bool { return strings.HasPrefix(word, "--") }) {
		return
	}
	switch verb {
	case "show", "remove", "approve", "reject", "login", "logout":
	default:
		return
	}
	m.watchServers = true
	if time.Since(m.loaded) >= serverCompletionInterval {
		m.servers = load()
		m.loaded = time.Now()
	}
	for _, server := range m.servers {
		if (verb == "approve" || verb == "reject") && server.Source != "project" {
			continue
		}
		if (verb == "login" || verb == "logout") && server.Transport == "stdio" {
			continue
		}
		if !server.CanComplete() {
			continue
		}
		score := menuMatch(target, 1, server.Name)
		if score == 0 {
			continue
		}
		m.items = append(m.items, slashCommand{name: verb + " " + server.Name, description: server.Description, rank: score})
	}
	if slices.ContainsFunc(m.items, func(row slashCommand) bool { return row.rank >= 3 }) {
		m.items = slices.DeleteFunc(m.items, func(row slashCommand) bool { return row.rank < 3 })
	}
	for i, row := range m.items {
		if strings.EqualFold(row.name, verb+" "+target) {
			m.selected = i
			break
		}
	}
}

const serverCompletionInterval = 500 * time.Millisecond

func (c *composer) refreshSlashMenu() bool {
	m := &c.slash
	before, selected, first := m.items, m.selected, m.first
	m.update(c)
	if selected >= 0 && selected < len(before) {
		for i, item := range m.items {
			if item.name == before[selected].name {
				m.selected, m.first = i, first
				break
			}
		}
	}
	return !slices.Equal(before, m.items)
}

func (m *slashMenu) rows(width, height int, palette syntax.Palette, metadata bool) []string {
	if m.modelNotice != "" && !m.dismissed && width > 0 && height > 0 {
		return []string{clipPanelText(m.modelNotice, width)}
	}
	if m.effortHasLevels && !m.dismissed && len(m.items) == 0 && width > 0 && height > 0 {
		return []string{clipPanelText("no matching effort", width)}
	}
	if m.copySnapshot != nil && !m.dismissed && len(m.items) == 0 && width > 0 && height > 0 {
		message := "no matching copy targets"
		if m.copySnapshot.stale {
			message = "copy targets changed or unavailable; edit to refresh"
		}
		return []string{clipPanelText(message, width)}
	}
	count := min(5, len(m.items), height-3)
	if count < 1 || width < 1 {
		return nil
	}
	m.first = min(m.first, m.selected, len(m.items)-count)
	m.first = max(m.first, m.selected-count+1)
	heading := "commands"
	if m.hasSkills {
		heading = "results"
	}
	if m.command != "" {
		heading = m.command
	}
	rows := []string{heading}
	visible := m.items[m.first : m.first+count]
	nameWidth, categoryWidth := 13, 0
	for _, item := range visible {
		nameWidth = max(nameWidth, uniseg.StringWidth(item.name))
		if metadata {
			categoryWidth = max(categoryWidth, uniseg.StringWidth(item.category))
		}
	}
	nameWidth = min(nameWidth, max(1, width/2))
	if width-nameWidth-categoryWidth < 12 {
		categoryWidth = 0
	}
	for i, item := range visible {
		marker := "  "
		if i+m.first == m.selected {
			marker = "❯ "
		}
		if width < 12 {
			name := item.name
			if uniseg.StringWidth(name) > width-2 {
				name = clipPanelText(name, width-3) + "…"
			}
			rows = append(rows, marker+name)
			continue
		}
		name := clipPanelText(item.name, nameWidth)
		line := marker + name + strings.Repeat(" ", nameWidth-uniseg.StringWidth(name)+2)
		if categoryWidth > 0 {
			room := width - uniseg.StringWidth(line) - categoryWidth - 2
			desc := clipPanelText(item.description, room)
			line += desc + strings.Repeat(" ", room-uniseg.StringWidth(desc)+2) + item.category
		} else {
			line += item.description
		}
		rows = append(rows, line)
	}
	if more := len(m.items) - m.first - count; more > 0 {
		rows = append(rows, fmt.Sprintf("↓ %d more", more))
	}
	if m.tabOnly {
		rows = append(rows, "↑↓ navigate     tab complete     esc close")
	} else {
		rows = append(rows, "↑↓ navigate     enter use     esc close")
	}
	for i, line := range rows {
		row := composer{text: []rune(line)}
		rows[i], _ = row.viewport(width)
	}
	selected := m.selected - m.first
	// Argument descriptions stay dim except for launch profiles, where
	// the model and effort are part of the selected choice.
	for i, line := range rows[1 : 1+count] {
		if i != selected {
			rows[i+1] = palette.Paint("dim", line)
			continue
		}
		if m.command != "" && m.command != "/launch" {
			label := clipPanelText(line, 2+nameWidth)
			rows[i+1] = palette.Paint("selected_completion", label) + palette.Paint("dim", line[len(label):])
		} else {
			rows[i+1] = palette.Paint("selected_completion", line)
		}
	}
	return rows
}

// pickerArgument keeps a trailing separator significant: it opens the next column.
func pickerArgument(text string) (token, rest string, separated bool) {
	text = strings.TrimLeft(text, " \t")
	i := strings.IndexAny(text, " \t")
	if i < 0 {
		return text, "", false
	}
	return text[:i], strings.TrimLeft(text[i:], " \t"), true
}

func (c *composer) atKeyMethod() bool {
	if c.slash.dismissed || c.cursor != len(c.text) {
		return false
	}
	fields := strings.Fields(string(c.text))
	switch c.slash.command {
	case "/provider google", "/login google", "/provider gateway", "/login gateway", "/provider vercel", "/login vercel":
		return len(fields) == 3 && strings.EqualFold(fields[2], "api-key")
	case "/provider gateway api-key", "/login gateway api-key", "/provider vercel api-key", "/login vercel api-key":
		return len(fields) == 4 && fields[3] == "new"
	}
	return false
}

// In the provider picker, horizontal arrows can walk between columns.
func (c *composer) providerArrow(k key) key {
	if k != left && k != right || c.slash.dismissed {
		return k
	}
	start, end := c.selectedRange()
	command, _, nested := strings.Cut(c.slash.command, " ")
	if start != end || command != "/provider" && command != "/login" {
		return k
	}
	if k == left && nested {
		return backProviderColumn
	}
	if k == right && c.cursor == len(c.text) && len(c.slash.items) > 0 {
		return '\r'
	}
	return k
}

// A typed provider label wins over a highlighted longer match. When two
// rows have the same label, keep the highlighted one so either is selectable.
func (m *slashMenu) selectedCompletion() slashCommand {
	item := m.items[m.selected]
	command, _, _ := strings.Cut(m.command, " ")
	if command == "/provider" || command == "/login" {
		const exactLabel = 5 // menuMatch with a single name field
		if item.rank != exactLabel {
			for _, candidate := range m.items {
				if candidate.rank == exactLabel {
					return candidate
				}
			}
		}
	}
	return item
}

func (c *composer) slashKey(k key) bool {
	m := &c.slash
	if k == backProviderColumn {
		pos := strings.LastIndexByte(m.command, ' ')
		parent, selected := m.command[:pos+1], m.command[pos+1:]
		c.set(parent)
		c.slash.update(c)
		for i, row := range c.slash.items {
			if row.name == selected || selected == "gateway" && row.gatewayAlias {
				c.slash.selected = i
				break
			}
		}
		return true
	}
	if m.command == "/model" && !m.dismissed && c.cursor == len(c.text) {
		switch {
		case m.modelFlow && k == left && m.modelStage != "":
			return c.backModelColumn()
		case m.modelFlow && k == ' ' && m.modelStage == "" && len(m.items) > 0 && strings.TrimSpace(string(c.text)) == m.modelPrefix+m.items[m.selected].name:
			// A completed ID with only speed controls skips the effort column.
			catalog, _, _ := c.modelOptions()
			entry := inlineModel(catalog, m.items[m.selected].name)
			if entry != nil && entry.Capabilities != nil && len(entry.Efforts) == 0 && len(inlineSpeeds(entry)) > 0 {
				c.set(m.modelPrefix + entry.ID + " auto ")
				c.slash.modelFlow = true
				c.slash.update(c)
				return true
			}
		case m.modelNotice != "" && k == '\t':
			return true
		case m.modelNotice == "loading models..." && k == '\r' && strings.TrimSpace(string(c.text)) == "/model":
			return true
		}
	}
	command, _, _ := strings.Cut(m.command, " ")
	if k == 27 && (command == "/effort" || command == "/model" || command == "/provider" || command == "/login") && !m.dismissed {
		m.dismissed = true
		m.keepModelEffort = false
		m.items = nil
		return true
	}
	if s := m.copySnapshot; s != nil {
		switch k {
		case '\t', '\r', '\n':
			if strings.TrimSpace(s.query) == "" && !s.moved && k != '\t' {
				return false
			}
			if _, ok := c.checkCopySnapshot(); !ok {
				m.dismissed = false
				return true
			}
		case 27:
			if len(m.items) == 0 && !m.dismissed {
				s.moved = false
				m.dismissed = true
				return true
			}
		}
	}
	if m.suffixVisible {
		switch k {
		case 27:
			m.dismissed = true
			m.suffix, m.suffixVisible = "", false
			return true
		case right, '\t':
			suffix := []rune(m.suffix)
			c.replaceText(c.cursor, c.cursor, suffix, c.cursor+len(suffix))
			m.update(c)
			return true
		}
	}
	if len(m.items) == 0 {
		return m.dismissed && k == '\t'
	}
	switch k {
	case up, down, selectUp, selectDown, pageUp, pageDown, selectPageUp, selectPageDown:
		// A wrapped draft owns vertical motion unless the terminal caps
		// it at one row. Dedicated argument pickers retain their keys.
		if m.command == "" && len(c.rows) > 1 && c.pageRows > 1 {
			return false
		}
		if m.copySnapshot != nil {
			m.copySnapshot.moved = true
		}
		if m.command == "/model" {
			m.modelFlow = true
		}
		delta := verticalDelta(k, c.pageRows)
		m.selected = wrapSelection(m.selected, delta, len(m.items))
	case 27:
		m.dismissed = true
		if m.copySnapshot != nil {
			m.copySnapshot.moved = false
		}
		m.items = nil
	case ' ':
		item := m.selectedCompletion()
		if item.gatewayAlias && c.cursor == len(c.text) && strings.EqualFold(strings.TrimSpace(string(c.text)), m.command+" vercel") {
			c.set(m.command + " gateway ")
			m.update(c)
			return true
		}
		return false
	case '\t', '\r', '\n':
		if m.tabOnly && k != '\t' {
			return false
		}
		if m.command == "/model" {
			return c.completeModelKey(k)
		}
		item := m.selectedCompletion()
		if item.skill != nil {
			start := len(c.text) - len([]rune(strings.TrimLeft(string(c.text), " \t\r\n")))
			skill := *item.skill
			c.set(string(c.text[:start]) + "$" + skill.Name + " ")
			c.bound = []boundSkill{{start: start, skill: skill, ownsSpace: true}}
			c.autoSpaceCursor = c.cursor
			return true
		}
		command := item.name
		if item.gatewayAlias && k != '\t' {
			command = "gateway"
		}
		if m.command != "" {
			command = m.command + " " + command
		}
		if m.command == "/copy" && m.copySnapshot != nil {
			s, labels := m.copySnapshot, m.copyLabels
			s.query = item.name
			c.set(command)
			c.slash.command = "/copy"
			c.slash.copySnapshot, c.slash.copyLabels = s, labels
			if k == '\t' {
				c.slash.update(c)
				return true
			}
			return false
		}
		if k == '\t' {
			openModel := m.command == "" && item.name == "/model"
			openEffort := m.command == "" && item.name == "/effort"
			if m.moreArguments || m.command == "" && item.takesArguments() {
				command += " "
			}
			c.set(command)
			c.slash.modelAnchor = openModel
			c.slash.effortAnchor = openEffort
			c.slash.update(c)
			if item.name == "vercel" && !item.gatewayAlias && (m.command == "/provider" || m.command == "/login") {
				for i, row := range m.items {
					if row.name == item.name && !row.gatewayAlias {
						m.selected = i
						break
					}
				}
			}
			c.updateWorkspaceActions()
			return true
		}
		if canonicalSlashName(command) == "/image" || command == "/rename" || command == "/shell" {
			c.set(command + " ")
			return true
		}
		c.set(command)
		return false // Dispatch the completed command through the normal Enter path.
	default:
		return false
	}
	return true
}
