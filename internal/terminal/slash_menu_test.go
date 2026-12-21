package terminal

import (
	"slices"
	"strings"
	"testing"
	"time"

	"gx/internal/mcp"
	"gx/internal/syntax"
)

func TestSlashSelectionScrollAndDismiss(t *testing.T) {
	var c composer
	c.set("/")
	c.slash.update(&c)
	for step, want := range []int{0, 1, 2, 3, 4, 4} {
		rows := c.slash.rows(80, 29, syntax.Palette{}, true)
		if !strings.HasPrefix(rows[1+want], "❯ ") {
			t.Fatalf("selected row %d: %v", want, rows)
		}
		if step < 5 {
			c.slashKey(down)
		}
	}
	c.slashKey(up)
	if rows := c.slash.rows(80, 29, syntax.Palette{}, true); !strings.HasPrefix(rows[4], "❯ ") {
		t.Fatal(rows)
	}
	c.slashKey(27)
	c.edit('m')
	c.slash.update(&c)
	if len(c.slash.items) != 0 {
		t.Fatal("typing after Escape reopened the menu")
	}
	c.edit(21)
	c.slash.update(&c)
	c.edit('/')
	c.slash.update(&c)
	if len(c.slash.items) == 0 {
		t.Fatal("new slash trigger failed to reopen the menu")
	}
}

func TestSlashFuzzyTab(t *testing.T) {
	var c composer
	c.set("   /name")
	c.slash.update(&c)
	if !c.slashKey('\t') || string(c.text) != "/rename " {
		t.Fatal(string(c.text))
	}
	c.set("/vers")
	c.slash.update(&c)
	c.slashKey(27)
	if !c.slashKey('\t') || string(c.text) != "/vers" {
		t.Fatal("Tab edited dismissed slash query")
	}
}

func TestSlashTabStartsArguments(t *testing.T) {
	for _, tc := range []struct{ draft, want string }{
		{"/sou", "/sound "}, {"/sett", "/settings "}, {"/mcp", "/mcp "},
		{"/wor", "/workspace "}, {"/resum", "/resume"}, {"/vers", "/version"},
	} {
		var c composer
		c.set(tc.draft)
		c.slash.update(&c)
		if !c.slashKey('\t') || string(c.text) != tc.want {
			t.Errorf("%q completed to %q, want %q", tc.draft, c.text, tc.want)
		}
		if tc.want == "/workspace " && len(c.workspaceActions) != 4 {
			t.Fatal("workspace actions missing after Tab")
		}
	}
	for _, draft := range []string{"/shel", "/shell"} {
		var c composer
		c.set(draft)
		c.slash.update(&c)
		if !c.slashKey('\r') || string(c.text) != "/shell " {
			t.Fatal("Enter should wait for the shell argument", string(c.text))
		}
	}
}

func TestPermissionsTabLeavesCursorAtEndOfVerb(t *testing.T) {
	var c composer
	c.set("/permissions re")
	c.slash.update(&c)
	if !c.slashKey('\t') {
		t.Fatal("Tab did not select the permission verb")
	}
	for _, ch := range "allow" {
		c.edit(key(ch))
	}
	if got := string(c.text); got != "/permissions rememberallow" {
		t.Fatalf("draft after Tab and typing allow = %q", got)
	}
}

func TestSlashMCPArguments(t *testing.T) {
	loads := 0
	c := composer{loadServers: func() []mcp.ServerCompletion {
		loads++
		return []mcp.ServerCompletion{{Name: "catalog-prod", Source: "profile"}, {Name: "catalog", Source: "project"}}
	}}
	c.set("/mcp SH")
	c.slash.update(&c)
	if len(c.slash.items) != 1 || c.slash.items[0].name != "show" || loads != 0 {
		t.Fatal(c.slash.items, loads)
	}
	c.slashKey('\t')
	for _, r := range " catalog" {
		c.edit(key(r))
		c.slash.update(&c)
	}
	if loads != 1 || len(c.slash.items) != 2 || c.slash.items[c.slash.selected].name != "show catalog" {
		t.Fatal(c.slash, loads)
	}
	c.set("/mcp reject ")
	c.slash.update(&c)
	if len(c.slash.items) != 1 || c.slash.items[0].name != "reject catalog" {
		t.Fatal(c.slash.items)
	}
	c.set("/mcp show catalog --json")
	c.slash.update(&c)
	if len(c.slash.items) != 0 {
		t.Fatal(c.slash.items)
	}
}

