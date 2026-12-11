package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"testing"

	"gx/internal/model"
	"gx/internal/netdiag"
	"slices"
)

func TestModelNetworkTrace(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			for _, outcome := range []string{"success", "cancel", "refused", "broken-tool-stream", "arguments-only"} {
				t.Run(outcome, func(t *testing.T) {
					ctx, cancel := context.WithCancel(netdiag.WithPosition(context.Background(), 10, 2, true))
					defer cancel()
					var phases []string
					ctx = model.WithModelEvents(ctx, model.ModelEvents{
						Admitted:      func() { phases = append(phases, "admitted") },
						OutputStarted: func() { phases = append(phases, "output") },
					})
					delta := `{"id":"gen-001","choices":[{"delta":{"content":"hello"}}]}`
					end := events(`{"id":"gen-001","choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":12,"completion_tokens":2,"prompt_tokens_details":{"cached_tokens":0}}}`, "[DONE]")
					tool := `{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"one","type":"function","function":{"name":"read"}}]}}]}`
					if protocol == "codex" {
						delta = `{"type":"response.output_text.delta","delta":"hello"}`
						end = events(`{"type":"response.completed","response":{"id":"gen-001","status":"completed","usage":{"input_tokens":12,"output_tokens":2,"input_tokens_details":{"cached_tokens":0}}}}`)
						tool = responseStart
					}
					wire := events(delta) + end
					if outcome == "arguments-only" {
						args := `{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{}"}}]}}]}`
						if protocol == "codex" {
							args = `{"type":"response.function_call_arguments.delta","output_index":0,"delta":"{}"}`
						}
						wire = events(args)
					}
					if outcome == "broken-tool-stream" {
						wire = events(tool)
					}
					client := Client{Model: "fixture-model", Protocol: protocol, APIKey: "secret", BaseURL: "http://fixture"}
					client.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if outcome == "refused" {
							w.WriteHeader(403)
							io.WriteString(w, "private error")
							return
						}
						if outcome == "cancel" {
							io.WriteString(w, events(delta))
							w.(http.Flusher).Flush()
							<-r.Context().Done()
							return
						}
						io.WriteString(w, wire)
					}))
					before := netdiag.Process.Snapshot().Totals
					_, err := client.Turn(ctx, nil, nil, func(text string) {
						if outcome == "cancel" && text != "" {
							cancel()
						}
					})
					expected := []string{"admitted", "output"}
					if outcome == "refused" || outcome == "arguments-only" {
						expected = expected[:1]
					}
					if !slices.Equal(phases, expected) {
						t.Fatalf("model phases %v, want %v", phases, expected)
					}
					snap := netdiag.Process.Snapshot()
					after, rows := snap.Totals, snap.Recent
					row := rows[len(rows)-1]
					if after.Calls != before.Calls+1 || row.Kind != "gateway" || row.Model != client.Model || row.Provider != protocol || row.Source != "subagent" {
						t.Fatalf("attempt: %+v", row)
					}
					switch outcome {
					case "success":
						if err != nil || row.Failed() || row.ResponseBytes != len("hello") || row.StopReason != "stop" || row.GenerationID != "gen-001" || row.InputTokens != 12 || row.OutputTokens != 2 || row.CacheRead == nil || *row.CacheRead != 0 {
							t.Fatalf("%+v, %v", row, err)
						}
					case "arguments-only":
						if err == nil || row.FirstOutputMS != nil {
							t.Fatalf("%+v, %v", row, err)
						}
						return
					case "refused":
						if err == nil || row.Status != 403 || row.Error != "forbidden" || row.FirstOutputMS != nil {
							t.Fatalf("%+v, %v", row, err)
						}
						return
					case "cancel":
						if !errors.Is(err, context.Canceled) || row.Error != "Canceled" {
							t.Fatalf("%+v, %v", row, err)
						}
					case "broken-tool-stream":
						if err == nil || !row.Failed() {
							t.Fatalf("%+v, %v", row, err)
						}
					}
					if row.Status != 200 || row.FirstOutputMS == nil || *row.FirstOutputMS > row.DurationMS {
						t.Fatalf("stream: %+v", row)
					}
				})
			}
		})
	}
}

func TestModelAdmissionRequiresValidRequest(t *testing.T) {
	ctx := model.WithModelEvents(context.Background(), model.ModelEvents{
		Admitted:      func() { t.Error("invalid request admitted") },
		OutputStarted: func() { t.Error("invalid request produced output") },
	})
	c := Client{Protocol: "chat", BaseURL: "://invalid", Model: "fixture", APIKey: "fixture"}
	if _, err := c.Turn(ctx, nil, nil, nil); err == nil {
		t.Fatal("expected invalid URL")
	}
}
