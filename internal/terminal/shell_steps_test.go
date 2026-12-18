package terminal

import (
	"fmt"
	"strings"
	"testing"
)

func TestCompoundShellSteps(t *testing.T) {
	for _, tc := range []struct{ command, want string }{
		{"cd desktop && npm ci --no-audit && npm run build -- --mode production", "npm ci, npm run build"},
		{"CI=1 timeout 300 zig build test --summary all 2>&1 | tail -20", "zig build test"},
		{"git -C /tmp/project worktree add --detach /tmp/task && git status --short", "git worktree add, git status"},
		{"gh issue list -R owner/repo --json title; gh label list", "gh issue list, gh label list"},
		{"for i in $(seq 1 96); do printf 'marker %03d' \"$i\"; sleep 0.03; done", "seq, printf, sleep"},
		{"echo \"$(date)\" started && npm test -- --run", "echo, npm test"},
		{"p() { sed -n '2,20p' file; }; p file; rg -n retry src", "sed, rg"},
		{"# comment ' | bogus\nprintf x && seq 1 200 > /dev/null", "printf, seq"},
		{"sh -c 'printf start; sleep 1; printf end'", "printf, sleep, printf"},
		{"{ make lint; make test; } 2>&1 | tail -40 && echo \"fallback\"", "make lint, make test, echo"},
		{"$(git rev-parse --show-toplevel)/scripts/check.sh --fast && make lint", "check.sh, make lint"},
		{"exec python3 '/path/to/fixture.py' '/state'", "python3 fixture.py"},
		{"cat > notes.md <<'EOF'\nThe model's notes; $(not_a_command)\nEOF\nsleep 3; printf done", "cat, sleep, printf"},
		{"cat <<A <<-\"B\" > x\nx's\nA\n\tb's\n\tB\nwc -l x", "cat, wc"},
		{"grep x <<< \"it's\" && wc -l y", "grep, wc"},
		{"make && npm test && cargo build --release && go vet ./... && zig build", "make, npm test, cargo build +2 more"},
		{"while true; do curl localhost && break; sleep 1; done", "curl, sleep"},
		{"git fetch origin --quiet && git rev-list --left-right --count HEAD...origin/main", "git fetch origin, git rev-list"},
		{"cd tests/e2e && FX_SOUND=0 bun test tui-tool-story.test.ts", "bun test"},
		{"bash -c \"cd desktop && npm ci && npm run build -- --mode production\"", "npm ci, npm run build"},
		{"zsh -lc 'for i in {1..80}; do printf \"%03d\\n\" \"$i\"; done; sleep 2; : > done.txt'", "printf, sleep"},
		{"echo $((1 << 2))\nls -la", "echo, ls"},
		{"echo \"a << b\" # c << d\nls -la", "echo, ls"},
		{"cat <<EOF > f.txt; echo EOF\nbody it's\nEOF\nls >/dev/null", "cat, echo, ls"},
		{"cmd=ls; sh -c 'cmd=pwd; $cmd'; $cmd", "pwd, ls"},
		{"printf done; printf done; printf done", "printf"},
		{"if [ -f package.json ]; then npm test; fi", "npm test"},
		{"prefix=/bin/ls; $prefix; # ; body\nls -la", "ls"},
		{"sh ./scripts/send.sh 925 \"secret message | more\" | tail -1", "sh send.sh"},
	} {
		if got := shellSteps(tc.command); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.command, got, tc.want)
		}
	}
}