func TestAllowlistTabCompletion(t *testing.T) {
	for _, tc := range []struct{ draft, want string }{
		{"/allowlist v", "/allowlist view "},
		{"/allowlist view gl", "/allowlist view global"},
		{"/allowlist GLOBAL   RE", "/allowlist global remove "},
		{"/allowlist global reset com", "/allowlist global reset commands"},
		{"/allowlist\tglobal\tadd\tweb", "/allowlist global add web-fetch-domain "},
		{"/allowlist global add web", "/allowlist global add web-fetch-domain "},
		{"/allowlist workspace remove ur", "/allowlist workspace remove url "},
		{"/allowlist reset web", "/allowlist reset web-fetch-domains"},
		{"/allowlist add com", "/allowlist add command "},
		{"/allowlist workspace add tool rea", "/allowlist workspace add tool read_file"},
		{"/allowlist global add tool ins", "/allowlist global add tool install_skill"},
		{"/allowlist remove tool su", "/allowlist remove tool subagent"},
		{"/allowlist workspace add tool gr", "/allowlist workspace add tool grep_files"},
		{"/allowlist remove tool ski", "/allowlist remove tool skill"},
	} {
		var c composer
		c.set(tc.draft)
		c.slash.update(&c)
		if !c.slashKey('\t') || string(c.text) != tc.want {
			t.Errorf("%q completed to %q, want %q", tc.draft, c.text, tc.want)
		}
	}
	for _, draft := range []string{
		"/allowlist add command go test ./...", "/allowlist remove tool custom",
		"/allowlist workspace view ", "/allowlist reset all ", "/allowlist add tool skill extra",
	} {
		var c composer
		c.set(draft)
		c.slash.update(&c)
		if c.slashKey('\r') || string(c.text) != draft {
			t.Errorf("Enter changed %q to %q", draft, c.text)
		}
	}
}

func TestInlineSlashTrigger(t *testing.T) {
	for _, draft := range []string{"/he", "  /he", "explain /", "explain/he", "explain /help ", "explain /HE"} {
		var c composer
		c.set(draft)
		c.slash.update(&c)
		if c.slash.suffix != "" {
			t.Fatalf("%q suggested %q", draft, c.slash.suffix)
		}
	}
	var c composer
	c.set("explain /he later")
	c.cursor = len("explain /he")
	c.slash.update(&c)
	if c.slash.suffix != "" {
		t.Fatal("completion inside a draft")
	}
	c.set("explain /he")
	c.slash.update(&c)
	if c.slash.suffix != "lp" || c.slashKey(right) {
		t.Fatal("unrendered suggestion accepted")
	}
	c.slash.suffixVisible = true
	c.slashKey(27)
	c.edit('l')
	c.slash.update(&c)
	if c.slash.suffix != "" {
		t.Fatal("dismissed suggestion reopened")
	}
	for _, r := range " /he" {
		c.edit(key(r))
		c.slash.update(&c)
	}
	if c.slash.suffix != "lp" {
		t.Fatal("new token did not suggest help")
	}
}

func TestServerCompletionRefreshPreservesSelection(t *testing.T) {
	rows := []mcp.ServerCompletion{{Name: "a", Description: "not started"}, {Name: "b", Description: "connecting"}}
	c := composer{loadServers: func() []mcp.ServerCompletion { return rows }}
	c.set("/mcp show ")
	c.slash.update(&c)
	c.slash.selected = 1
	rows[1].Description = "ready, 2 tools"
	c.slash.loaded = time.Time{}
	if !c.refreshSlashMenu() || c.slash.selected != 1 || c.slash.items[1].description != "ready, 2 tools" {
		t.Fatal(c.slash.items, c.slash.selected)
	}
	if c.refreshSlashMenu() {
		t.Fatal("unchanged menu requested a repaint")
	}
}

