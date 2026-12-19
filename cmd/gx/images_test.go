package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
)

// Verify both the live request and a resumed request after deleting its files.
const pngPixel = "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+a4oYAAAAASUVORK5CYII="
const gifPixel = "R0lGODlhAQABAIAAAAAAAP///ywAAAAAAQABAAACAUwAOw=="

func decodedPixel(s string) string {
	data, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return string(data)
}

type imageFixture struct{}

func (imageFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.Method == "GET" && r.URL.Path == "/models" {
		body := `{"models":[{"slug":"image-fixture","input_modalities":["text","image"],"visibility":"list","supported_in_api":true,"supported_reasoning_levels":[{"effort":"high"}]},{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}]}`
		if r.URL.Query().Get("client_version") == "" {
			body = `{"data":[{"id":"image-fixture","input_modalities":["text","image"]},{"id":"text-only","input_modalities":["text"]}]}`
		}
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}, nil
	}
	var raw map[string]json.RawMessage
	if err := json.NewDecoder(r.Body).Decode(&raw); err != nil {
		return nil, err
	}
	codex := strings.HasSuffix(r.URL.Path, "/responses")
	wantEffort := os.Getenv("GX_TEST_EXPECT_EFFORT")
	if wantEffort != "" {
		var effort string
		if codex {
			var reasoning struct {
				Effort  string
				Summary string
			}
			if err := json.Unmarshal(raw["reasoning"], &reasoning); err != nil || reasoning.Summary != "auto" {
				return nil, fmt.Errorf("missing Codex reasoning settings")
			}
			effort = reasoning.Effort
		} else if err := json.Unmarshal(raw["reasoning_effort"], &effort); err != nil {
			return nil, err
		}
		if effort != wantEffort {
			return nil, fmt.Errorf("unexpected effort %q", effort)
		}
	} else if raw["reasoning"] != nil || raw["reasoning_effort"] != nil {
		return nil, fmt.Errorf("expected automatic effort")
	}
	key := "messages"
	textType := "text"
	imageType := "image_url"
	if codex {
		key = "input"
		textType = "input_text"
		imageType = "input_image"
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw[key], &items); err != nil {
		return nil, err
	}
	var notes strings.Builder
	for i, im := range []struct{ mime, data string }{{"image/png", decodedPixel(pngPixel)}, {"image/gif", decodedPixel(gifPixel)}} {
		digest := fmt.Sprintf("%x", sha256.Sum256([]byte(im.data)))
		matches, err := filepath.Glob(filepath.Join(os.Getenv("GX_HOME"), "session-files", "*", "images", digest))
		if err != nil || len(matches) != 1 {
			return nil, fmt.Errorf("expected one saved %s file, found %v", im.mime, matches)
		}
		content, err := os.ReadFile(matches[0])
		if err != nil || !bytes.Equal(content, []byte(im.data)) {
			return nil, fmt.Errorf("incorrect saved image at %s", matches[0])
		}
		savedPath, err := filepath.EvalSymlinks(matches[0])
		if err != nil {
			return nil, err
		}
		quoted, _ := json.Marshal(savedPath)
		fmt.Fprintf(&notes, "[Image #%d (%s) is saved at %s.]\n", i+1, im.mime, quoted)
	}
	want := []map[string]any{{"type": textType, "text": notes.String() + "compare"}}
	for _, url := range []string{"data:image/png;base64," + pngPixel, "data:image/gif;base64," + gifPixel} {
		part := map[string]any{"type": imageType, "image_url": url}
		if !codex {
			part["image_url"] = map[string]any{"url": url}
		}
		want = append(want, part)
	}
	found := false
	for _, item := range items {
		var m struct {
			Role    string
			Content json.RawMessage
		}
		if err := json.Unmarshal(item, &m); err != nil {
			return nil, err
		}
		if m.Role != "user" {
			continue
		}
		var parts []map[string]any
		if json.Unmarshal(m.Content, &parts) == nil && reflect.DeepEqual(parts, want) {
			found = true
		}
	}
	if !found {
		return nil, fmt.Errorf("expected ordered snapshot image parts in %s", key)
	}
	data := "data: {\"choices\":[{\"delta\":{\"content\":\"Images received\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"
	if codex {
		data = "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\",\"usage\":{\"input_tokens\":8,\"input_tokens_details\":{\"cached_tokens\":4,\"cache_write_tokens\":0}},\"output\":[{\"type\":\"message\",\"content\":[{\"type\":\"output_text\",\"text\":\"Images received\"}]}]}}\n\n"
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(data)), Header: http.Header{}}, nil
}

