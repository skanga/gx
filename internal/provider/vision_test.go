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
	if got[0].Content != "look\n\n<available_images>\n[Image #2]\n[Image #7]\n</available_images>" || got[1].Content != "tool output" || len(got[0].Images)+len(got[1].Images) != 0 {
		t.Fatal(got)
	}
	if history[0].Content != "look" || len(history[0].Images) != 3 || len(history[1].Images) != 1 {
		t.Fatal("projection mutated source messages")
	}
}