func TestProviderArgumentCompletion(t *testing.T) {
	c := composer{providerOptions: func() ([]string, string) {
		return []string{"chat", "codex", "company-api", "code-proxy"}, "codex"
	}}
	for _, command := range []string{"/provider", "/login"} {
		c.set(command + " ")
		c.slash.update(&c)
		if item := c.slash.items[c.slash.selected]; item.name != "codex" || item.description != "current" {
			t.Fatal(item)
		}
		c.set(command + " cod")
		c.slash.update(&c)
		if len(c.slash.items) != 2 || c.slash.items[0].name != "codex" || c.slash.items[1].name != "code-proxy" {
			t.Fatal(c.slash.items)
		}
		c.slashKey(down)
		if !c.slashKey('\t') || string(c.text) != command+" code-proxy" {
			t.Fatal(string(c.text))
		}
		if c.slashKey('\r') || string(c.text) != command+" code-proxy" {
			t.Fatal("Enter failed to dispatch the selected connection")
		}
		c.set(command + " missing")
		c.slash.update(&c)
		if c.slashKey('\r') || string(c.text) != command+" missing" {
			t.Fatal("unknown provider must reach the command handler")
		}
	}
}

func TestProviderPickerKeepsColumnAcrossCursorAndTokenSpacing(t *testing.T) {
	c := composer{
		providerOptions: func() ([]string, string) { return []string{"google", "gateway"}, "google" },
		googleMethods:   true, gatewayMethods: true, gatewayKeys: []string{"env", "saved"},
	}
	for _, command := range []string{"/provider", "/login"} {
		for _, tc := range []struct{ arg, row string }{
			{"goo", "google"},
			{"google\t ap", "api-key"},
			{"gateway\t oa", "oauth"},
			{"vercel\t api-key\t sa", "saved"},
		} {
			c.set(command + " " + tc.arg)
			c.cursor--
			c.slash.update(&c)
			if len(c.slash.items) != 1 || c.slash.items[0].name != tc.row {
				t.Fatalf("%q at cursor %d: got %v, want %s", string(c.text), c.cursor, c.slash.items, tc.row)
			}
			if !c.slashKey('\t') || !strings.HasSuffix(string(c.text), " "+tc.row) {
				t.Fatalf("completion did not select %s: %q", tc.row, string(c.text))
			}
		}
	}
}

func TestProviderColumnArrows(t *testing.T) {
	c := composer{
		providerOptions: func() ([]string, string) { return []string{"chat", "gateway"}, "chat" },
		gatewayMethods:  true, gatewayKeys: []string{"env", "saved"},
	}
	c.set("/login vercel api-key ")
	c.slash.update(&c)
	for _, want := range []string{"api-key", "vercel"} {
		if !c.slashKey(c.providerArrow(left)) || c.slash.items[c.slash.selected].name != want {
			t.Fatalf("Left reached %q with rows %v, expected %s selected", string(c.text), c.slash.items, want)
		}
	}
	if c.providerArrow(left) != left || c.providerArrow(right) != '\r' {
		t.Fatal("provider root should submit only on Right")
	}
	c.cursor--
	if c.providerArrow(right) != right {
		t.Fatal("Right inside the draft should move the cursor")
	}
	c.set("/login gateway missing")
	c.slash.update(&c)
	if c.providerArrow(right) != right {
		t.Fatal("Right should leave unmatched text alone")
	}
	c.set("/login gateway api")
	c.slash.update(&c)
	c.selecting, c.anchor = true, 0
	if c.providerArrow(right) != right || c.providerArrow(left) != left {
		t.Fatal("an active selection should retain both arrows")
	}
}

