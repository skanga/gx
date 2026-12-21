// Package live contains opt-in checks for user-authorized provider accounts.
package live

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/provider"
)

func TestAuthenticatedToolTurn(t *testing.T) {
	protocol := os.Getenv("GX_LIVE_TEST")
	switch protocol {
	case "":
		t.Skip("set GX_LIVE_TEST to a provider to authorize live model calls")
	case "chat", "codex", "gateway", "google", "grok", "copilot", "anthropic":
	default:
		t.Fatal("GX_LIVE_TEST must be chat, codex, gateway, google, grok, copilot or anthropic")
	}
	if os.Getenv("GX_MODEL") == "" {
		t.Fatal("set GX_MODEL to the model to use for the live test")
	}
	home := os.Getenv("GX_HOME")
	if home == "" {
		dir, err := os.UserConfigDir()
		if err != nil {
			t.Fatal(err)
		}
		home = filepath.Join(dir, "gx")
	}
	client := provider.Client{Protocol: protocol, Model: os.Getenv("GX_MODEL"), AuthPath: filepath.Join(home, "codex-auth.json")}
	if protocol == "chat" {
		client.BaseURL = os.Getenv("GX_BASE_URL")
		client.APIKey = os.Getenv("GX_API_KEY")
		if client.APIKey == "" {
			client.APIKey = os.Getenv("OPENAI_API_KEY")
		}
		if client.APIKey == "" {
			t.Fatal("an authenticated chat check requires GX_API_KEY or OPENAI_API_KEY")
		}
	}
	ultra := os.Getenv("GX_LIVE_ULTRAFAST") == "1"
	usage := os.Getenv("GX_LIVE_USAGE") == "1"
	if ultra && protocol != "gateway" {
		t.Fatal("Ultrafast requires gateway")
	}
	if usage && protocol != "gateway" && protocol != "codex" && protocol != "grok" {
		t.Fatal("usage requires gateway, codex or grok")
	}
	client.UltrafastMode = func() bool { return ultra }
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	tools := []model.Tool{{Name: "check_fixture", Description: "Check the fixture and return its current state.", Parameters: map[string]any{"type": "object", "properties": map[string]any{}, "required": []string{}, "additionalProperties": false}}}
	history := []model.Message{{Role: "user", Content: "Use the check_fixture tool exactly once, then report its result."}}
	reply, err := client.Turn(ctx, history, tools, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(reply.Calls) != 1 || reply.Calls[0].Name != "check_fixture" {
		t.Fatal("provider did not request the fixture tool")
	}
	var args map[string]any
	if err = json.Unmarshal([]byte(reply.Calls[0].Arguments), &args); err != nil || args == nil || len(args) != 0 {
		t.Fatal("invalid fixture arguments")
	}
	history = append(history, reply, model.Message{Role: "tool", ToolCallID: reply.Calls[0].ID, Content: "fixture passed"})
	final, err := client.Turn(ctx, history, tools, nil)
	if err != nil {
		t.Fatal(err)
	}
	if final.Content == "" || len(final.Calls) != 0 {
		t.Fatal("provider did not finish the tool turn")
	}
	if ultra && (!reply.UltrafastServed || !final.UltrafastServed) {
		t.Error("Gateway did not confirm Ultrafast on both responses")
	}
	if usage {
		report := client.Usage(ctx, "today", nil)
		if report.Status != "ready" || report.Fetched == nil || protocol == "codex" && report.Codex == nil || protocol == "grok" && report.Grok == nil {
			t.Errorf("usage unavailable for %s (%s)", protocol, report.Status)
		}
	}
}
