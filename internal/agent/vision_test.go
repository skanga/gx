package agent

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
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
	for _, source := range []string{"attachments", "path", "replaced path", "retargeted alias", "configured path denial", "attachment outage", "path outage", "attachment denied"} {
		t.Run(source, func(t *testing.T) {
			a, _ := newTestAgent(t, "ask")
			img := model.Image{MediaType: "image/png", Name: "sample.png", Base64: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\noriginal"))}
			var images []model.Image
			args := `{"focus":"visible text","paths":["sample.png"]}`
			file := filepath.Join(a.Workspace.Root, "sample.png")
			if strings.HasPrefix(source, "attachment") {
				a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
					if !strings.Contains(p.Text, "vision") {
						t.Fatal(p.Text)
					}
					if source == "attachment denied" {
						return "no", nil
					}
					return "yes", nil
				}
				images = []model.Image{img, img}
				args = `{"focus":"visible text","image_ids":[2,1]}`
			} else {
				data, _ := base64.StdEncoding.DecodeString(img.Base64)
				if err := os.WriteFile(file, data, 0600); err != nil {
					t.Fatal(err)
				}
				alias := filepath.Join(a.Workspace.Root, "alias.png")
				if source == "retargeted alias" {
					if err := os.Symlink(file, alias); err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
					args = `{"focus":"visible text","paths":["alias.png"]}`
				}
				a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
					if source == "retargeted alias" {
						if err := os.Remove(alias); err != nil {
							t.Fatal(err)
						}
						if err := os.Symlink(file+".missing", alias); err != nil {
							t.Fatal(err)
						}
					}
					quotedPath, err := json.Marshal(file)
					if err != nil || !strings.Contains(p.Text, string(quotedPath)) {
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
			if source == "configured path denial" {
				a.Profile = t.TempDir()
				if err := os.WriteFile(filepath.Join(a.Workspace.Root, "private.png"), []byte("private"), 0600); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(a.Profile, "settings.json"), []byte(`{"permission":{"vision":{"*":"allow","*private.png":"deny"}}}`), 0600); err != nil {
					t.Fatal(err)
				}
				args = `{"focus":"compare","paths":["sample.png","private.png"]}`
				a.Confirm = func(context.Context, ApprovalPrompt) (string, error) {
					t.Fatal("configured denial prompted")
					return "", nil
				}
			}
			if source == "attachments" {
				a.Workspace.FirstToolChoice = "none"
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
					wantPrompt := "Focus:\nvisible text\n\nRequested images:\n"
					if len(images) != 0 {
						wantPrompt += "- image_id=2 media_type=image/png\n"
					}
					wantPrompt += "- image_id=1 media_type=image/png\n"
					quotedPrompt, _ := json.Marshal(wantPrompt)
					if !bytes.Contains(b, quotedPrompt) {
						t.Fatalf("vision request lost image IDs, order, or media types: %s", raw)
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
				if source == "attachments" && (len(req.Tools) != 0 || req.Choice != "") {
					t.Fatal("first unrestricted request advertised tools", raw)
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
			if source == "configured path denial" {
				if vision != 0 || op.Status != "denied" || !strings.Contains(op.Result, "policy_denied") {
					t.Fatal(vision, op)
				}
				return
			}
			if source == "attachment denied" {
				if vision != 0 || op.Status != "denied" || !strings.Contains(op.Result, "user_denied") {
					t.Fatal(vision, op)
				}
				return
			}
			if outage {
				if vision != 1 || !slices.Equal(notices, []string{"Tip: This model doesn’t support OCR, and Vision is unavailable right now. Try switching to a vision-capable model."}) || op.Status != "error" || op.DisplayError != "Vision is unavailable right now" || !json.Valid([]byte(op.Result)) || !strings.Contains(op.Result, "vision_unavailable") {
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
				if vision != 0 || op.Status != "error" || !json.Valid([]byte(op.Result)) || !strings.Contains(op.Result, "ImageTargetChanged") || strings.Contains(op.Result, file) {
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

func TestSteeredVisionIDsSurviveResume(t *testing.T) {
	for _, initial := range []bool{false, true} {
		t.Run(fmt.Sprintf("initial=%v", initial), func(t *testing.T) {
			a, store := newTestAgent(t, "ask")
			check := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			img := model.Image{MediaType: "image/png", Base64: "YQ=="}
			// A legacy turn used an unnumbered attachment.
			check(a.Session.Append(model.Message{Role: "user", Content: "before", Images: []model.Image{img}}))
			var initialImages []model.Image
			if initial {
				initialImages = []model.Image{img}
			}
			check(a.Session.BeginTurn(model.Message{Role: "user", Content: "current", Images: initialImages}, "system", true))
			check(a.Session.QueueSteering("second", []model.Image{img}, ""))
			check(a.Session.QueueSteering("third", []model.Image{img}, ""))
			id := a.Session.ID()
			check(a.Session.Close())
			var err error
			a.Session, err = session.OpenID(store, a.Workspace.Root, id)
			check(err)
			_, cancel, err := a.Session.StartRequest(context.Background(), "")
			check(err)
			cancel()
			want := []int{2, 3}
			if initial {
				want = append(want, 4)
			}
			if got := a.pendingVisionIDs(); !slices.Equal(got, want) {
				t.Fatalf("pending %v, want %v", got, want)
			}
			messages := a.Session.VisionContextMessages()
			var ids []int
			for _, m := range messages {
				for _, im := range m.Images {
					ids = append(ids, im.ID)
				}
			}
			if !slices.Equal(ids, append([]int{1}, want...)) {
				t.Fatalf("projected IDs %v", ids)
			}
			for _, m := range a.Session.Messages() {
				if m.Role == "steering" && m.Images[0].ID == 0 {
					t.Fatal("steering lost its saved ID")
				}
			}
		})
	}
}

func TestImageSteeringDuringTextOnlyRequest(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	img := model.Image{MediaType: "image/png", Base64: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nsteered image"))}
	native := false
	c := &provider.Client{Model: "text", Connection: &profile.ModProvider{
		Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1",
		ToolChoice: "send", VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "text", Vision: &native}},
	}}
	main, inspections := 0, 0
	c.HTTP = &http.Client{Transport: visionTransport(func(r *http.Request) (*http.Response, error) {
		var req struct {
			Model    string
			Choice   string `json:"tool_choice"`
			Messages []struct{ Content json.RawMessage }
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			return nil, err
		}
		content, _ := json.Marshal(req.Messages)
		if req.Model == "eyes" {
			inspections++
			if !strings.Contains(string(content), img.Base64) {
				t.Fatal("missing steered image in vision request")
			}
			return chatReply(`{"images":[{"image_id":1,"status":"ok","summary":"caption","details":[],"visible_text":[]}]}`, nil), nil
		}
		main++
		if strings.Contains(string(content), img.Base64) {
			t.Fatal("image sent to text model")
		}
		switch main {
		case 1:
			if err := a.Session.QueueSteering("inspect this", []model.Image{img}, ""); err != nil {
				return nil, err
			}
			return nil, r.Context().Err()
		case 2:
			var listedOn, steering string
			for _, message := range req.Messages {
				var text string
				if json.Unmarshal(message.Content, &text) == nil {
					if strings.Contains(text, "<available_images>") {
						listedOn = text
					}
					if strings.Contains(text, "inspect this") {
						steering = text
					}
				}
			}
			if req.Choice != "required" || strings.Count(string(content), "[Image #1]") != 1 ||
				!strings.HasPrefix(listedOn, "start\n\n<available_images>") || steering == "" || strings.Contains(steering, "<available_images>") {
				t.Fatalf("incorrect vision request: %s", content)
			}
			return chatReply("", &model.Call{ID: "inspect", Name: "vision", Arguments: `{"image_ids":[1],"focus":"caption"}`}), nil
		case 3:
			if req.Choice == "required" || inspections != 1 {
				t.Fatalf("choice=%s inspections=%d last=%s", req.Choice, inspections, req.Messages[len(req.Messages)-1].Content)
			}
			return chatReply("done", nil), nil
		default:
			t.Fatalf("unexpected text request %d", main)
			return nil, nil
		}
	})}
	a.Provider = c
	if err := a.RunWithImages(context.Background(), "start", nil); err != nil {
		t.Fatal(err)
	}
	if main != 3 {
		t.Fatalf("got %d text requests", main)
	}
}

func TestVisionRulePrecedence(t *testing.T) {
	for _, tc := range []struct {
		name, rules, mode, saved, hook string
		allow, prompt                  bool
	}{
		{"all paths allowed", `{"*first":"allow","*second":"allow"}`, "ask", "", "", true, false},
		{"one path unmatched", `{"*first":"allow"}`, "ask", "", "", false, true},
		{"configured ask", `{"*first":"ask"}`, "auto", "", "allow", false, true},
		{"deny before ask", `{"*first":"deny","*second":"ask"}`, "auto", "", "", false, false},
		{"last rule wins", `{"*":"deny","*first":"allow","*second":"allow"}`, "ask", "", "", true, false},
		{"deny overrides saved allow", `{"*second":"deny"}`, "auto", "allow", "", false, false},
		{"saved deny overrides allow", `"allow"`, "auto", "deny", "", false, false},
		{"saved allow overrides ask", `"ask"`, "auto", "allow", "", true, false},
		{"hook asks despite allow", `"allow"`, "auto", "allow", "ask", false, true},
		{"full access", `"deny"`, "full-access", "", "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, storage := newTestAgent(t, tc.mode)
			a.Profile = storage
			for _, name := range []string{"first", "second"} {
				if err := os.WriteFile(filepath.Join(a.Workspace.Root, name), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			call := model.Call{Name: "vision", Arguments: `{"focus":"compare","paths":["first","second"]}`}
			action, err := a.Workspace.PrepareVisionPermission(call)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"permission":{"vision":`+tc.rules+`}}`), 0600); err != nil {
				t.Fatal(err)
			}
			if tc.saved != "" {
				key, _ := permissions.ExactActionKey(action)
				change, err := a.Session.PrepareRule(key, "vision", tc.saved)
				if err != nil {
					t.Fatal(err)
				}
				if err := change.Apply(); err != nil {
					t.Fatal(err)
				}
			}
			prompted := false
			a.Confirm = func(_ context.Context, prompt ApprovalPrompt) (string, error) {
				prompted = true
				want := "vision " + filepath.Join(a.Workspace.Root, "first") + ", " + filepath.Join(a.Workspace.Root, "second")
				if prompt.Label != want {
					t.Fatalf("label %q, want %q", prompt.Label, want)
				}
				return "no", nil
			}
			ok, why, err := a.authorize(context.Background(), tc.mode, "", tc.hook, "", action, new(permissions.Turn), true)
			if err != nil || ok != tc.allow || prompted != tc.prompt {
				t.Fatalf("allowed %v, prompted %v, reason %s, error %v", ok, prompted, why, err)
			}
		})
	}
}

func TestVisionSessionApprovalCoversEachCanonicalPath(t *testing.T) {
	a, storage := newTestAgent(t, "ask")
	a.Profile = storage
	for _, name := range []string{"first", "second", "third"} {
		if err := os.WriteFile(filepath.Join(a.Workspace.Root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(paths, answer string, wantAllow, wantPrompt bool) {
		t.Helper()
		action, err := a.Workspace.PrepareVisionPermission(model.Call{Name: "vision", Arguments: `{"focus":"inspect","paths":` + paths + `}`})
		if err != nil {
			t.Fatal(err)
		}
		prompted := false
		a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
			prompted = true
			if answer == "session" {
				for _, target := range action.VisionPermissionTargets() {
					if !strings.Contains(p.SessionScope, fmt.Sprintf("%q", target.Path)) {
						t.Fatalf("missing %q in %q", target.Path, p.SessionScope)
					}
				}
			}
			return answer, nil
		}
		allow, why, err := a.authorize(context.Background(), "ask", "", "", "", action, new(permissions.Turn), true)
		if err != nil || allow != wantAllow || prompted != wantPrompt {
			t.Fatalf("%s: allowed %v, prompted %v, reason %s, error %v", paths, allow, prompted, why, err)
		}
	}
	check(`["first","second"]`, "session", true, true)
	if len(a.SessionGrants()) != 2 {
		t.Fatal(a.SessionGrants())
	}
	check(`["second","first"]`, "", true, false)
	check(`["second"]`, "", true, false)
	check(`["second","third"]`, "no", false, true)
	setRules := func(rules string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(`{"permission":{"vision":`+rules+`}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	setRules(`{"*":"ask","*third":"allow"}`)
	check(`["second","third"]`, "", true, false)
	setRules(`{"*second":"deny"}`)
	check(`["first","second"]`, "", false, false)
	a.ClearGrants()
	check(`["first"]`, "yes", true, true)
	check(`["first"]`, "no", false, true)
}

type childVisionProvider struct {
	Provider
	inspections int
}

func (*childVisionProvider) VisionRoute(context.Context) (string, bool) { return "eyes", true }

func (p *childVisionProvider) InspectImages(_ context.Context, _ string, images []model.Image, _ int) (model.VisionResult, error) {
	if len(images) != 1 || images[0].Base64 == "" {
		return model.VisionResult{}, fmt.Errorf("expected one image snapshot")
	}
	p.inspections++
	return model.VisionResult{Content: `{"images":[{"image_id":1,"status":"ok","summary":"photo"}]}`, Success: true}, nil
}

func TestDelegatedVisionApprovals(t *testing.T) {
	for _, answer := range []string{"session", "yes", "no"} {
		t.Run(answer, func(t *testing.T) {
			a, _ := newTestAgent(t, "ask")
			a.HookSurface = "acp"
			path := filepath.Join(a.Workspace.Root, "photo.png")
			if err := os.WriteFile(path, []byte("\x89PNG\r\n\x1a\nphoto"), 0600); err != nil {
				t.Fatal(err)
			}
			var prompts int
			a.Confirm = func(_ context.Context, p ApprovalPrompt) (string, error) {
				if p.Call.Name != "vision" {
					return "yes", nil
				}
				if p.AgentName != "helper" || p.Label != "vision "+path || !strings.HasPrefix(p.Call.ID, "subagent:helper:") {
					return "", fmt.Errorf("unexpected delegated prompt %+v", p)
				}
				prompts++
				return answer, nil
			}
			a.Provider = scripted(t, []model.Call{{ID: "delegate", Name: "subagent", Arguments: `{"request":{"action":"message","agent":"helper","message":"Inspect the photo twice."}}`}}, nil)
			check := &childVisionProvider{Provider: scripted(t, []model.Call{
				{ID: "first", Name: "vision", Arguments: `{"focus":"inspect","paths":["photo.png"]}`},
				{ID: "second", Name: "vision", Arguments: `{"focus":"compare","paths":["./photo.png"]}`},
			}, nil)}
			a.ChildProvider = func(Provider, profile.AgentProfile) (Provider, string) { return check, "fixture" }
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := a.Run(ctx, "delegate"); err != nil {
				t.Fatal(err)
			}
			wantPrompts, wantGrants, wantInspections := 2, 0, 2
			if answer == "session" {
				wantPrompts, wantGrants = 1, 1
			}
			if answer == "no" {
				wantInspections = 0
			}
			if prompts != wantPrompts || len(a.SessionGrants()) != wantGrants || check.inspections != wantInspections {
				t.Fatalf("prompts=%d grants=%v inspections=%d", prompts, a.SessionGrants(), check.inspections)
			}
		})
	}
}

func TestGatewayTextModelUsesBuiltInVision(t *testing.T) {
	a, store := newTestAgent(t, "full-access")
	a.Profile = store
	off := false
	if _, err := profile.SetJSONBoolSetting(store, profile.SessionTitles, &off); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	prev := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = prev })
	http.DefaultTransport = visionTransport(func(r *http.Request) (*http.Response, error) {
		if r.URL.Path != "/coding-agent/v1/models" {
			return nil, fmt.Errorf("unexpected Gateway request %s", r.URL.Path)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"text-reader","tags":["tool-use"]}]}`))}, nil
	})
	image := model.Image{MediaType: "image/png", Base64: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\noriginal"))}
	var used []string
	a.Provider = &provider.Client{Protocol: "gateway", Model: "text-reader", HTTP: &http.Client{Transport: visionTransport(func(r *http.Request) (*http.Response, error) {
		name := r.Header.Get("ai-language-model-id")
		used = append(used, name)
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		var frame, finish string
		switch len(used) {
		case 1:
			if !bytes.Contains(body, []byte(`"toolChoice":{"type":"required"}`)) || !bytes.Contains(body, []byte("[Image #1]")) || bytes.Contains(body, []byte(image.Base64)) {
				t.Errorf("first request body: %s", body)
				return nil, errors.New("first request did not require a vision call with attachment references")
			}
			frame = `{"type":"tool-call","toolName":"vision","toolCallId":"inspect","input":{"image_ids":[1],"focus":"read text"}}`
			finish = "tool-calls"
		case 2:
			if !bytes.Contains(body, []byte(image.Base64)) || !bytes.Contains(body, []byte("fx_vision_evidence")) {
				t.Errorf("vision request body: %s", body)
				return nil, errors.New("vision request lacks the image or structured evidence schema")
			}
			frame = `{"type":"text-delta","delta":"{\"images\":[{\"image_id\":1,\"status\":\"ok\",\"summary\":\"visible-sign\",\"visible_text\":[],\"details\":[]}]}" }`
			finish = "stop"
		case 3:
			if !bytes.Contains(body, []byte("visible-sign")) || bytes.Contains(body, []byte(image.Base64)) {
				t.Errorf("continuation body: %s", body)
				return nil, errors.New("text model received incorrect vision evidence")
			}
			frame, finish = `{"type":"text-delta","delta":"done"}`, "stop"
		default:
			return nil, fmt.Errorf("unexpected model request %d", len(used))
		}
		wire := fmt.Sprintf("data: %s\n\ndata: {\"type\":\"finish\",\"finishReason\":{\"unified\":%q}}\n\n", frame, finish)
		return &http.Response{StatusCode: 200, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(wire))}, nil
	})}}
	if err := a.RunWithImages(context.Background(), "Read this sign.", []model.Image{image}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(used, []string{"text-reader", "google/gemini-2.5-flash", "text-reader"}) {
		t.Fatal(used)
	}
}

func TestPendingVisionRejectsOtherToolsAndKeepsPathSeparate(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	data := []byte("\x89PNG\r\n\x1a\nphoto")
	if err := os.WriteFile(filepath.Join(a.Workspace.Root, "extra.png"), data, 0600); err != nil {
		t.Fatal(err)
	}
	calls := []model.Call{
		{ID: "premature", Name: "read_file", Arguments: `{"path":"extra.png"}`},
		{ID: "extra", Name: "vision", Arguments: `{"focus":"compare","paths":["extra.png"]}`},
		{ID: "still-pending", Name: "read_file", Arguments: `{"path":"extra.png"}`},
		{ID: "attached", Name: "vision", Arguments: `{"focus":"inspect","image_ids":[1]}`},
	}
	p := &childVisionProvider{Provider: scripted(t, calls, nil)}
	a.Provider = p
	if err := a.RunWithImages(context.Background(), "inspect", []model.Image{{MediaType: "image/png", Base64: base64.StdEncoding.EncodeToString(data)}}); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 4 || p.inspections != 2 {
		t.Fatalf("inspections=%d operations=%+v", p.inspections, ops)
	}
	for _, index := range []int{0, 2} {
		var result struct {
			Error struct {
				Type, Message, Suggestion string
				Tool                      string `json:"tool_name"`
			}
		}
		op := ops[index]
		if op.Status != "error" || json.Unmarshal([]byte(op.Result), &result) != nil || result.Error.Type != "tool_execution_failed" || result.Error.Tool != "read_file" || result.Error.Message != "Only Vision can be called while attached images are pending." || result.Error.Suggestion != "Call Vision for the pending images before using other tools." {
			t.Fatalf("unexpected rejection: %+v", op)
		}
	}
}

func TestRequiredVisionStopsAfterLengthLimitedReplyWithoutCall(t *testing.T) {
	a, _ := newTestAgent(t, "full-access")
	requests := 0
	a.Provider = &childVisionProvider{Provider: turnFunc(func(_ context.Context, _ []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		requests++
		if requests > 1 || len(tools) != 1 || tools[0].Name != "vision" {
			t.Fatal("unexpected continuation or tool menu", requests, tools)
		}
		return model.Message{Role: "assistant", Content: "unfinished", OutputCut: &model.OutputCut{FirstTool: "vision", Skipped: 1}}, nil
	})}
	err := a.RunWithImages(context.Background(), "inspect", []model.Image{{MediaType: "image/png", Base64: base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nphoto"))}})
	if err == nil || err.Error() != "required vision tool call missing" || requests != 1 {
		t.Fatalf("requests=%d error=%v", requests, err)
	}
}

func TestFailedApprovedVisionAttemptSettlesAcrossResume(t *testing.T) {
	a, store := newTestAgent(t, "full-access")
	image := model.Image{MediaType: "image/png", Base64: "YQ=="}
	inspections := 0
	a.Workspace.AttachmentCatalog = a.Session.AttachmentCatalog
	a.Workspace.InspectImages = func(context.Context, string, []model.Image, int) (model.VisionResult, error) {
		inspections++
		return model.VisionResult{}, errors.New("image inspection failed")
	}
	stop := errors.New("stop after inspection")
	step := 0
	a.Provider = turnFunc(func(ctx context.Context, history []model.Message, tools []model.Tool, _ func(string)) (model.Message, error) {
		step++
		switch step {
		case 1:
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: "invalid", Name: "vision", Arguments: `{"focus":"inspect","image_ids":[1,99]}`}}}, nil
		case 2:
			if !model.VisionRequired(ctx) || inspections != 0 {
				t.Fatal("invalid batch settled an attachment")
			}
			return model.Message{Role: "assistant", Calls: []model.Call{{ID: "valid", Name: "vision", Arguments: `{"focus":"inspect","image_ids":[1]}`}}}, nil
		default:
			return model.Message{}, stop
		}
	})
	if err := a.RunWithImages(context.Background(), "inspect", []model.Image{image, image}); !errors.Is(err, stop) {
		t.Fatal(err)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	if got := a.pendingVisionIDs(); inspections != 1 || !slices.Equal(got, []int{2}) {
		t.Fatalf("after reopening: inspections=%d pending=%v", inspections, got)
	}
}

func TestPendingVisionUsesApprovedIDsAndPreservesCancelledAttempts(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	image := model.Image{MediaType: "image/png", Base64: "YQ=="}
	if err := a.Session.BeginTurn(model.Message{Role: "user", Content: "inspect", Images: []model.Image{image, image}}, "system", true); err != nil {
		t.Fatal(err)
	}
	call := model.Call{ID: "changed", Name: "vision", Arguments: `{"focus":"inspect","image_ids":[1]}`}
	cancelled := model.Call{ID: "cancelled", Name: "vision", Arguments: call.Arguments}
	if err := a.Session.Append(model.Message{Role: "assistant", Calls: []model.Call{call, cancelled}}); err != nil {
		t.Fatal(err)
	}
	call.Arguments = `{"focus":"inspect","image_ids":[2]}`
	if err := a.Session.StartAt(call, "approved", "vision", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.Finish(call.ID, "error", "inspection failed", nil); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.StartAt(cancelled, "approved", "vision", ""); err != nil {
		t.Fatal(err)
	}
	if err := a.Session.Finish(cancelled.ID, "cancelled", "cancelled", nil); err != nil {
		t.Fatal(err)
	}
	if got := a.pendingVisionIDs(); !slices.Equal(got, []int{1}) {
		t.Fatalf("pending images %v, want [1]", got)
	}
}
