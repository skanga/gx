package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
)

func TestEditorSpeedSettingsFollowModelCapabilities(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "test-only")
	storage, repo := t.TempDir(), t.TempDir()
	saved, err := session.Open(storage, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	c := &provider.Client{Model: "openai/first", Protocol: "gateway"}
	v := &active{a: &agent.Agent{Session: saved, Provider: c}, catalogChecked: time.Now(), catalog: []provider.CatalogModel{
		{ID: "openai/first", Capabilities: &provider.Capabilities{Fast: true, Ultrafast: true}},
		{ID: "fast-only", Capabilities: &provider.Capabilities{Fast: true}},
		{ID: "second", Capabilities: &provider.Capabilities{}},
	}}
	s := server{opts: Options{ProviderNames: []string{"gateway"}, NewProvider: func(string) *provider.Client { return c }}}
	ctx := context.Background()
	set := func(key, value string) {
		t.Helper()
		if _, failure := s.selectConfig(ctx, v, key, value); failure != nil {
			t.Fatal(failure)
		}
	}
	enabled := true
	v.a.EditorUltrafastOverride.Store(&enabled)
	_, choices := s.configOptions(ctx, v)
	found := false
	for _, choice := range choices {
		if choice["id"] == "ultrafast" {
			found = choice["currentValue"] == "true"
		}
	}
	if !found || saved.UltrafastMode(nil) {
		t.Fatal("launch override missing from editor or persisted to session")
	}
	set("fast", "true")
	if !saved.FastMode(nil, false) || v.a.EditorUltrafastMode() {
		t.Fatal("fast selection lost")
	}
	set("ultrafast", "true")
	if saved.FastMode(nil, false) || !saved.UltrafastMode(nil) {
		t.Fatal("speed modes overlap")
	}
	if _, err := s.selectConfig(ctx, v, "ultrafast", "on"); err == nil {
		t.Fatal("accepted invalid bool")
	}
	set("model", "second")
	if saved.UltrafastMode(nil) {
		t.Fatal("unsupported speed carried to next model")
	}
	_, options := s.configOptions(ctx, v)
	for _, option := range options {
		if option["id"] == "ultrafast" || option["id"] == "fast" {
			t.Fatal(option)
		}
	}
	if _, err := s.selectConfig(ctx, v, "fast", "true"); err == nil {
		t.Fatal("enabled unsupported speed")
	}

	reopen := func() {
		t.Helper()
		id := saved.ID()
		if err := saved.Close(); err != nil {
			t.Fatal(err)
		}
		resumed, err := session.OpenID(storage, repo, id)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { resumed.Close() })
		saved = resumed
		v.a.Session = resumed
		v.a.EditorUltrafastOverride.Store(nil)
	}
	if err := saved.Append(model.Message{Role: "user", Content: "Save speed preferences."}); err != nil {
		t.Fatal(err)
	}

	// A launch override can hide a saved choice until the next resume.
	set("model", "openai/first")
	set("ultrafast", "true")
	disabled := false
	v.a.EditorUltrafastOverride.Store(&disabled)
	set("model", "fast-only")
	reopen()
	if v.a.EditorUltrafastMode() {
		t.Fatal("unsupported Ultrafast survived the model switch under --no-ultrafast")
	}
	set("fast", "true")
	reopen()
	if !editorFastMode(v, c) {
		t.Fatal("Fast lost on resume")
	}
	set("model", "openai/first")
	if !editorFastMode(v, c) {
		t.Fatal("Fast lost on a compatible model")
	}
	v.a.EditorUltrafastOverride.Store(&enabled)
	_, choices = s.configOptions(ctx, v)
	for _, option := range choices {
		if option["id"] == "fast" && option["currentValue"] != "false" {
			t.Fatal("editor shows Fast and Ultrafast together", choices)
		}
	}
	set("model", "second")
	set("model", "openai/first")
	if editorFastMode(v, c) || v.a.EditorUltrafastMode() {
		t.Fatal("switching back restored an unsupported speed")
	}
}

func TestEditorModeDescriptions(t *testing.T) {
	modes, config := modeOptions("full-access")
	picker := config[0]
	if picker["description"] != "Controls how the agent requests permission" || picker["currentValue"] != modes["currentModeId"] {
		t.Fatal(picker)
	}
	for i, choice := range picker["options"].([]object) {
		mode := modes["availableModes"].([]profile.ModeChoice)[i]
		want := []string{"auto", "ask", "yolo"}[i]
		if mode.Description == "" || mode.Description != choice["description"] || choice["_meta"].(object)["fx"].(object)["permissionMode"] != want {
			t.Fatalf("inconsistent mode choice %v and %v", choice, mode)
		}
	}
}

func TestEditorSelectsNewlyListedSubscriptionModel(t *testing.T) {
	const added = "newly-listed"
	storage := t.TempDir()
	saved, err := session.Open(storage, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	requests := 0
	client := &provider.Client{Protocol: "codex", APIKey: "fixture", Model: "gpt-5.6-luna", HTTP: &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
		requests++
		rows := `{"models":[{"slug":"gpt-5.6-luna","supported_in_api":true,"visibility":"list"},{"slug":"newly-listed","supported_in_api":true,"visibility":"list"}]}`
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(rows))}, nil
	})}}
	v := &active{a: &agent.Agent{Session: saved, Provider: client}, catalog: []provider.CatalogModel{{ID: client.Model}}, catalogChecked: time.Now()}
	s := server{opts: Options{Storage: storage, NewProvider: func(string) *provider.Client { return client }}}
	ctx := context.Background()
	if _, failure := s.selectConfig(ctx, v, "model", added); failure == nil || failure.Code != -32602 || requests != 0 {
		t.Fatalf("unexpected selection before refresh: %v, requests %d", failure, requests)
	}
	v.catalogChecked = time.Now().Add(-time.Minute)
	_, options := s.configOptions(ctx, v)
	var listed bool
	for _, o := range options {
		if o["id"] == "model" {
			for _, row := range o["options"].([]object) {
				if row["value"] == added {
					listed = true
				}
			}
		}
	}
	if !listed {
		t.Fatal("refreshed model absent from editor options")
	}
	if _, failure := s.selectConfig(ctx, v, "model", added); failure != nil || client.Model != added || requests != 1 {
		t.Fatalf("selection after refresh: %v, model %s, requests %d", failure, client.Model, requests)
	}
}

