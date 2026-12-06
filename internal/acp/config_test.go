package acp

import (
	"context"
	"testing"
	"time"

	"gx/internal/agent"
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
	set("fast", "true")
	if !saved.FastMode(nil, false) {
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