func TestAskImageResume(t *testing.T) {
	for _, protocol := range []string{"chat", "codex"} {
		t.Run(protocol, func(t *testing.T) {
			repo := t.TempDir()
			if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
				t.Fatal(err)
			}
			for path, data := range map[string]string{"first.bin": decodedPixel(pngPixel), "second": decodedPixel(gifPixel)} {
				if err := os.WriteFile(filepath.Join(repo, path), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			profile := t.TempDir()
			invoke := func(expectedEffort string, args ...string) string {
				t.Helper()
				cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "ask", "--json"}, args...)...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_IMAGE_FIXTURE=1", "GX_TEST_EXPECT_EFFORT="+expectedEffort, "GX_HOME="+profile, "GX_PROVIDER="+protocol, "GX_MODEL=image-fixture", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture")
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				var result askResult
				if err = json.Unmarshal(out, &result); err != nil || result.Final != "Images received" {
					t.Fatal(string(out), err)
				}
				if protocol == "codex" && (result.Usage.CacheRead == nil || *result.Usage.CacheRead != 4 || result.Usage.CacheWrite == nil || *result.Usage.CacheWrite != 0) {
					t.Fatal("incorrect per-invocation cache usage", string(out))
				}
				return result.Session
			}
			id := invoke("high", "--effort", "high", "--image", "first.bin", "--image", "second", "compare")
			for _, path := range []string{"first.bin", "second"} {
				if err := os.Remove(filepath.Join(repo, path)); err != nil {
					t.Fatal(err)
				}
			}
			// The session snapshot is authoritative when a derived copy is lost.
			for i, data := range []string{decodedPixel(pngPixel), decodedPixel(gifPixel)} {
				path := filepath.Join(profile, "session-files", id, "images", fmt.Sprintf("%x", sha256.Sum256([]byte(data))))
				var err error
				if i == 0 {
					err = os.Remove(path)
				} else {
					err = os.WriteFile(path, []byte("broken"), 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			if invoke("", "--resume", id, "recall") != id || invoke("", "--resume", id, "--effort", "default", "recall") != id {
				t.Fatal("session changed")
			}
		})
	}
}

func legacyImageSession(t *testing.T) (repo, storage, id, dir string) {
	t.Helper()
	repo, storage = t.TempDir(), t.TempDir()
	id = "legacyImages"
	dir = filepath.Join(storage, "sessions", id)
	if err := os.MkdirAll(filepath.Join(dir, "images"), 0700); err != nil {
		t.Fatal(err)
	}
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, path), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	meta, err := json.Marshal(map[string]any{"schema_version": 4, "subagent_child": false, "provider": "gateway", "fast_mode": false, "effort": "auto", "model": "fixture", "id": id, "workspace_root": repo, "origin_workspace_root": repo, "created_at_ms": 1, "updated_at_ms": 2, "conversation_language": "en"})
	if err != nil {
		t.Fatal(err)
	}
	write("session.json", meta)
	var images []map[string]any
	for i, data := range []string{decodedPixel(pngPixel), decodedPixel(gifPixel)} {
		leaf := fmt.Sprintf("images/image-%d.bin", i+1)
		write(leaf, []byte(data))
		images = append(images, map[string]any{"id": i + 1, "path": fmt.Sprintf("old-%d", i+1), "media_type": []string{"image/png", "image/gif"}[i], "snapshot_path": leaf, "snapshot_sha256": fmt.Sprintf("%x", sha256.Sum256([]byte(data)))})
	}
	var log bytes.Buffer
	for i, event := range []any{map[string]any{"user": map[string]any{"text": "compare", "images": images}}, map[string]any{"assistant": map[string]any{"text": "first reply"}}, map[string]any{"turn_completed": map[string]any{"files": []any{}}}} {
		if err := json.NewEncoder(&log).Encode(map[string]any{"schema_version": 3, "seq": i + 1, "timestamp_ms": 2, "event": event}); err != nil {
			t.Fatal(err)
		}
	}
	write("events.jsonl", log.Bytes())
	return
}