func TestSpeedRejectionWire(t *testing.T) {
	saved, err := session.Open(t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	c := &provider.Client{Model: "plain", Protocol: "gateway"}
	v := &active{a: &agent.Agent{Session: saved, Provider: c}, catalogChecked: time.Now()}
	var wire bytes.Buffer
	s := server{active: v, initialized: true, out: json.NewEncoder(&wire)}
	for key, label := range map[string]string{"fast": "Fast", "ultrafast": "Ultrafast"} {
		for _, value := range []string{"true", "on"} {
			args, _ := json.Marshal(object{"sessionId": saved.ID(), "configId": key, "value": value})
			result, issue := s.dispatch(context.Background(), packet{Method: "session/set_config_option", Params: args})
			if err := s.reply(json.RawMessage("7"), result, issue); err != nil {
				t.Fatal(err)
			}
			var response struct {
				Error struct {
					Code    int
					Message string
					Data    *provider.ModelOptionError
				}
			}
			if err := json.NewDecoder(&wire).Decode(&response); err != nil {
				t.Fatal(err)
			}
			e := response.Error
			if e.Code != -32602 {
				t.Fatal(e)
			}
			if value == "on" {
				if e.Message != label+" mode must be true or false" || e.Data != nil {
					t.Fatal(e)
				}
			} else if e.Message != label+` mode is not available for model "plain"` || e.Data == nil || e.Data.Code != "LIBFX_MODEL_UNSUPPORTED_"+strings.ToUpper(key) || e.Data.Capability != key || e.Data.Model != c.Model {
				t.Fatal(e, e.Data)
			}
		}
	}
	if saved.FastMode(nil, false) || saved.UltrafastMode(nil) {
		t.Fatal("rejected speed was saved")
	}
}

func TestProviderSelectionPreservesRouteOnFailure(t *testing.T) {
	storage := t.TempDir()
	t.Setenv("GX_HOME", storage)
	t.Setenv("HOME", storage)
	saved, err := session.Open(storage, t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	current := &provider.Client{Protocol: "gateway", Model: "original"}
	if err := saved.SetModel(current.SessionConnectionID(), current.Model); err != nil {
		t.Fatal(err)
	}
	v := &active{a: &agent.Agent{Session: saved, Provider: current, Mode: "ask"}, catalog: []provider.CatalogModel{{ID: "original"}}}
	var constructed []string
	s := server{opts: Options{Storage: storage, ProviderNames: []string{"gateway", "codex", "grok", "Team"}, NewProvider: func(id string) *provider.Client {
		constructed = append(constructed, id)
		return &provider.Client{Protocol: id, AuthPath: storage + "/absent.json"}
	}}}
	for _, tc := range []struct {
		name    string
		code    int
		message string
	}{
		{"Gateway", 0, ""},
		{"a b", -32602, "Invalid provider"},
		{"", -32602, "Invalid provider"},
		{"team", -32602, "Unknown or changed configured provider"},
		{"google", -32602, "Unknown or changed configured provider"},
		{"CODEX", -32600, "gx needs a Codex subscription login for this model. Run gx login codex."},
		{"Grok", -32600, "gx needs a Grok subscription login for this model. Run gx login grok."},
	} {
		issue := s.selectRoute(context.Background(), v, "provider", tc.name)
		if tc.code == 0 && issue != nil || tc.code != 0 && (issue == nil || issue.Code != tc.code || issue.Message != tc.message) {
			t.Fatalf("%q: %+v", tc.name, issue)
		}
		if v.a.Provider != current || current.Model != "original" || saved.SavedModel(current.SessionConnectionID()) != "original" || v.a.PermissionMode() != "ask" || len(v.catalog) != 1 || v.catalog[0].ID != "original" {
			t.Fatalf("%q changed the active route", tc.name)
		}
	}
	if strings.Join(constructed, ",") != "codex,grok" {
		t.Fatal(constructed)
	}
}

func TestCatalogRefreshFailureRetainsOnlySameAccess(t *testing.T) {
	saved, err := session.Open(t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	calls := 0
	transport := compactTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls > 1 {
			return &http.Response{StatusCode: 403, Header: make(http.Header), Body: io.NopCloser(strings.NewReader("{}"))}, nil
		}
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"openai/private"}]}`))}, nil
	})
	client := &provider.Client{Protocol: "gateway", HostCredentials: true, APIKey: "first", HTTP: &http.Client{Transport: transport}}
	v := &active{a: &agent.Agent{Session: saved, Provider: client}}
	s := server{}
	ctx := context.Background()
	s.refreshCatalog(ctx, v, client)
	if len(v.catalog) != 1 {
		t.Fatal(v.catalog)
	}
	v.catalogChecked = time.Now().Add(-time.Minute)
	s.refreshCatalog(ctx, v, client)
	if len(v.catalog) != 1 || calls != 2 {
		t.Fatal(v.catalog, calls)
	}
	client.APIKey = "second"
	s.refreshCatalog(ctx, v, client)
	if len(v.catalog) != 0 || calls != 3 {
		t.Fatal(v.catalog, calls)
	}
}
