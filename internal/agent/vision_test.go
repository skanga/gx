package agent

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
)

type visionTransport func(*http.Request) (*http.Response, error)

func (f visionTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func chatReply(content string, call *model.Call) *http.Response {
	delta := map[string]any{"content": content}
	finish := "stop"
	if call != nil {
		delta["tool_calls"] = []any{map[string]any{"index": 0, "id": call.ID, "function": map[string]any{"name": call.Name, "arguments": call.Arguments}}}
		finish = "tool_calls"
	}
	data, _ := json.Marshal(map[string]any{"usage": map[string]int{"prompt_tokens": 7, "completion_tokens": 3}, "choices": []any{map[string]any{"index": 0, "delta": delta, "finish_reason": finish}}})
	return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(fmt.Sprintf("data: %s\n\ndata: [DONE]\n\n", data)))}
}

func TestConfiguredVisionFromAgent(t *testing.T) {
	for _, source := range []string{"attachments", "path", "replaced path", "attachment outage", "path outage"} {
		t.Run(source, func(t *testing.T) {
			a, _ := newTestAgent(t, "ask")
			img := model.Image{MediaType: "image/png", Name: "sample.png", Base64: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\noriginal"))}
			var images []model.Image
			args := `{"focus":"visible text","paths":["sample.png"]}`
			file := filepath.Join(a.Workspace.Root, "sample.png")
			if source == "attachments" || source == "attachment outage" {
				images = []model.Image{img, img}
				args = `{"focus":"visible text","image_ids":[2,1]}`
			} else {
				data, _ := base64.StdEncoding.DecodeString(img.Base64)
				if err := os.WriteFile(file, data, 0600); err != nil {
					t.Fatal(err)
				}
				a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
					if !strings.Contains(p.Text, file) {
						t.Fatal(p.Text)
					}
					if source == "replaced path" {
						if err := os.Rename(file, file+".old"); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(file, data, 0600); err != nil {
							t.Fatal(err)
						}
					}
					return "yes", nil
				}
			}
			native := false
			c := &provider.Client{Model: "text", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1", ToolChoice: "send", VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "text", Vision: &native}}}}
			main, vision := 0, 0
			outage := strings.HasSuffix(source, "outage")
			var notices []string
			a.Notice = func(text string) { notices = append(notices, text) }
			c.HTTP = &http.Client{Transport: visionTransport(func(r *http.Request) (*http.Response, error) {
				b, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				var req struct {
					Model  string
					Tools  []json.RawMessage
					Choice string `json:"tool_choice"`
				}
				if err = json.Unmarshal(b, &req); err != nil {
					return nil, err
				}
				raw := string(b)
				if req.Model == "eyes" {
					vision++
					if !strings.Contains(raw, img.Base64) || !strings.Contains(raw, "fx_vision_evidence") || strings.Contains(raw, file) || strings.Contains(raw, "sample.png") {
						t.Fatalf("wrong vision request: %s", raw)
					}
					if outage {
						return &http.Response{StatusCode: 502, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
					}
					if vision == 1 {
						return chatReply(`{"images":[{"image_id":99,"status":"failed","error":"vision_unavailable"}]}`, nil), nil
					}
					return chatReply(`{"images":[{"image_id":1,"status":"ok","summary":"hello","details":[],"visible_text":["hello"]}]}`, nil), nil
				}
				main++
				if strings.Contains(raw, img.Base64) {
					t.Fatal("image reached text-only model")
				}
				if source == "attachments" && main == 1 {
					return chatReply("", &model.Call{ID: "bad", Name: "vision", Arguments: `{"focus":"compare","image_ids":[1,1]}`}), nil
				}
				if main == 1 || source == "attachments" && main == 2 {
					if source == "attachments" && (!strings.Contains(raw, "DuplicateImageId. List each image once.") || vision != 0) {
						t.Fatal("missing corrective diagnostic or premature provider call", raw)
					}
					if source == "attachments" && (len(req.Tools) != 1 || req.Choice != "required") {
						t.Fatal("missing required vision choice")
					}
					return chatReply("", &model.Call{ID: "inspect", Name: "vision", Arguments: args}), nil
				}
				wantCalls := 2
				if source == "attachments" {
					wantCalls = 3
				}
				if main != wantCalls || req.Choice == "required" {
					t.Fatal("vision gate did not settle")
				}
				if outage != strings.Contains(raw, model.VisionOutageNotice) {
					t.Fatalf("outage guidance in next request = %v", !outage)
				}
				return chatReply("done", nil), nil
			})}
			a.Provider = c
			if err := a.RunWithImages(context.Background(), "inspect", images); err != nil {
				t.Fatal(err)
			}
			ops := a.Session.Operations()
			op := ops[len(ops)-1]
			if outage {
				if vision != 1 || len(notices) != 1 || op.Status != "error" || op.DisplayError != "Vision is unavailable right now" || !json.Valid([]byte(op.Result)) || !strings.Contains(op.Result, "vision_unavailable") {
					t.Fatal(vision, notices, op)
				}
				for _, m := range a.Session.Messages() {
					if m.Role == "tool" && (m.ContextNote != model.VisionOutageNotice || !json.Valid([]byte(m.Content))) {
						t.Fatal(m)
					}
				}
				return
			}
			if len(notices) != 0 {
				t.Fatal(notices)
			}
			if source == "replaced path" {
				if vision != 0 || op.Status != "error" || !strings.Contains(op.Result, "changed") {
					t.Fatal(vision, op)
				}
				return
			}
			messages := a.Session.Messages()
			var toolUsage *model.Usage
			for _, m := range messages {
				if m.Role == "tool" {
					toolUsage = m.Usage
				}
			}
			if toolUsage == nil || toolUsage.Input == nil || *toolUsage.Input != 14 {
				t.Fatal(toolUsage)
			}
			if vision != 2 || op.Status != "completed" || !strings.Contains(op.Result, "hello") {
				t.Fatal(vision, op)
			}
			if source == "attachments" && (!strings.Contains(op.Result, "missing_provider_record") || strings.Index(op.Result, `"image_id":2`) > strings.Index(op.Result, `"image_id":1`)) {
				t.Fatal(op.Result)
			}
		})
	}
}