func TestProviderEscapePreservesDraftUntilTriggerChanges(t *testing.T) {
	c := composer{
		providerOptions: func() ([]string, string) { return []string{"chat", "google"}, "chat" },
		googleMethods:   true,
	}
	for _, draft := range []string{"/provider goo", "/login google api-key", "/login google unknown"} {
		c.set(draft)
		c.slash.update(&c)
		if !c.slashKey(27) || !c.slash.dismissed || len(c.slash.items) != 0 || string(c.text) != draft || c.atKeyMethod() {
			t.Fatalf("Escape failed to dismiss picker for %q", draft)
		}
		c.edit(' ')
		c.slash.update(&c)
		if !c.slash.dismissed || len(c.slash.items) != 0 || c.slashKey(27) {
			t.Fatal("editing the same provider query should leave it dismissed")
		}
		c.edit(21)
		for _, r := range "/provider" {
			c.edit(key(r))
		}
		c.slash.update(&c)
		if c.slash.dismissed || len(c.slash.items) == 0 {
			t.Fatal("returning to the slash command should reopen its picker")
		}
	}
}

func TestConfiguredVercelKeepsItsOwnProviderEntry(t *testing.T) {
	c := composer{gatewayMethods: true, providerOptions: func() ([]string, string) { return []string{"gateway", "vercel"}, "vercel" }}
	c.set("/login vercel")
	c.slash.update(&c)
	if len(c.slash.items) != 2 || !c.slash.items[0].gatewayAlias || !strings.Contains(c.slash.items[1].description, "current") {
		t.Fatal(c.slash.items)
	}
	c.slashKey(down)
	c.slashKey('\t')
	if c.slash.selected != 1 || c.slashKey('\r') || string(c.text) != "/login vercel" {
		t.Fatal("configured connection lost after Tab", string(c.text), c.slash.items)
	}
	c.set("/login VRC")
	c.slash.update(&c)
	if c.slashKey('\r') || string(c.text) != "/login gateway" {
		t.Fatal("fuzzy built-in selection", string(c.text))
	}
	c.set("/login vercel")
	c.slash.update(&c)
	if !c.slashKey(' ') || string(c.text) != "/login gateway " || len(c.slash.items) != 2 {
		t.Fatal("Space failed to open built-in Gateway methods", string(c.text))
	}
	c.set("/login vercel ")
	c.slash.update(&c)
	if len(c.slash.items) == 2 && c.slash.items[0].name == "oauth" {
		t.Fatal("offered built-in sign-in for configured vercel connection")
	}
}

func TestProviderExactLabelWinsOverLongerHighlightedMatch(t *testing.T) {
	c := composer{providerOptions: func() ([]string, string) { return []string{"codex", "codex-local"}, "codex-local" }}
	for _, k := range []key{'\t', '\r'} {
		c.set("/provider CODEX")
		c.slash.update(&c)
		c.slashKey(down)
		c.slashKey(k)
		if string(c.text) != "/provider codex" {
			t.Fatal(string(c.text))
		}
	}
}

func TestGoogleProviderMethods(t *testing.T) {
	c := composer{providerOptions: func() ([]string, string) { return []string{"chat", "google"}, "chat" }}
	for _, command := range []string{"/login", "/provider"} {
		c.googleMethods = true
		c.set(command + " google ")
		c.slash.update(&c)
		if len(c.slash.items) != 2 || c.slash.items[0].name != "plan" || c.slash.items[1].name != "api-key" {
			t.Fatal(c.slash.items)
		}
		c.slashKey(down)
		c.slashKey('\t')
		if string(c.text) != command+" google api-key" || !c.atKeyMethod() {
			t.Fatal(string(c.text))
		}
		c.slashKey(c.providerArrow(left))
		if string(c.text) != command+" " || c.slash.items[c.slash.selected].name != "google" {
			t.Fatal("return to provider column", string(c.text), c.slash)
		}
		c.googleMethods = false // A configured connection can also be named google.
		c.set(command + " google api")
		c.slash.update(&c)
		if len(c.slash.items) != 0 || c.atKeyMethod() {
			t.Fatal("configured connection offered Google sign-in", c.slash.items)
		}
	}
}

