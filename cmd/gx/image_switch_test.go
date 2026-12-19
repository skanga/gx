package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type imageSwitchGateway struct{ step int }

func (g *imageSwitchGateway) RoundTrip(r *http.Request) (*http.Response, error) {
	response := func(data string) *http.Response {
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(data))}
	}
	if r.URL.Path == "/coding-agent/v1/models" {
		return response(`{"data":[{"id":"text-reader","tags":["tool-use"]},{"id":"google/gemini-2.5-flash","tags":["vision","tool-use"]}]}`), nil
	}
	if r.Method != "POST" {
		return nil, fmt.Errorf("unexpected %s", r.URL.Path)
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if r.Header.Get("ai-language-model-id") == "openai/gpt-5.6-luna" {
		return response("data: {\"type\":\"text-delta\",\"delta\":\"Inspect images\"}\n\ndata: {\"type\":\"finish\",\"finishReason\":{\"unified\":\"stop\"}}\n\n"), nil
	}
	g.step++
	phase := os.Getenv("GX_IMAGE_SWITCH")
	file := filepath.Join(os.Getenv("GX_HOME"), fmt.Sprintf("%s-%d.request", phase, g.step))
	if err := os.WriteFile(file, append([]byte(r.Header.Get("ai-language-model-id")+"\n"), raw...), 0600); err != nil {
		return nil, err
	}
	finish := "stop"
	var frame string
	switch {
	case phase == "native" || g.step == 3:
		frame = fmt.Sprintf(`{"type":"text-delta","delta":%q}`, phase+" finished")
	case g.step == 1:
		finish = "tool-calls"
		frame = fmt.Sprintf(`{"type":"tool-call","toolName":"vision","toolCallId":"inspect%s","input":{"image_ids":[%s],"focus":"inspect"}}`, phase, phase)
	case g.step == 2:
		evidence := fmt.Sprintf(`{"images":[{"image_id":%s,"status":"ok","summary":"evidence-%s","visible_text":[],"details":[]}]}`, phase, phase)
		frame = fmt.Sprintf(`{"type":"text-delta","delta":%q}`, evidence)
	default:
		return nil, fmt.Errorf("extra request")
	}
	return response("data: " + frame + "\n\ndata: " + fmt.Sprintf(`{"type":"finish","finishReason":{"unified":%q}}`, finish) + "\n\n"), nil
}

// Port of fx's cold resume test. Each invocation starts a new process and
// loses access to the original image before the following turn.
func TestAskImageModelSwitch(t *testing.T) {
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%v", legacy), func(t *testing.T) { testImageSwitch(t, legacy) })
	}
}