func TestResumeLegacyImageRequest(t *testing.T) {
	repo, storage, id, dir := legacyImageSession(t)
	for i, protocol := range []string{"chat", "codex"} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--provider", protocol, "--json", "compare again")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_IMAGE_FIXTURE=1", "GX_HOME="+storage, "GX_PROVIDER="+protocol, "GX_MODEL=image-fixture", "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture")
		out, err := cmd.CombinedOutput()
		if err != nil || !strings.Contains(string(out), "Images received") {
			t.Fatalf("%s: %s (%v)", protocol, out, err)
		}
		if i == 0 {
			if err := os.RemoveAll(dir); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func TestAskImageFailureOutput(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "pixel.png"), []byte(decodedPixel(pngPixel)), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ path, model, code, message string }{
		{".", "absent", "NotRegularFile: .", `failed to attach image ".": NotRegularFile`},
		{"", "absent", "InvalidPath: ", `failed to attach image "": InvalidPath`},
		{"missing.png", "absent", "FileNotFound: missing.png", `failed to attach image "missing.png": image file not found`},
		{"pixel.png", "absent", "ModelImageCapabilityUnavailable", "Unable to verify image support for this model, so the image was not sent. Try again later, choose another model, or remove the image."},
		{"pixel.png", "text-only", "SubscriptionNativeImageUnavailable", "this model does not accept inline images and no vision fallback is available"},
	} {
		for _, format := range []string{"text", "--json", "--stream-events"} {
			t.Run(tc.path+"/"+tc.model+"/"+format, func(t *testing.T) {
				args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--no-save", "--image", tc.path}
				if format != "text" {
					args = append(args, format)
				}
				cmd := exec.Command(os.Args[0], append(args, "describe")...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GX_HOME="+t.TempDir(), "GX_ASK_CHILD=1", "GX_IMAGE_FIXTURE=1", "GX_PROVIDER=chat", "GX_MODEL="+tc.model, "GX_API_KEY=fixture", "GX_BASE_URL=http://fixture")
				var out, diag bytes.Buffer
				cmd.Stdout, cmd.Stderr = &out, &diag
				if err := cmd.Run(); err == nil || cmd.ProcessState.ExitCode() != 1 {
					t.Fatalf("exit: %v", err)
				}
				if format != "--json" && !strings.Contains(diag.String(), "gx ask: "+tc.message+"\n") {
					t.Fatalf("stderr=%q", diag.String())
				}
				if format == "--json" && diag.Len() != 0 {
					t.Fatalf("unexpected stderr=%q", diag.String())
				}
				if format == "text" {
					if out.Len() != 0 {
						t.Fatalf("stdout=%s", out.Bytes())
					}
					return
				}
				lines := bytes.Split(bytes.TrimSpace(out.Bytes()), []byte("\n"))
				var result askResult
				if err := json.Unmarshal(lines[len(lines)-1], &result); err != nil || result.Error != tc.code || result.Exit != 1 {
					t.Fatalf("result=%s error=%v", out.Bytes(), err)
				}
			})
		}
	}
}

type damagedImageGateway struct{ main, inspections int }