func TestSlashAliases(t *testing.T) {
	for primary, alias := range slashAliases {
		var c composer
		c.set(alias)
		c.slash.update(&c)
		if len(c.slash.items) == 0 || c.slash.items[0].name != alias || !isSlashCommand(alias+" arg") {
			t.Fatalf("%s failed to resolve or rank first", alias)
		}
		if primary != alias && slices.ContainsFunc(c.slash.items, func(row slashCommand) bool { return row.name == primary }) {
			t.Fatalf("%s duplicated %s", alias, primary)
		}
		help := openCommandHelp(false, false)
		help.query.set(alias)
		help.filter()
		if len(help.matches) == 0 || help.matches[0].name != primary {
			t.Fatalf("help search for %s did not find %s", alias, primary)
		}
		if name, stage := help.selection(); name != alias || stage {
			t.Fatalf("exact help selection %s, %v", name, stage)
		}
	}
	var c composer
	c.set("/ba")
	c.slash.update(&c)
	if len(c.slash.items) != 2 || c.slash.items[0].name != "/balance" || c.slash.items[1].name != "/feedback" {
		t.Fatal(c.slash.items)
	}
	c.set("look at /bal")
	c.slash.update(&c)
	if c.slash.suffix != "ance" {
		t.Fatal(c.slash.suffix)
	}
	c.set("/hooks tr")
	c.slash.update(&c)
	if !c.slashKey('\t') || string(c.text) != "/hooks trust" {
		t.Fatal(string(c.text))
	}
}

func TestCopyPickerRefusesReassignedTarget(t *testing.T) {
	owner := "one"
	replies := []string{"```\nsame\nnew\n```", "```\nsame\nold\n```"}
	c := composer{copyReplies: func() (string, []string) { return owner, replies }}
	c.set("/copy code_same_2")
	c.slash.update(&c)
	if !c.slashKey('\t') || string(c.text) != "/copy code_same_2" {
		t.Fatal("tab failed to complete target")
	}
	replies = []string{"```\nsame\nalt\n```", replies[0]}
	if !c.slashKey('\r') || len(c.slash.items) != 0 || !c.slash.copySnapshot.stale {
		t.Fatal("submitted a reassigned target")
	}
	if rows := c.slash.rows(80, 20, syntax.Palette{}, false); len(rows) != 1 || !strings.Contains(rows[0], "edit to refresh") {
		t.Fatal(rows)
	}
	c.slashKey(27)
	if !c.slashKey('\r') || c.slash.dismissed {
		t.Fatal("dismissal allowed stale named target")
	}
	c.edit(127)
	c.slash.update(&c)
	if c.slash.copySnapshot.stale || len(c.slash.items) == 0 {
		t.Fatal("editing did not refresh labels")
	}
	owner = "two"
	if !c.slashKey('\t') || !c.slash.copySnapshot.stale {
		t.Fatal("identical replies from a different session accepted")
	}
}

func TestCopyPickerBareAndMovedSelection(t *testing.T) {
	replies := []string{"```\nsample\n```"}
	c := composer{copyReplies: func() (string, []string) { return "session", replies }}
	c.set("/copy ")
	c.slash.update(&c)
	if !c.slashKey(down) {
		t.Fatal("could not select target")
	}
	replies = []string{"different"}
	if !c.slashKey('\r') {
		t.Fatal("stale highlighted target submitted")
	}
	if !c.slashKey(27) || c.slashKey('\r') || string(c.text) != "/copy " {
		t.Fatal("bare copy should dispatch after Escape")
	}
}