func testImageSwitch(t *testing.T, legacy bool) {
	repo, storage := t.TempDir(), t.TempDir()
	const native = "google/gemini-2.5-flash"
	var id string
	run := func(phase, name, image string) {
		t.Helper()
		args := []string{"-test.run=^TestAskProcess$", "--", "ask", "--json", "--auto"}
		if id != "" {
			args = append(args, "--resume", id)
		}
		if image != "" {
			path := filepath.Join(repo, "private-"+phase+".bin")
			if err := os.WriteFile(path, []byte(decodedPixel(image)), 0600); err != nil {
				t.Fatal(err)
			}
			args = append(args, "--image", path)
			defer func() {
				if err := os.Remove(path); err != nil {
					t.Error(err)
				}
			}()
		}
		cmd := exec.Command(os.Args[0], append(args, "inspect "+phase)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_IMAGE_SWITCH="+phase, "GX_HOME="+storage, "GX_PROVIDER=gateway", "GX_MODEL="+name, "GX_GATEWAY_BASE_URL=http://localhost:8196", "AI_GATEWAY_API_KEY=fixture")
		out, err := cmd.Output()
		var result askResult
		if err != nil || json.Unmarshal(out, &result) != nil || result.Final != phase+" finished" || result.Session == "" || id != "" && result.Session != id {
			t.Fatalf("phase %s: %v %s", phase, err, out)
		}
		id = result.Session
		if phase == "native" {
			if len(result.Calls) != 0 {
				t.Fatal(result.Calls)
			}
		} else if len(result.Calls) != 1 || result.Calls[0].Status != "success" {
			t.Fatal(result.Calls)
		}
	}
	if legacy {
		id = "legacy-zero-image-ids"
		dir := filepath.Join(storage, "sessions", id)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		var history []any
		for i, num := range []int{1, 1, 3, 9} {
			path := filepath.Join(repo, fmt.Sprintf("old-%d.png", i))
			data, mime := pngPixel, "image/png"
			if i == 1 {
				data, mime = gifPixel, "image/gif"
			}
			if err := os.WriteFile(path, []byte(decodedPixel(data)), 0600); err != nil {
				t.Fatal(err)
			}
			im := map[string]any{"path": path, "media_type": mime}
			if num == 3 {
				im["id"] = 3
			}
			prompt := map[string]any{"text": fmt.Sprintf("old %d: [Image #%d]", i, num), "images": []any{im}}
			history = append(history, map[string]any{"kind": "assistant", "user": prompt, "assistant": "old answer"})
		}
		raw, err := json.Marshal(map[string]any{"schema_version": 2, "id": id, "created_at_ms": 1, "updated_at_ms": 2, "workspace_root": repo, "conversation_language": "en", "history_len": len(history), "history": history, "total_input_tokens": 0, "total_output_tokens": 0})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "session.json"), raw, 0600); err != nil {
			t.Fatal(err)
		}
	} else {
		run("1", "text-reader", pngPixel)
	}
	if legacy {
		run("native", native, pngPixel)
		for i := range 4 {
			if err := os.Remove(filepath.Join(repo, fmt.Sprintf("old-%d.png", i))); err != nil {
				t.Fatal(err)
			}
		}
	} else {
		run("native", native, gifPixel)
	}
	run("2", "text-reader", "")
	cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "session", "--id", id, "--json")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_HOME="+storage, "GX_ASK_CHILD=1")
	out, err := cmd.Output()
	earlier := "evidence-1"
	if legacy {
		earlier = "old 1: [Image #2]"
	}
	if err != nil || !strings.Contains(string(out), "evidence-2") || !strings.Contains(string(out), earlier) {
		t.Errorf("session detail %v %.230s", err, out)
	}
	const required = `"toolChoice":{"type":"required"}`
	const vision = `"name":"vision"`
	const file = `"type":"file"`
	check := func(key, name string, want, absent []string) {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(storage, key+".request"))
		if err != nil {
			t.Fatal(err)
		}
		model, body, _ := strings.Cut(string(raw), "\n")
		wantFiles := 0
		if name == native {
			wantFiles = 1
		}
		if key == "native-1" {
			wantFiles = 2
			if legacy {
				wantFiles = 5
			}
		}
		if got := strings.Count(body, file); got != wantFiles {
			t.Errorf("%s: got %d image parts, want %d", key, got, wantFiles)
		}
		if model != name {
			t.Errorf("%s: model %s, want %s", key, model, name)
		}
		for _, s := range want {
			if !strings.Contains(body, s) {
				t.Errorf("%s: missing %s", key, s)
			}
		}
		for _, s := range absent {
			if strings.Contains(body, s) {
				t.Errorf("%s: unexpected %s", key, s)
			}
		}
	}
	if legacy {
		check("native-1", native, []string{"old 1: [Image #2]"}, nil)
		check("2-1", "text-reader", []string{"[Image #3]", "[Image #9]", "[Image #10]"}, []string{repo + "/old-"})
	} else {
		check("1-1", "text-reader", []string{required, "[Image #1]", vision}, []string{file})
		check("1-2", native, []string{file, pngPixel}, nil)
		check("1-3", "text-reader", []string{"evidence-1"}, []string{file})
	}
	check("native-1", native, []string{file, pngPixel, gifPixel}, []string{required, vision, `"toolName":"vision"`, "evidence-1"})
	check("2-1", "text-reader", []string{vision, "[Image #1]", "[Image #2]"}, []string{file, required, "private-1.bin", "private-native.bin"})
	check("2-2", native, []string{file, gifPixel}, []string{pngPixel})
	check("2-3", "text-reader", []string{"evidence-2"}, []string{file})
}
