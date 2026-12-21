package mcp

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestToolImageValidation(t *testing.T) {
	const gif = `{"type":"image","mimeType":"image/gif","data":"R0lGODlhAQABAA=="}`
	deferred := `{"type":"image","mimeType":"image/png","data":"","sourceRef":"host:panel"}`
	const opaque = `{"type":"resource","resource":{"uri":"memory:one","blob":"YQ=="}}`
	for _, tc := range []struct {
		name, blocks string
		want         int
		fail         bool
	}{
		{"inline and reference", gif + "," + deferred, 2, false},
		{"opaque resource", opaque, 0, false},
		{"missing image bytes", `{"type":"image","mimeType":"image/png","sourceRef":"x"}`, 0, true},
		{"invalid reference", strings.ReplaceAll(deferred, "host:panel", `host\u000apanel`), 0, true},
		{"wrong MIME", gif + "," + strings.Replace(gif, "image/gif", "image/jpeg", 1), 0, true},
		{"invalid base64", strings.Replace(gif, "R0lGODlhAQABAA==", "a?==", 1), 0, true},
		{"too many", strings.Repeat(gif+",", 8) + gif, 0, true},
		{"largest count", strings.Repeat(gif+",", 7) + gif, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := map[string]json.RawMessage{"content": json.RawMessage("[" + tc.blocks + "]")}
			var imgs toolImageList
			got, err := formatCallResult(Match{}, res, &imgs)
			if (err != nil) != tc.fail || len(imgs.items) != tc.want || strings.Contains(got, `"blob":`) || strings.Contains(got, `"data":`) {
				t.Fatalf("images=%d, err=%v, text=%s", len(imgs.items), err, got)
			}
			if tc.name == "inline and reference" && (imgs.items[0].Width != 1 || imgs.items[1].SourceRef != "host:panel") {
				t.Fatal(imgs.items)
			}
		})
	}
	// Each item fits the per-image bound. Together they exceed the result budget.
	bytes := []byte("GIF89a" + strings.Repeat("a", 3<<20))
	large := strings.Replace(gif, "R0lGODlhAQABAA==", base64.StdEncoding.EncodeToString(bytes), 1)
	fields, err := object([]byte(large))
	if err != nil {
		t.Fatal(err)
	}
	var images toolImageList
	if err := images.add(fields, "image"); err != nil {
		t.Fatal(err)
	}
	if err := images.add(fields, "image"); err == nil {
		t.Fatal("accepted more than 8 MiB")
	}
}

func TestReplayInlineMCPImage(t *testing.T) {
	msg := model.Message{Content: `{"server":"test","tool":"mcp_test_show","result":{"content":[{"type":"image","mimeType":"image/gif","data":"R0lGODlhAQABAA=="}],"isError":true}}` + "\nMCP tool reported an error"}
	ReplayInlineMedia(&msg, "mcp_test_show")
	if len(msg.Images) != 1 || strings.Contains(msg.Content, "R0lGOD") || !strings.HasSuffix(msg.Content, "\nMCP tool reported an error") {
		t.Fatalf("%d images, got %s", len(msg.Images), msg.Content)
	}
}