func TestCopyPickerRecognizesBareAndFilteredInput(t *testing.T) {
	c := composer{copyReplies: func() (string, []string) { return "one", []string{"reply"} }}
	for _, line := range []string{"/copy", " /copy ", "/copy all"} {
		c.set(line)
		c.cursor = 1
		c.slash.update(&c)
		if len(c.slash.items) < 1 || c.slash.items[0].name != "all" {
			t.Fatal(line, c.slash.items)
		}
	}
	c.set("/copy missing")
	c.slash.update(&c)
	if rows := c.slash.rows(80, 20, syntax.Palette{}, false); !slices.Equal(rows, []string{"no matching copy targets"}) {
		t.Fatal(rows)
	}
	for _, line := range []string{"/COPY", "/Copy all", "/copying"} {
		c.set(line)
		c.slash.update(&c)
		if c.slash.copySnapshot != nil {
			t.Fatal(line)
		}
	}
}

func TestCopyPickerDismissalEndsOnTriggerChange(t *testing.T) {
	replies := []string{"first"}
	c := composer{copyReplies: func() (string, []string) { return "one", replies }}
	c.set("/copy")
	c.slash.update(&c)
	c.slashKey(27)
	replies = []string{"second"}
	for _, r := range " all" {
		c.edit(key(r))
		c.slash.update(&c)
	}
	if !c.slash.dismissed || c.slash.copySnapshot != nil || c.slashKey('\r') {
		t.Fatal("a new typed target inherited the dismissed selection")
	}
	for range 5 {
		c.edit(127)
		c.slash.update(&c)
	}
	c.edit('y')
	c.slash.update(&c)
	if c.slash.dismissed || c.slash.copySnapshot == nil {
		t.Fatal("copy picker did not reopen after trigger changed")
	}
}

func TestInlineEffortUsesModelLevels(t *testing.T) {
	c := composer{effortOptions: func() ([]string, string) { return []string{"auto", "future-tier", "low", "high", "xhigh"}, "xhigh" }}
	c.set("/effort")
	c.slash.update(&c)
	if !c.slashKey('\t') || string(c.text) != "/effort " || c.slash.items[c.slash.selected].name != "xhigh" {
		t.Fatal("Tab on bare effort did not highlight active level", c.slash.items)
	}
	c.edit('h')
	c.slash.update(&c)
	if len(c.slash.items) != 2 || c.slash.items[0].name != "high" || c.slash.items[1].name != "xhigh" {
		t.Fatal(c.slash.items)
	}
	c.slashKey(down)
	if !c.slashKey('\t') || string(c.text) != "/effort xhigh" {
		t.Fatal(string(c.text))
	}
	c.set("/effort ft")
	c.slash.update(&c)
	if c.slashKey('\r') || string(c.text) != "/effort future-tier" {
		t.Fatal(string(c.text))
	}
	c.set("/effort bogus")
	c.slash.update(&c)
	if rows := c.slash.rows(80, 10, syntax.Palette{}, false); !slices.Equal(rows, []string{"no matching effort"}) {
		t.Fatal(rows)
	}
	if !c.slashKey(27) || c.slashKey('\r') {
		t.Fatal("dismissal or typed fallback failed")
	}
	c.effortOptions = func() ([]string, string) { return []string{"auto"}, "auto" }
	c.set("/effort ")
	c.slash.update(&c)
	if len(c.slash.items) != 0 || len(c.slash.rows(80, 10, syntax.Palette{}, false)) != 0 {
		t.Fatal("model without levels offered effort completion")
	}
}

func TestSlashMCPServerTargets(t *testing.T) {
	c := composer{loadServers: func() []mcp.ServerCompletion {
		return []mcp.ServerCompletion{
			{Name: "local-gateway", Transport: "stdio", Source: "project"},
			{Name: "cloud-catalog", Transport: "http", Source: "profile"},
			{Name: "cluster-gateway", Transport: "http", Source: "project"},
		}
	}}
	for _, tc := range []struct {
		line string
		want []string
	}{
		{"/mcp login ", []string{"login cloud-catalog", "login cluster-gateway"}},
		{"/mcp logout loc", nil},
		{"/mcp show log", []string{"show cloud-catalog"}},
		{"/mcp show clu gat", []string{"show cluster-gateway"}},
		{"/mcp show -gat", []string{"show local-gateway", "show cluster-gateway"}},
		{"/mcp login cloud -cat", []string{"login cloud-catalog"}},
		{"/mcp approve clu", []string{"approve cluster-gateway"}},
	} {
		c.set(tc.line)
		c.slash.update(&c)
		var got []string
		for _, row := range c.slash.items {
			got = append(got, row.name)
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%q returned %v, want %v", tc.line, got, tc.want)
		}
	}
}

