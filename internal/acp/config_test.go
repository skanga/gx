package acp

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
)

func TestEditorSpeedSettingsFollowModelCapabilities(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "test-only")
	saved, err := session.Open(t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	c := &provider.Client{Model: "openai/first", Protocol: "gateway"}
	v := &active{a: &agent.Agent{Session: saved, Provider: c}, catalogChecked: time.Now(), catalog: []provider.CatalogModel{
		{ID: "openai/first", Capabilities: &provider.Capabilities{Fast: true, Ultrafast: true}},
		{ID: "second", Capabilities: &provider.Capabilities{}},
	}}
	s := server{opts: Options{ProviderNames: []string{"gateway"}, NewProvider: func(string) *provider.Client { return c }}}
	ctx := context.Background()
	set := func(key, value string) {
		t.Helper()
		if failure := s.selectConfig(ctx, v, key, value); failure != nil {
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
	if err := s.selectConfig(ctx, v, "ultrafast", "on"); err == nil {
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
	if err := s.selectConfig(ctx, v, "fast", "true"); err == nil {
		t.Fatal("enabled unsupported speed")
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
	if failure := s.selectConfig(ctx, v, "model", added); failure == nil || failure.Code != -32602 || requests != 0 {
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
	if failure := s.selectConfig(ctx, v, "model", added); failure != nil || client.Model != added || requests != 1 {
		t.Fatalf("selection after refresh: %v, model %s, requests %d", failure, client.Model, requests)
	}
}
