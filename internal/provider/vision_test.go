package provider

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestVisionBatchLimits(t *testing.T) {
	var sizes []int
	c := Client{Model: "main", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1", VisionModel: "eyes"}}
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		sizes = append(sizes, strings.Count(string(raw), "data:image/png;base64,"))
		io.WriteString(w, events(`{"choices":[{"delta":{"content":"12345678"},"finish_reason":"stop"}]}`, "[DONE]"))
	}))
	data := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\n"))
	var images []model.Image
	for i := 1; i <= 10; i++ {
		images = append(images, model.Image{ID: i, Base64: data, MediaType: "image/png"})
	}
	images[9].MediaType = "image/jpeg"
	result, err := c.InspectImages(context.Background(), "focus", images, 7)
	if err != nil || result.Success || result.ProviderUnavailable || result.FailureDetail != "some images were unavailable and the remaining Vision requests failed" || len(sizes) != 2 || sizes[0] != 8 || sizes[1] != 1 {
		t.Fatal(sizes, result.Success, err)
	}
	var records struct {
		Images []struct {
			ID    int `json:"image_id"`
			Error struct{ Code string }
		}
	}
	if json.Unmarshal([]byte(result.Content), &records) != nil || len(records.Images) != 10 {
		t.Fatal(result.Content)
	}
	for i, r := range records.Images {
		want := "output_limit_exceeded"
		if i == 9 {
			want = "image_unavailable"
		}
		if r.ID != i+1 || r.Error.Code != want {
			t.Fatal(r)
		}
	}
}

func TestFallbackCapabilityForDeclaredModels(t *testing.T) {
	native := true
	c := Client{Connection: &profile.ModProvider{VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "text"}, {ID: "eyes", Vision: &native}}}}
	for _, id := range []string{"text", "eyes", "unknown"} {
		c.Model = id
		_, fallback := c.VisionRoute()
		caps, err := c.modelCapabilities(context.Background(), id)
		if err != nil || fallback != (id == "text") || (caps.ImageInput == nil) != (id == "unknown") || caps.ImageInput != nil && *caps.ImageInput != (id == "eyes") {
			t.Fatal(id, caps, fallback, err)
		}
	}
}

func TestTextOnlyVisionReferences(t *testing.T) {
	native := false
	c := Client{Connection: &profile.ModProvider{VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "text", Vision: &native}}}}
	history := []model.Message{
		{Role: "user", Content: "look", Images: []model.Image{{ID: 7}, {ID: 2}, {ID: 7}}},
		{Role: "tool", Content: "tool output", Images: []model.Image{{ID: 4}}},
	}
	got := c.projectVisionReferences("text", history)
	if got[0].Content != "look\n\n<available_images>\n[Image #2]\n[Image #7]\n</available_images>" || got[1].Content != "tool output" || len(got[0].Images) != 0 || len(got[1].Images) != 1 {
		t.Fatal(got)
	}
	if history[0].Content != "look" || len(history[0].Images) != 3 || len(history[1].Images) != 1 {
		t.Fatal("projection mutated source messages")
	}
}

func TestToolImageRoutesKeepHistoryAndBoundNotices(t *testing.T) {
	native, textOnly := true, false
	image := model.Image{MediaType: "image/png", Base64: "saved"}
	history := []model.Message{
		{Role: "tool", Content: "capture", Images: []model.Image{image, image}},
		{Role: "tool", Content: "saved capture", ToolImageHandle: "retained"},
		{Role: "tool", Content: "plain"},
	}
	for _, tc := range []struct {
		supported *bool
		fallback  bool
		want      string
	}{{&textOnly, true, "Call vision with the image file's local path"}, {&textOnly, false, "no vision fallback"}, {nil, true, "could not confirm image input support"}} {
		out := projectToolImageRoute(history, tc.supported, tc.fallback)
		for i := range 2 {
			if len(out[i].Images) != 0 || strings.Count(out[i].Content, tc.want) != 1 || !strings.HasSuffix(out[i].Content, history[i].Content) {
				t.Fatalf("tool result %d: %+v", i, out[i])
			}
		}
		if out[1].ToolImageHandle != "retained" || out[2].Content != "plain" {
			t.Fatal(out)
		}
	}
	prefix := projectToolImageRoute(history, &textOnly, true)[0].Content
	history[0].ToolTextLimit = uint64(len(prefix) - len("capture") + 2)
	history[0].Content = "a界b"
	if got := projectToolImageRoute(history, &textOnly, true)[0].Content; got != strings.TrimSuffix(prefix, "capture")+"a" {
		t.Fatal(got)
	}
	out := projectToolImageRoute(history, &native, false)
	if &out[0] != &history[0] || len(out[0].Images) != 2 || out[1].Content != "saved capture" {
		t.Fatal("native replay lost its original tool images or content")
	}
}

func TestTurnRoutesToolImageThroughConfiguredVision(t *testing.T) {
	textOnly := false
	c := Client{Model: "main", Connection: &profile.ModProvider{
		Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1",
		VisionModel: "eyes", Models: []profile.ConnectionModel{{ID: "main", Vision: &textOnly}},
	}}
	var request struct {
		Messages []struct{ Role, Content string }
	}
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Error(err)
		}
		io.WriteString(w, events(`{"choices":[{"delta":{"content":"done"},"finish_reason":"stop"}]}`, "[DONE]"))
	}))
	history := []model.Message{
		{Role: "user", Content: "Inspect the screenshot."},
		{Role: "assistant", Calls: []model.Call{{ID: "capture", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "capture", Content: "screen.png", Images: []model.Image{{MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}},
	}
	if _, err := c.Turn(context.Background(), history, nil, nil); err != nil {
		t.Fatal(err)
	}
	if len(request.Messages) != 3 || request.Messages[2].Role != "tool" || !strings.Contains(request.Messages[2].Content, "Call vision with the image file's local path") || !strings.HasSuffix(request.Messages[2].Content, "screen.png") {
		t.Fatal(request)
	}
}