// Ported from the shell syntax cases in fx's tui-tool-story suite.
func TestShellStorySyntax(t *testing.T) {
	for _, tc := range []struct{ command, want string }{
		{"echo \"$(( $(printf \"\\\\\n\" | wc -c) ))\"\nls -la", "echo, ls"},
		{"cat > notes.md <\\\n<'EOF'\nThe model's notes\nEOF\nwc -l notes.md", "cat, wc"},
		{"echo $(( 1 + $(echo 2 # don't\n) ))\nls -la", "echo, ls"},
		{"echo \"$(( $(echo \"$(printf \")))\" | wc -c)\") ))\"\nls -la", "echo, ls"},
		{"echo $(( 1 + $(printf %s $(echo 1)#2 | wc -c) ))\nls -la", "echo, ls"},
		{"echo $(( 1 + $(printf %s \"$(echo 1)\"#2 | wc -c) ))\nls -la", "echo, ls"},
		{"echo $(( 1 + $(printf %s $(( 1 + $(echo 2) ))#2 | wc -c) ))\nls -la", "echo, ls"},
		{"echo $(( 1 + $(printf %s <(echo 1)#2 | wc -c) ))\nls -la", "echo, ls"},
		{"echo $(( 1 + $(printf %s >(cat >/dev/null)#2 | wc -c) ))\nls -la", "echo, ls"},
		{"echo $(echo 1)#2; ls -la", "echo, ls"},
		{"echo $(echo 1)#2; printf $(echo 3)#4; ls -la", "echo, printf, ls"},
		{"(echo ok)# comment; hidden\nls", "echo, ls"},
		{"echo $(echo 1) # ignored; not_a_step\nls", "echo, ls"},
		{"printf '%s' ')#not a command; hidden'; ls", "printf, ls"},
		{"echo $(( 1 + 1 ))#2; ls -la", "echo, ls"},
		{"echo $(printf %s $(echo 1)#2 | wc -c)\nls -la", "echo, ls"},
		{"echo <(echo 1)#2; ls -la", "echo, ls"},
		{"shopt -s extglob\necho @(a|b)#2; ls -la", "echo, ls"},
		{"shopt -s extglob\necho $(( 1 + $(printf %s @(a|b)#2 | wc -c) ))\nls -la", "echo, ls"},
		{"echo $(( $(a=(\n 1 # don't\n 2\n); echo ${#a[@]}) ))\nls -la", "echo, ls"},
		{"echo $(( $(f( )# don't\n{ echo 2; }; f) ))\nls -la", "echo, ls"},
		{"shopt -s extglob\necho @(#a|b)#2; ls -la", "echo, ls"},
		{"echo $(( $(a+\\\n=(\n 1 # don't\n 2\n); echo ${#a[@]}) ))\nls -la", "echo, ls"},
		{"a\\\n=(\n 1 # don't\n 2\n); echo ${#a[@]}\nls -la", "echo, ls"},
		{"echo x\\ a=(#qN); ls -la", "echo, ls"},
		{"echo 1a=(#qN); ls -la", "echo, ls"},
		{"echo $(( $( # x\\\n(echo 1 # don't\n) ) ))\nls -la", "echo, ls"},
		{"shopt -s extglob\necho @( )#2; ls -la", "echo, ls"},
		{"shopt -s extglob\necho ${x#@( )#2}; ls -la", "echo, ls"},
		{"shopt -s extglob\necho $(( $(printf %s @( )#2 | wc -c) ))\nls -la", "echo, ls"},
		{"# a=\\\n(echo subshell_ok)\nls -la", "echo, ls"},
		{"#\\\na=(\n 1 # don't\n 2\n); echo ${#a[@]}\nls -la", "echo, ls"},
		{"cat <<'a=\\'\nhi\na=\\\n(echo subshell_ok)\nls -la", "cat, echo, ls"},
		{"cat <<'x-y\\'\nhi\nx-y\\\na=(\n 1 # don't\n 2\n); echo ${#a[@]}\nls -la", "cat, echo, ls"},
		{"echo $(f\\@( )# don't\n{ echo 2; }; f@)\nls -la", "echo, ls"},
		{"echo $(( $(f\\*()# don't\n{ echo 2; }; f\\*) ))\nls -la", "echo, ls"},
	} {
		if got := shellSteps(tc.command); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.command, got, tc.want)
		}
	}
}

func TestLargeShellStory(t *testing.T) {
	if got := shellSteps("echo " + strings.Repeat("$(", 50000) + "x"); got != "echo" {
		t.Fatal(got)
	}
	if got := shellSteps(strings.Repeat("a=$(b);", 20000) + " echo done"); got != "b, echo" {
		t.Fatal(got)
	}
}

func TestLargeCommandBatchKeepsLatestSteps(t *testing.T) {
	var script strings.Builder
	for i := 0; i < 20000; i++ {
		fmt.Fprintf(&script, "tool%d;", i)
	}
	var batch commandAttempts
	batch.addSteps(script.String())
	batch.addSteps("tool1;tool999;tool1")
	batch.runs = 2
	if got := batch.batchRow().phrase; got != "Ran +19997, tool19999, tool999, tool1 · 2 calls" {
		t.Fatal(got)
	}
}