func TestPastedSlashCommandSeparators(t *testing.T) {
	for draft, want := range map[string]string{
		"/sound\tma": "/sound max", "/statusline\tcon": "/statusline context",
		"/permissions\tful": "/permissions full-access",
	} {
		var c composer
		c.setDraft(draft)
		c.slash.update(&c)
		if !c.slashKey('\t') || string(c.text) != want {
			t.Errorf("Tab on %q produced %q", draft, string(c.text))
		}
	}
	var c composer
	c.setDraft("\n  /workspace\tad")
	c.updateWorkspaceActions()
	if !c.workspaceActionKey('\t') || string(c.text) != "/workspace add " {
		t.Fatal("workspace path completion:", string(c.text))
	}
	for _, draft := range []string{"/exit\t", "/quit\nextra", "/version extra", "/sound\non"} {
		c.setDraft(draft)
		c.slash.update(&c)
		if len(c.slash.items) != 0 {
			t.Errorf("unexpected completions for %q: %v", draft, c.slash.items)
		}
	}
}

func TestRouteSlashSubmission(t *testing.T) {
	for _, tc := range []struct {
		text             string
		dismissed, local bool
	}{
		{"/quit extra", false, true}, {"/exit", true, true}, {"/setup", false, true},
		{"/he", true, false}, {"/output quiet", false, false}, {"/tmp/test.go", false, false},
		{"  /tmp/test.go needs fixing", false, false}, {"/unknown ", false, false},
	} {
		if got := routeSlashCommand(tc.text, tc.dismissed); got != tc.local {
			t.Errorf("routeSlashCommand(%q, %v) = %v", tc.text, tc.dismissed, got)
		}
	}
}

func TestRecalledSlashCommandLeavesArrowsForHistory(t *testing.T) {
	var c composer
	c.remember("/version")
	c.set("draft")
	c.edit(up)
	c.edit(up)
	c.slash.update(&c)
	if string(c.text) != "/version" || len(c.slash.items) != 0 || c.slashKey(down) {
		t.Fatalf("unexpected completion on recall: %q %v", c.text, c.slash.items)
	}
	c.edit(down)
	if string(c.text) != "draft" {
		t.Fatalf("lost draft: %q", c.text)
	}
	c.edit(up)
	c.edit(up)
	c.edit(127)
	c.slash.update(&c)
	if len(c.slash.items) == 0 || c.slash.items[0].name != "/version" {
		t.Fatalf("missing completion after editing: %v", c.slash.items)
	}
}

// Ported from fx/tests/e2e/tui-input-navigation.test.ts.
func TestSlashArrowRoutingAfterResize(t *testing.T) {
	var c composer
	c.set("       /")
	c.slash.update(&c)
	resize := func(cols, height int) { c.pageRows = draftPageRows(height); c.layoutDraft(cols, cols-2) }
	resize(80, 24)
	if !c.slashKey(selectDown) || c.slash.selected != 1 {
		t.Fatal("Shift+Down should highlight the next command")
	}
	if !c.slashKey(selectUp) || c.slash.selected != 0 {
		t.Fatal("Shift+Up should highlight the previous command")
	}
	resize(8, 10)
	if len(c.rows) < 2 {
		t.Fatal("expected wrapped draft")
	}
	for _, k := range []key{up, down, selectDown, selectUp, pageDown, selectPageUp} {
		if c.slashKey(k) {
			t.Errorf("menu took %v from wrapped draft", k)
		}
	}
	if c.slash.selected != 0 {
		t.Fatal("changed highlight")
	}
	c.edit(selectUp)
	if !c.selecting || draftRowAt(c.rows, c.cursor) != 0 {
		t.Fatal("selection did not move to first row")
	}
	c.edit(draftEnd)
	resize(8, 6)
	if !c.slashKey(down) || c.slash.selected != 1 {
		t.Fatal("single visible row should navigate commands")
	}
	if rows := c.slash.rows(7, 5, syntax.Palette{}, true); len(rows) < 3 || rows[1] != "  /help" || rows[2] != "❯ /cle…" {
		t.Fatalf("tiny picker %q", rows)
	}
	resize(80, 24)
	if !c.slashKey(up) || c.slash.selected != 0 {
		t.Fatal("wide menu should navigate again")
	}
}