func (f *damagedImageGateway) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Path == "/coding-agent/v1/models" {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"fixture","tags":["tool-use"]}]}`))}, nil
	}
	if r.Method != "POST" {
		return nil, fmt.Errorf("unexpected endpoint %s", r.URL.Path)
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	raw := string(body)
	frame, finish := "", "stop"
	switch r.Header.Get("ai-language-model-id") {
	case "fixture":
		f.main++
		switch f.main {
		case 1:
			frame = `{"type":"tool-call","toolName":"vision","toolCallId":"inspect","input":{"image_ids":[1,2],"focus":"compare"}}`
			finish = "tool-calls"
		case 2:
			mode := os.Getenv("GX_DAMAGED_IMAGE_GATEWAY")
			if mode == "outage" {
				if f.inspections == 0 || !strings.Contains(raw, "vision_unavailable") || !strings.Contains(raw, model.VisionOutageNotice) || strings.Contains(raw, gifPixel) {
					return nil, fmt.Errorf("missing outage evidence or leaked image")
				}
				frame = `{"type":"text-delta","delta":"finished"}`
				break
			}
			allMissing := mode == "missing"
			if !strings.Contains(raw, "image_unavailable") || strings.Contains(raw, "data:image") || (f.inspections == 0) != allMissing || strings.Contains(raw, "healthy sibling") == allMissing {
				return nil, fmt.Errorf("incorrect vision results: %s", raw)
			}
			frame = `{"type":"text-delta","delta":"finished"}`
		default:
			return nil, fmt.Errorf("extra main request")
		}
	case "google/gemini-2.5-flash":
		f.inspections++
		if os.Getenv("GX_DAMAGED_IMAGE_GATEWAY") == "outage" {
			if !strings.Contains(raw, gifPixel) || !strings.Contains(raw, pngPixel) {
				return nil, fmt.Errorf("expected both intact images")
			}
			return &http.Response{StatusCode: 502, Body: io.NopCloser(strings.NewReader("unavailable"))}, nil
		}
		if f.inspections != 1 || strings.Contains(raw, "image_id=1") || !strings.Contains(raw, "image_id=2") || !strings.Contains(raw, gifPixel) || strings.Contains(raw, pngPixel) {
			return nil, fmt.Errorf("incorrect vision input: %s", raw)
		}
		frame = `{"type":"text-delta","delta":"{\"images\":[{\"image_id\":2,\"status\":\"ok\",\"summary\":\"healthy sibling\",\"visible_text\":[],\"details\":[]}]}" }`
	default:
		return nil, fmt.Errorf("unexpected model %s", r.Header.Get("ai-language-model-id"))
	}
	wire := "data: " + frame + "\n\ndata: " + fmt.Sprintf(`{"type":"finish","finishReason":{"unified":%q}}`, finish) + "\n\n"
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(wire))}, nil
}

func TestAskResumeDamagedImageBatch(t *testing.T) {
	for _, damage := range []string{"corrupt", "missing", "outage"} {
		t.Run(damage, func(t *testing.T) {
			repo, storage, id, dir := legacyImageSession(t)
			if damage == "missing" {
				if err := os.RemoveAll(filepath.Join(dir, "images")); err != nil {
					t.Fatal(err)
				}
			} else if damage == "corrupt" {
				if err := os.WriteFile(filepath.Join(dir, "images", "image-1.bin"), []byte("changed"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "ask", "--resume", id, "--provider", "gateway", "--full-access", "--json", "inspect again")
			cmd.Dir = repo
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_DAMAGED_IMAGE_GATEWAY="+damage, "GX_HOME="+storage, "GX_MODEL=fixture", "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=own-key")
			var diag bytes.Buffer
			cmd.Stderr = &diag
			out, err := cmd.Output()
			var result askResult
			wantStatus := "success"
			if damage != "corrupt" {
				wantStatus = "error"
			}
			wantDiagnostic := "Inspecting images\n"
			var notices []askNotice
			if damage == "outage" {
				const tip = "Tip: This model doesn’t support OCR, and Vision is unavailable right now. Try switching to a vision-capable model."
				notices = []askNotice{{"system", "neutral", tip}}
				wantDiagnostic += "[notice] " + tip + "\n"
			}
			if err != nil || json.Unmarshal(out, &result) != nil || result.Final != "finished" || len(result.Calls) != 1 || result.Calls[0].Status != wantStatus || diag.String() != wantDiagnostic || !slices.Equal(result.Notices, notices) {
				t.Fatalf("err=%v stdout=%s stderr=%q", err, out, diag.String())
			}
		})
	}
}
