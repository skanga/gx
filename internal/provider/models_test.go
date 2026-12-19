package provider

import (
	"gx/internal/model"

	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestModelsRejectsMalformedCatalogs(t *testing.T) {
	for _, tc := range []struct{ protocol, body string }{
		{"codex", `{"models":[{"slug":"some-model","visibility":"list","supported_in_api":true}]}`},
		{"codex", `{"models":[{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true,"supported_reasoning_levels":[{"effort":"bad value"}]}]}`},
		{"chat", `{"models":[]}`},
		{"chat", `{"data":[{"id":"bad\u001bname"}]}`},
		{"chat", strings.Repeat(" ", 4<<20+1)},
	} {
		c := Client{Protocol: tc.protocol, BaseURL: "http://fixture", APIKey: "fixture", HTTP: localServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { io.WriteString(w, tc.body) }))}
		if _, err := c.Models(context.Background()); err == nil {
			t.Fatalf("accepted invalid %s catalog", tc.protocol)
		}
	}
}

func TestModelCatalogProtectsCodexLogin(t *testing.T) {
	c := Client{Protocol: "codex", BaseURL: "https://example.invalid", AuthPath: "missing"}
	if _, err := c.Models(context.Background()); err == nil || !strings.Contains(err.Error(), "Codex endpoint") {
		t.Fatal(err)
	}
}

func TestCatalogFailureUsesDefaultAndRetries(t *testing.T) {
	var lookups int
	c := Client{Protocol: "codex", BaseURL: "http://fixture", APIKey: "fixture", Model: "gpt-5.6-luna",
		ReasoningEffort: func() string { return "high" },
		HTTP: localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/models" {
				lookups++
				if lookups == 1 {
					http.Error(w, "try again", http.StatusServiceUnavailable)
					return
				}
				io.WriteString(w, `{"models":[{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true,"supported_reasoning_levels":[{"effort":"low"}]}]}`)
				return
			}
			var body struct{ Reasoning *struct{ Effort string } }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
			}
			if lookups == 1 && body.Reasoning != nil || lookups == 2 && (body.Reasoning == nil || body.Reasoning.Effort != "low") {
				t.Errorf("unexpected reasoning after %d catalog lookups: %+v", lookups, body)
			}
			io.WriteString(w, events(`{"type":"response.completed","response":{"status":"completed","output":[]}}`))
		})),
	}
	for range 3 {
		if _, err := c.Turn(context.Background(), nil, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	if lookups != 2 {
		t.Fatalf("got %d catalog requests, want 2", lookups)
	}
}

func TestCatalogWindowDrivesCompaction(t *testing.T) {
	// The same prompts fit the large window, but exceed the smaller model's
	// usable capacity once its advertised output allowance is reserved.
	for _, protocol := range []string{"codex", "chat"} {
		c := Client{Protocol: protocol, BaseURL: "http://fixture", APIKey: "fixture", HTTP: localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if protocol == "chat" {
				io.WriteString(w, `{"data":[{"id":"small","context_window":10000,"max_output_tokens":9500},{"id":"large","context_length":10000}]}`)
				return
			}
			io.WriteString(w, `{"models":[{"slug":"small","supported_in_api":true,"visibility":"list","context_window":10000,"max_output_tokens":9500},{"slug":"large","supported_in_api":true,"visibility":"list","context_window":10000},{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}]}`)
		}))}
		history := []model.Message{{Role: "user", Content: strings.Repeat("work ", 800)}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "next"}}
		for _, tc := range []struct {
			name string
			want int
		}{{"small", 1}, {"large", 0}, {"unknown", 0}} {
			c.Model = tc.name
			got, err := c.CompactionRetention(context.Background(), history, nil, 80)
			if err != nil || got != tc.want {
				t.Fatalf("%s %s retention = %d, %v", protocol, c.Model, got, err)
			}
		}
	}
}

func TestRebuiltRequestCapacity(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			calls := 0
			c := Client{Protocol: protocol, Model: "fixture", BaseURL: "http://fixture", APIKey: "fixture", HTTP: localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls++
				if protocol == "chat" {
					io.WriteString(w, events(chatStop, "[DONE]"))
				} else {
					io.WriteString(w, events(`{"type":"response.completed","response":{"status":"completed","output":[]}}`))
				}
			}))}
			h := []model.Message{{Role: "user", Content: "retain this request", Images: []model.Image{{MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}}}
			tools := []model.Tool{{Name: "large_schema", Description: strings.Repeat("definition ", 100)}}
			// The envelope includes tool definitions and image framing. Encoded
			// pixels use transport bytes and do not enter the text estimate.
			text := h[0].Clone()
			text.Images[0].Base64 = ""
			request, err := c.requestBody(c.Model, c.endpointHash(), []model.Message{text}, tools)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			tokens := uint32(estimateTokens(body))
			const reserve = 80
			native := true
			for _, tc := range []struct {
				window uint32
				send   bool
			}{
				{tokens + reserve - 1, false}, {tokens + reserve, true}, {tokens + reserve + 1, true}, {0, true},
			} {
				c.capabilityCatalog.Store(&capabilityCatalog{connection: c.ConnectionID(), models: map[string]Capabilities{"fixture": {ContextWindow: tc.window, MaxOutputTokens: reserve, ImageInput: &native}}})
				before := calls
				_, err := c.TurnAfterCompaction(context.Background(), h, tools, nil)
				if tc.send {
					if err != nil || calls != before+1 {
						t.Fatalf("window %d: calls=%d err=%v", tc.window, calls-before, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), "compacted request exceeds") || calls != before {
					t.Fatalf("window %d: calls=%d err=%v", tc.window, calls-before, err)
				}
			}
		})
	}
}

func TestCodexCatalogUsesVisibleModelMetadata(t *testing.T) {
	const reviewer = `{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}`
	const hidden = `{"visibility":"hide","supported_in_api":true,"context_window":"private","input_modalities":false}`
	const unsupported = `{"visibility":"list","supported_in_api":false,"slug":42}`
	const visible = `{"slug":"visible","visibility":"list","supported_in_api":true,"input_modalities":["text","image"],"supported_reasoning_levels":[{"effort":"low"},{"effort":"high"}],"additional_speed_tiers":["fast"],"context_window":272000}`
	rows, err := codexModels([]byte(`{"models":[` + strings.Join([]string{hidden, reviewer, unsupported, visible}, ",") + `]}`))
	if err != nil || len(rows) != 2 {
		t.Fatalf("visible catalog rows %v, error %v", rows, err)
	}
	if rows[0].ID != codexReviewer || rows[0].ImageInput == nil || *rows[0].ImageInput {
		t.Fatalf("model without image modality: %+v", rows[0])
	}
	row := rows[1]
	if row.ID != "visible" || row.ImageInput == nil || !*row.ImageInput || !row.Fast || row.ContextWindow != 272000 || strings.Join(row.Efforts, " ") != "low high" {
		t.Fatalf("visible model lost its capabilities: %+v", row.Capabilities)
	}
	for _, field := range []string{
		`"input_modalities":[` + strings.Repeat(`"text",`, 32) + `"image"]`,
		`"input_modalities":null`, `"input_modalities":[null]`,
		`"additional_speed_tiers":null`, `"supported_reasoning_levels":null`,
	} {
		body := `{"models":[` + strings.TrimSuffix(reviewer, "}") + "," + field + `}]}`
		if _, err := codexModels([]byte(body)); err == nil {
			t.Errorf("accepted invalid metadata %s", field)
		}
	}
}