func TestWorkspaceActionEnterDispatchesSelection(t *testing.T) {
	for _, tc := range []struct {
		draft string
		move  bool
		want  string
	}{
		{"/workspace ", false, "/workspace list"},
		{"/workspace li", false, "/workspace list"},
		{"/workspace cl", false, "/workspace clear"},
		{"/workspace ", true, "/workspace add"},
		{" /workspace\tRE", false, "/workspace remove"},
	} {
		for _, enter := range []key{'\r', '\n'} {
			var c composer
			c.setDraft(tc.draft)
			c.updateWorkspaceActions()
			if tc.move && !c.workspaceActionKey(down) {
				t.Fatal("missing actions")
			}
			if c.workspaceActionKey(enter) || string(c.text) != tc.want {
				t.Errorf("%q should dispatch %q, draft %q", tc.draft, tc.want, string(c.text))
			}
		}
	}
}

func TestVerbSuggestionsRequireTab(t *testing.T) {
	for _, tc := range []struct{ draft, completion string }{
		{"/shell ", "/shell reload"},
		{"/shell r", "/shell reload"},
		{"/sandbox se", "/sandbox setup"},
		{"/hook li", "/hook list"},
		{"/hooks te", "/hooks test"},
		{"/mods up", "/mods update"},
	} {
		c := composer{mods: true}
		c.set(tc.draft)
		c.slash.update(&c)
		if c.slashKey('\r') || string(c.text) != tc.draft {
			t.Errorf("Enter changed %q to %q", tc.draft, string(c.text))
		}
		if !c.slashKey('\t') || string(c.text) != tc.completion {
			t.Errorf("Tab changed %q to %q", tc.draft, string(c.text))
		}
	}
}

func TestMCPConfiguredNamesInComposer(t *testing.T) {
	rows := []mcp.ServerCompletion{{Name: "two words", Source: "project"}, {Name: "two-words", Source: "project"}, {Name: "can't", Source: "project"}, {Name: "--all", Source: "project"}}
	c := composer{loadServers: func() []mcp.ServerCompletion { return rows }}
	for _, draft := range []string{"/mcp approve ", "/mcp show\ttwo", "/mcp remove two wo"} {
		c.set(draft)
		c.slash.update(&c)
		if len(c.slash.items) != 1 || !strings.HasSuffix(c.slash.items[0].name, " two-words") {
			t.Fatalf("%q: %v", draft, c.slash.items)
		}
	}
	for _, name := range []string{"two words", "can't", "two --all", "λ server"} {
		menu := mcpMenu{detail: &mcp.ServerDetails{Server: mcp.Server{Name: name, Source: "project", Status: "waiting_for_approval"}}}
		for _, entry := range menu.entries() {
			args, err := commandArgs(entry.description)
			if err != nil || !slices.Equal(args, []string{"/mcp", entry.verb, name}) {
				t.Fatalf("%q: %v %v", entry.description, args, err)
			}
			c.set(entry.description)
			c.slash.update(&c)
			if len(c.slash.items) != 0 || c.slashKey('\r') || string(c.text) != entry.description {
				t.Fatalf("changed quoted command %q", entry.description)
			}
		}
	}
}

func TestSlashSearchAcrossNameAndAlias(t *testing.T) {
	var c composer
	c.set("/cred bal")
	c.slash.update(&c)
	if len(c.slash.items) != 1 || c.slash.items[0].name != "/credits" {
		t.Fatalf("matches: %v", c.slash.items)
	}
}
