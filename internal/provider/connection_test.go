package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestModConnectionRequest(t *testing.T) {
	ctx := context.Background()
	storage, src := t.TempDir(), t.TempDir()
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(src, filepath.Join(storage, "probe")); err != nil {
		t.Skip(err)
	}
	write(filepath.Join(storage, "settings.json"), `{"experimental":{"mods":true}}`)
	write(filepath.Join(src, "mod.json"), `{"name":"pack","version":"1","providers":{"example":{"protocol":"openai-chat-completions","base_url":"http://127.0.0.1:12345/v1","auth":{"type":"bearer","env":"FIXTURE_KEY"},"headers":{"X-Org":{"env":"FIXTURE_ORG"}},"fetch_models":true,"model_metadata":{"declared":{"supports_vision":false}}}}}`)
	if _, err := profile.InstallMod(ctx, storage, src, func(profile.ModShow) error { return nil }); err != nil {
		t.Fatal(err)
	}
	defs, notes, release, settingsErr := profile.ProviderConnections(storage)
	defer release()
	if settingsErr != nil || len(notes) != 0 || len(defs) != 1 {
		t.Fatal(settingsErr, notes, defs)
	}
	t.Setenv("FIXTURE_KEY", "configured-token")
	t.Setenv("FIXTURE_ORG", "configured-org")
	t.Setenv("OPENAI_API_KEY", "unrelated-token")
	httpClient := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "127.0.0.1:12345" || r.Header.Get("Authorization") != "Bearer configured-token" || r.Header.Get("X-Org") != "configured-org" {
			t.Error("incorrect configured endpoint or authentication")
		}
		switch r.URL.Path {
		case "/v1/models":
			fmt.Fprint(w, `{"data":[{"id":"remote"},{"id":"declared"}]}`)
		case "/v1/chat/completions":
			body, _ := io.ReadAll(r.Body)
			if !strings.Contains(string(body), `"model":"declared"`) {
				t.Error("model missing")
			}
			fmt.Fprint(w, events(`{"choices":[{"delta":{"content":"fixture reply"}}]}`, chatStop))
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
	}))
	client := Client{Protocol: defs[0].Name, Connection: &defs[0], Model: "declared", HTTP: httpClient}
	rows, err := client.Models(ctx)
	if err != nil || len(rows) != 2 || rows[0].ID != "declared" || rows[1].ID != "remote" {
		t.Fatal(rows, err)
	}
	turn, err := client.Turn(ctx, []model.Message{{Role: "user", Content: "hi"}}, nil, nil)
	if err != nil || turn.Content != "fixture reply" {
		t.Fatal(turn, err)
	}
}

func TestConfiguredHelperCacheAndRejection(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip(err)
	}
	dir := t.TempDir()
	c := Client{Connection: &profile.ModProvider{WorkingDir: dir, Command: []string{sh, "-c", `echo ran >> count; printf '{"token":"test","headers":{"X-Helper":"ok"}}'`}}}
	var lease *helperCredential
	request := func() {
		t.Helper()
		req, _ := http.NewRequest("GET", "http://localhost", nil)
		var err error
		if lease, err = c.connectionHeaders(req); err != nil || req.Header.Get("Authorization") != "Bearer test" || req.Header.Get("X-Helper") != "ok" {
			t.Fatal(err)
		}
	}
	request()
	request()
	first := lease
	c.rejectHelper(first)
	request()
	c.rejectHelper(first)
	request()
	n, err := os.ReadFile(filepath.Join(dir, "count"))
	if err != nil || string(n) != "ran\nran\n" {
		t.Fatal(string(n), err)
	}
}

