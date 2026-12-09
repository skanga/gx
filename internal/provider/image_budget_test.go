package provider

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
)

// A frame header followed by a fixed amount of data for wire-size tests.
func pngFrame(width, height uint32, fill byte) string {
	data := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0dIHDR" + strings.Repeat(string(fill), 3056))
	binary.BigEndian.PutUint32(data[16:20], width)
	binary.BigEndian.PutUint32(data[20:24], height)
	return base64.StdEncoding.EncodeToString(data)
}

func TestImageSizeRejectionLearnsLimitForModel(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			var counts []int
			first := pngFrame(1, 1, 'A')
			second := pngFrame(1, 1, 'B')
			last := pngFrame(1, 1, 'C')
			history := []model.Message{{Role: "user", Content: "Inspect these.", Images: []model.Image{
				{ID: 4, MediaType: "image/png", Base64: first, SavedPath: "/saved/four"},
				{ID: 7, MediaType: "image/png", Base64: second},
				{ID: 9, MediaType: "image/png", Base64: last},
			}}}
			c := Client{Protocol: protocol, Model: "small", BaseURL: "http://fixture", APIKey: "fixture"}
			c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					if protocol == "chat" {
						io.WriteString(w, `{"data":[{"id":"small","input_modalities":["image"]},{"id":"other","input_modalities":["image"]}]}`)
					} else {
						io.WriteString(w, `{"models":[{"slug":"small","visibility":"list","supported_in_api":true,"input_modalities":["image"]},{"slug":"other","visibility":"list","supported_in_api":true,"input_modalities":["image"]},{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}]}`)
					}
					return
				}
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
				admissions := 0
				ctx := model.WithModelEvents(context.Background(), model.ModelEvents{Admitted: func() { admissions++ }})
				if _, err := c.Turn(ctx, history, nil, nil); err != nil {
					t.Fatal(err)
				}
				if admissions != 1 {
					t.Fatalf("saw %d admissions for one logical call", admissions)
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
		request, err := (&Client{Protocol: "chat"}).requestBody("fixture", "", view, nil)
		if err != nil {
			return nil, err
		}
		return json.Marshal(request)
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
	h := []model.Message{{Role: "user", Content: "Look", Images: []model.Image{{MediaType: "image/png", Base64: pngFrame(1, 1, 65) + strings.Repeat("A", 100000)}}}, {Role: "assistant", Content: "Done"}, {Role: "user", Content: "Continue"}}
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

func TestReportedUsageCalibratesSameImagesAfterResume(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			httpClient := localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/models" {
					if protocol == "chat" {
						io.WriteString(w, `{"data":[{"id":"fixture","context_window":10000,"input_modalities":["text","image"]}]}`)
					} else {
						io.WriteString(w, `{"models":[{"slug":"fixture","supported_in_api":true,"visibility":"list","context_window":10000,"input_modalities":["text","image"]},{"slug":"gpt-5.6-luna","supported_in_api":true,"visibility":"list"}]}`)
					}
					return
				}
				if protocol == "chat" {
					io.WriteString(w, events(chatStop, `{"choices":[],"usage":{"prompt_tokens":9000}}`, "[DONE]"))
				} else {
					io.WriteString(w, events(`{"type":"response.completed","response":{"status":"completed","output":[],"usage":{"input_tokens":9000}}}`))
				}
			}))
			client := func() *Client {
				return &Client{Protocol: protocol, Model: "fixture", BaseURL: "http://fixture", APIKey: "fixture", HTTP: httpClient}
			}
			h := []model.Message{{Role: "user", Content: "inspect", Images: []model.Image{{MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}}}
			reply, err := client().Turn(context.Background(), h, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			h = append(h, reply, model.Message{Role: "user", Content: "continue"})
			saved, err := json.Marshal(h)
			if err != nil {
				t.Fatal(err)
			}
			var resumed []model.Message
			if err := json.Unmarshal(saved, &resumed); err != nil {
				t.Fatal(err)
			}
			c := client()
			if keep, err := c.CompactionRetention(context.Background(), resumed, nil, 80); err != nil || keep == 0 {
				t.Fatalf("matching image: keep=%d err=%v", keep, err)
			}
			resumed[0].Images[0].Base64 = pngFrame(1, 1, 66)
			if keep, err := c.CompactionRetention(context.Background(), resumed, nil, 80); err != nil || keep != 0 {
				t.Fatalf("changed image: keep=%d err=%v", keep, err)
			}
		})
	}
}

func TestTextCalibrationUsesRoundedByteRatio(t *testing.T) {
	last := model.RequestEstimate{Bytes: 100, TextTokens: 42}
	cost := model.RequestEstimate{Bytes: 151, TextTokens: 66}
	for exact, want := range map[uint64]uint64{10: 16, 100: 151, 0: 66} {
		if got := calibratedTokens(cost, last, exact); got != want {
			t.Errorf("exact %d: got %d, want %d", exact, got, want)
		}
	}
}

func TestNativeAttachmentRequestLimits(t *testing.T) {
	for _, tc := range []struct {
		count    int
		width    uint32
		encoded  int
		withheld bool
	}{
		{20, 8000, 5 << 20, false}, {20, 8001, 32, true}, {21, 2000, 32, false}, {21, 2001, 32, true}, {1, 1, (5 << 20) + 4, true},
	} {
		im := model.Image{ID: 8, SavedPath: "/saved/original", MediaType: "image/png", Base64: pngFrame(tc.width, 1, 65)}
		if tc.encoded > len(im.Base64) {
			im.Base64 += strings.Repeat("A", tc.encoded-len(im.Base64))
		}
		h := []model.Message{{Role: "user", Content: "inspect", Images: []model.Image{im}}, {Role: "tool", Images: make([]model.Image, tc.count-1)}}
		view := projectRequestImages(h)
		if (len(view[0].Images) == 0) != tc.withheld || tc.withheld && !strings.Contains(view[0].Content, "/saved/original") || h[0].Images[0].Base64 != im.Base64 || h[0].Content != "inspect" {
			t.Fatalf("count=%d width=%d bytes=%d withheld=%v", tc.count, tc.width, len(im.Base64), tc.withheld)
		}
	}
	h := []model.Message{{Role: "user", Images: []model.Image{{MediaType: "image/png", Base64: "iVBORw0KGgo="}, {MediaType: "image/png", Base64: pngFrame(1, 1, 65)}}}}
	view := projectRequestImages(h)
	if len(view[0].Images) != 1 || view[0].Images[0].Base64 != h[0].Images[1].Base64 || !strings.Contains(view[0].Content, "dimensions could not be verified") {
		t.Fatal("unknown dimensions must withhold only that image")
	}
}

func TestHostImageRecoveryNotice(t *testing.T) {
	image := model.Image{ID: 7, MediaType: "image/png", SourceRef: `host:"screen"`}
	history := []model.Message{{Role: "user", Images: []model.Image{image}}, {Role: "tool", Images: []model.Image{image}}}
	view := projectRequestImages(history)
	for i, prefix := range []string{"[Image #7 not sent: only a host source reference was supplied.", "[Image not sent: only a host source reference was supplied;"} {
		if len(view[i].Images) != 0 || !strings.HasPrefix(view[i].Content, prefix) ||
			!strings.Contains(view[i].Content, `Host source reference: "host:\"screen\""`) ||
			!strings.Contains(view[i].Content, "8000 pixels per side") {
			t.Fatal(view[i])
		}
	}
}
