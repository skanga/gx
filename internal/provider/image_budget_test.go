package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestImageSizeRejectionLearnsLimitForModel(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			var counts []int
			first := strings.Repeat("A", 4096)
			second := strings.Repeat("B", 4096)
			last := strings.Repeat("C", 4096)
			history := []model.Message{{Role: "user", Content: "Inspect these.", Images: []model.Image{
				{ID: 4, MediaType: "image/png", Base64: first, SavedPath: "/saved/four"},
				{ID: 7, MediaType: "image/png", Base64: second},
				{ID: 9, MediaType: "image/png", Base64: last},
			}}}
			c := Client{Protocol: protocol, Model: "small", BaseURL: "http://fixture", APIKey: "fixture"}
			c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				var req map[string]any
				if err := json.Unmarshal(body, &req); err != nil {
					t.Error(err)
					return
				}
				text := string(body)
				n := strings.Count(text, "data:image/png;base64,")
				counts = append(counts, n)
				if req["model"] == "small" && n > 1 {
					http.Error(w, "request too large", 413)
					return
				}
				if !strings.Contains(text, last) || n == 1 && (strings.Contains(text, first) || strings.Contains(text, second) || !strings.Contains(text, "read_file") || !strings.Contains(text, "/saved/four")) {
					t.Error("wrong pixels or missing recovery path")
				}
				if protocol == "codex" {
					io.WriteString(w, events(`{"type":"response.completed","response":{"status":"completed","output":[]}}`))
				} else {
					io.WriteString(w, events(chatStop, "[DONE]"))
				}
			}))
			for _, name := range []string{"small", "small", "other"} {
				c.Model = name
				if _, err := c.Turn(context.Background(), history, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			if !slices.Equal(counts, []int{3, 2, 1, 1, 3}) {
				t.Fatal(counts)
			}
			if len(history[0].Images) != 3 || history[0].Content != "Inspect these." {
				t.Fatal("request fitting changed history")
			}
		})
	}
}

func TestImageCountBlocksAndToolRecovery(t *testing.T) {
	history := make([]model.Message, 101)
	for i := range history {
		history[i] = model.Message{Role: "tool", ToolImageHandle: "image-result-test.txt", Images: []model.Image{{Base64: "AAAA"}}}
	}
	build := func(view []model.Message) ([]byte, error) { return json.Marshal(view) }
	body, view, err := fitImageRequest(context.Background(), history, defaultImageBytes, build)
	kept := imageCount(view)
	if err != nil || kept != 76 {
		t.Fatal(kept, err)
	}
	var sent []model.Message
	if err := json.Unmarshal(body, &sent); err != nil {
		t.Fatal(err)
	}
	for i, m := range sent {
		if i < 25 && (len(m.Images) != 0 || !strings.Contains(m.Content, "read_tool_result with handle image-result-test.txt")) || i >= 25 && len(m.Images) != 1 {
			t.Fatalf("wrong result at %d: %+v", i, m)
		}
	}
}

func TestImageBudgetMeasuresSerializedEnvelope(t *testing.T) {
	// Image bytes alone fit. Once prompt text and tools are serialized, only
	// one fits. The newest image and the entire text prompt must survive.
	data := strings.Repeat("A", 1024)
	h := []model.Message{{Role: "user", Content: strings.Repeat("x", 1000), Images: []model.Image{{ID: 1, Base64: data}, {ID: 2, Base64: data}}}}
	build := func(view []model.Message) ([]byte, error) {
		return json.Marshal(requestBody(false, "fixture", "", view, nil))
	}
	body, view, err := fitImageRequest(context.Background(), h, 2800, build)
	n := imageCount(view)
	if err != nil || n != 1 || len(body) > 2800 || !strings.Contains(string(body), h[0].Content) {
		t.Fatal(n, len(body), err)
	}
}

func TestEncodedScreenshotDoesNotTriggerTextCompaction(t *testing.T) {
	c := Client{Protocol: "chat", Model: "fixture", BaseURL: "http://fixture", HTTP: localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[{"id":"fixture","context_window":10000}]}`)
	}))}
	h := []model.Message{{Role: "user", Content: "Look", Images: []model.Image{{MediaType: "image/png", Base64: strings.Repeat("A", 100000)}}}, {Role: "assistant", Content: "Done"}, {Role: "user", Content: "Continue"}}
	if keep, err := c.CompactionRetention(context.Background(), h, nil, 80); err != nil || keep != 0 {
		t.Fatal(keep, err)
	}
	h[0].Content = h[0].Images[0].Base64
	if keep, err := c.CompactionRetention(context.Background(), h, nil, 80); err != nil || keep == 0 {
		t.Fatal("literal base64 in prompt must count as text", keep, err)
	}
}

func TestDefaultByteCapBeforeSerialization(t *testing.T) {
	// Reuse one encoded MiB so the test measures serialization decisions
	// without allocating a full request or contacting a provider.
	im := model.Image{Base64: strings.Repeat("A", 1<<20)}
	for _, tc := range []struct{ count, kept int }{{30, 30}, {31, 23}} {
		images := make([]model.Image, tc.count)
		for i := range images {
			images[i] = im
		}
		h := []model.Message{{Role: "user", Images: images}}
		_, view, err := fitImageRequest(context.Background(), h, defaultImageBytes, func(m []model.Message) ([]byte, error) {
			if imageCount(m) > 30 {
				t.Fatal("serialized images beyond the byte ceiling")
			}
			return nil, nil
		})
		if err != nil || imageCount(view) != tc.kept {
			t.Fatal(tc.count, imageCount(view), err)
		}
	}
}