func TestConfiguredResponses(t *testing.T) {
	c := Client{Protocol: "local", Model: "responses-model", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-responses", BaseURL: "http://localhost/v1"}}
	var requests []string
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/responses" || r.Header.Get("OpenAI-Beta") != "" || r.Header.Get("Authorization") != "" {
			t.Error("unexpected subscription headers or URL")
		}
		data, _ := io.ReadAll(r.Body)
		requests = append(requests, string(data))
		if !strings.Contains(string(data), `"role":"system"`) || strings.Contains(string(data), "verbosity") {
			t.Error("wrong Responses instructions")
		}
		fmt.Fprint(w, events(`{"type":"response.completed","response":{"output":[{"type":"reasoning","encrypted_content":"private-replay","summary":[]},{"type":"message","content":[{"type":"output_text","text":"configured response"}]}]}}`))
	}))
	turn, err := c.Turn(context.Background(), []model.Message{{Role: "system", Content: "instructions"}, {Role: "user", Content: "hello"}}, nil, nil)
	if err != nil || turn.Content != "configured response" {
		t.Fatal(turn, err)
	}
	history := []model.Message{{Role: "system", Content: "instructions"}, turn, {Role: "user", Content: "again"}}
	if _, err := c.Turn(context.Background(), history, nil, nil); err != nil {
		t.Fatal(err)
	}
	c.Protocol = "other"
	c.Connection.Name = "other"
	if _, err := c.Turn(context.Background(), history, nil, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(requests[1], "private-replay") || strings.Contains(requests[2], "private-replay") {
		t.Fatal("replayed opaque reasoning outside its configured connection", requests)
	}
}

func TestConfiguredModelRequestFields(t *testing.T) {
	for _, protocol := range []string{"openai-chat-completions", "openai-responses"} {
		t.Run(protocol, func(t *testing.T) {
			settings := t.TempDir()
			field := ""
			limitKey := "max_output_tokens"
			if protocol == "openai-chat-completions" {
				field = `"output_limit_field":"max_completion_tokens",`
				limitKey = "max_completion_tokens"
			}
			data := `{"providers":{"custom":{"base_url":"http://localhost/v1","protocol":"` + protocol + `","auth":{"type":"none"},"model_defaults":{"context_window":8192,"max_output_tokens":256,` + field + `"request":{"unused":1}},"model_metadata":{"example":{"request":{"temperature":0.2,"seed":9007199254740993},"reasoning_efforts":{"deep":{"temperature":0.7,"reasoning":{"effort":"high"}}}}}}}}`
			if err := os.WriteFile(filepath.Join(settings, "settings.json"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
			defs, notes, release, settingsErr := profile.ProviderConnections(settings)
			defer release()
			if settingsErr != nil || len(defs) != 1 || len(notes) != 0 {
				t.Fatal(settingsErr, notes)
			}
			c := Client{Protocol: "custom", Connection: &defs[0], Model: "example", ReasoningEffort: func() string { return "deep" }}
			c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					t.Error(err)
					return
				}
				if string(body["temperature"]) != "0.7" || string(body["reasoning"]) != `{"effort":"high"}` || string(body[limitKey]) != "256" || body["unused"] != nil || body["reasoning_effort"] != nil || string(body["seed"]) != "9007199254740993" {
					t.Error("unexpected request fields", body)
				}
				if protocol == "openai-responses" {
					if string(body["include"]) != `["reasoning.encrypted_content"]` {
						t.Error("missing reasoning include")
					}
					fmt.Fprint(w, events(responseEnd))
				} else {
					fmt.Fprint(w, events(chatStop))
				}
			}))
			if _, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "hello"}}, nil, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestSessionBindingUsesCredentialSource(t *testing.T) {
	d := &profile.ModProvider{Protocol: "openai-chat-completions", BaseURL: "https://origin.invalid", Sends: []profile.ModSend{{Header: "Authorization", Env: "GX_TOKEN"}}}
	c := &Client{Protocol: "local", Connection: d}
	saved := c.SessionConnectionID()
	t.Setenv("GX_TOKEN", "rotated-value")
	d.Sends = append(d.Sends, profile.ModSend{Header: "X-Org", Env: "GX_ORG"})
	d.Models = []profile.ConnectionModel{{ID: "new"}}
	if c.SessionConnectionID() != saved {
		t.Fatal("changed binding for metadata, token rotation or extra header")
	}
	d.Sends[0].Env = "GX_OTHER"
	if c.SessionConnectionID() == saved {
		t.Fatal("bearer source was not bound")
	}
	d.Command = []string{"helper", "argument"}
	withCommand := c.SessionConnectionID()
	d.Command = []string{"helper argument"}
	if c.SessionConnectionID() == withCommand {
		t.Fatal("helper argument boundaries were lost")
	}
	withCommand = c.SessionConnectionID()
	d.WorkingDir = "/other"
	if c.SessionConnectionID() == withCommand {
		t.Fatal("helper directory was not bound")
	}
	if restored, err := RestoreSessionClient(c.ConnectionID(), c, nil, nil); err != nil || restored != c {
		t.Fatal("could not load legacy endpoint binding", err)
	}
}

