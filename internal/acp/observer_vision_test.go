package acp

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

func TestEditorObservesVisionRetry(t *testing.T) {
	root := t.TempDir()
	pixels := []byte("\x89PNG\r\n\x1a\nfixture")
	if err := os.WriteFile(filepath.Join(root, "sample.png"), pixels, 0600); err != nil {
		t.Fatal(err)
	}
	ss, err := session.Open(t.TempDir(), root, false)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	w, err := workspace.Open(root, "")
	if err != nil {
		t.Fatal(err)
	}
	native := false
	client := &provider.Client{Model: "text", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://fixture/v1", ToolChoice: "send", VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "text", Vision: &native}}}}
	mainCalls, visionCalls := 0, 0
	imageData := base64.StdEncoding.EncodeToString(pixels)
	client.HTTP = &http.Client{Transport: compactTransport(func(r *http.Request) (*http.Response, error) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var req struct{ Model string }
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		delta := object{}
		finish := "stop"
		switch req.Model {
		case "eyes":
			visionCalls++
			if !bytes.Contains(raw, []byte(imageData)) {
				t.Error("vision request missing image")
			}
			delta["content"] = "{}"
			if visionCalls == 2 {
				delta["content"] = `{"images":[{"image_id":1,"status":"ok","summary":"label","visible_text":["label"],"details":[]}]}`
			}
		case "text":
			mainCalls++
			if mainCalls == 1 {
				delta["tool_calls"] = []object{{"index": 0, "id": "inspect", "function": object{"name": "vision", "arguments": `{"focus":"read the label","paths":["sample.png"]}`}}}
				finish = "tool_calls"
			} else {
				delta["content"] = "label"
			}
		default:
			t.Errorf("unexpected model %q", req.Model)
		}
		event, _ := json.Marshal(object{"choices": []object{{"index": 0, "delta": delta, "finish_reason": finish}}, "usage": object{"prompt_tokens": 7, "completion_tokens": 3}})
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader("data: " + string(event) + "\n\ndata: [DONE]\n\n"))}, nil
	})}
	var wire bytes.Buffer
	s := server{initialized: true, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{Session: ss, Workspace: w, Provider: client, Mode: "full-access"}}}
	s.active.hooks.Store(&observerHooks{capture: true})
	result, issue := editorTestPrompt(t, &s, &wire, "inspect the sample")
	if issue != nil || result.StopReason != "end_turn" || mainCalls != 2 || visionCalls != 2 {
		t.Fatal(result, issue, mainCalls, visionCalls)
	}
	var phases []string
	for _, line := range bytes.Split(bytes.TrimSpace(wire.Bytes()), []byte("\n")) {
		var frame struct {
			Method string
			Params struct {
				Type      string
				StepIndex int
				Data      struct {
					ModelCallID                              int
					ParentCallID                             *string
					Purpose, ToolChoice, Model, FinishReason string
					Messages                                 []struct{ ImageCount int }
					Usage                                    struct{ InputTokens int }
				}
			}
		}
		if err := json.Unmarshal(line, &frame); err != nil {
			t.Fatal(err)
		}
		e := frame.Params
		if frame.Method != "libfx/hook" {
			continue
		}
		if bytes.Contains(line, []byte(imageData)) {
			t.Fatal("captured image bytes")
		}
		if e.Data.ModelCallID != 2 && e.Data.ModelCallID != 3 {
			continue
		}
		if want := 2 + len(phases)/4; e.Data.ModelCallID != want || e.StepIndex != 1 {
			t.Fatalf("unexpected call or step in %s", line)
		}
		phases = append(phases, e.Type)
		if e.Type == "model.start" && (e.Data.ParentCallID == nil || *e.Data.ParentCallID != "inspect" || e.Data.Purpose != "vision" || e.Data.ToolChoice != "none" || e.Data.Model != "eyes" || len(e.Data.Messages) != 1 || e.Data.Messages[0].ImageCount != 1) {
			t.Fatal(e)
		}
		if e.Type == "model.end" && (e.Data.FinishReason != "stop" || e.Data.Usage.InputTokens != 7) {
			t.Fatal(e)
		}
	}
	want := []string{"model.start", "model.admitted", "model.output_start", "model.end"}
	if !slices.Equal(phases, append(slices.Clone(want), want...)) {
		t.Fatal(phases)
	}
}
