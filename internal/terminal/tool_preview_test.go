package terminal

import "testing"

func TestStreamingToolTargets(t *testing.T) {
	for _, tc := range []struct{ name, prefix, want string }{
		{"read_file", `{"path":"src/main.go"`, "Reading main.go"},
		{"grep_files", `{"pat`, ""},
		{"grep_files", `{"pattern":"abc","unrelated":`, "Searching abc"},
		{"toolbox", `{"run":"web_fetch","arguments":{"url":"https://host.test/chapt`, ""},
		{"toolbox", `{"run":"web_fetch","arguments":{"url":"https://host.test/chapter"`, "Fetching chapter · host.test"},
		{"toolbox", `{"arguments":{"url":"https://host.test/x"},"run":"web_fetch"`, "Fetching x · host.test"},
		{"read_file", `{"ignored":{"path":"private"}}`, ""},
		{"exa_search", `{"include_domains":["github.com"],"query":"release notes"`, "Searching GitHub for release notes"},
		{"toolbox", `{"search":"list files"`, "Searching toolbox list files"},
		{"toolbox", `{"open":"skill:0123456789abcdef:6/ste-english","res`, "Opening ste-english"},
		{"toolbox", `{"open":"skill:opaque/location","resource":"references/types.md"}`, "Reading skill resource references/types.md"},
		{"toolbox", `{"run":"write_file","arguments":{"path":"target"`, ""},
		{"toolbox", `{"run":"read_file","arguments":"{\"path\":\"notes.txt\"}"}`, "Reading notes.txt"},
		{"edit_file", `{"path":"target"`, ""},
		{"write_file", `{"path":"target","content":"ignored"`, ""},
	} {
		if got := streamingToolLabel(tc.name, tc.prefix); got != tc.want {
			t.Errorf("%s %s: %q", tc.name, tc.prefix, got)
		}
	}
}