// Recorded from the local fx binary's saved prefs for the three auth forms.
func TestFxConfiguredConnectionBindings(t *testing.T) {
	for _, tc := range []struct {
		auth    string
		env     string
		command []string
		digest  string
	}{
		{"none", "", nil, "dacb2dc8f3f17863c3b8ca14bac6447f4c9391339ce7eba9bf767462a81e9246"},
		{"bearer", "FIXTURE_TOKEN", nil, "66054926c74df843b5e5015788410c30d9fe4f3f5a7fe9aaf03c4ce0fb5cd777"},
		{"command", "", []string{"false", "two words"}, "992bb5bbca658345bc0e450e5254cd46ee19cde75578aa71b9e4104583c57054"},
	} {
		t.Run(tc.auth, func(t *testing.T) {
			d := profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://127.0.0.1:1/v1", Command: tc.command}
			if tc.env != "" {
				d.Sends = []profile.ModSend{{Header: "Authorization", Env: tc.env}}
			}
			c := Client{Protocol: "local", Connection: &d}
			saved := "local:fx-v1:" + tc.digest
			if got := c.fxSessionConnectionID(); got != saved {
				t.Fatalf("binding %s, want %s", got, saved)
			}
			d.Models = []profile.ConnectionModel{{ID: "a-new-model"}}
			if _, err := RestoreSessionClient(saved, &c, nil, nil); err != nil {
				t.Fatal(err)
			}
			d.WorkingDir = "/a/different/mod"
			if _, err := RestoreSessionClient(saved, &c, nil, nil); err != ErrConnectionChanged {
				t.Fatalf("changed directory: %v", err)
			}
		})
	}
}

func TestImportedFXReplayChecksActiveConnectionEveryRequest(t *testing.T) {
	d := profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "https://original.invalid/v1", Command: []string{"auth", "--token"}, WorkingDir: "/original"}
	c := Client{Protocol: "local", Connection: &d}
	saved := c.fxSessionConnectionID()
	msg := model.Message{Role: "assistant", Content: "read it", Calls: []model.Call{{ID: "read:0", Name: "read_file", Arguments: "{}"}}, Chat: &model.ChatReplay{Binding: saved, Model: "m", Parts: `{"reasoning_details":[{"signature":"signed"}],"_tool_call_ids":["read:0"]}`, CallIDs: []string{"read:0"}}}
	history := []model.Message{{Role: "user", Content: "begin"}, msg, {Role: "tool", ToolCallID: "read:0", Content: "done"}}
	for _, tc := range []struct {
		change string
		want   bool
	}{{"original", true}, {"url", false}, {"command", false}, {"directory", false}, {"name", false}, {"original", true}} {
		active := d
		switch tc.change {
		case "url":
			active.BaseURL += "2"
		case "command":
			active.Command = []string{"auth --token"}
		case "directory":
			active.WorkingDir += "/new"
		case "name":
			active.Name = "alias"
		}
		c.Connection = &active
		body, err := c.buildRequest("m", "", "", history, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		wire, _ := json.Marshal(body)
		if strings.Contains(string(wire), `"signature":"signed"`) != tc.want || strings.Contains(string(wire), `"_tool_call_ids"`) || (strings.Count(string(wire), `"read:0"`) == 2) != tc.want || history[1].Chat.Binding != saved {
			t.Fatalf("%s: %s", tc.change, wire)
		}
	}
}
