package provider

import (
	"encoding/json"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/session"
)

func TestFXCheckpointRequestAfterResume(t *testing.T) {
	for _, tc := range []struct{ name, text, part string }{
		{"openai/gpt-6.1-sol", "", `{"type":"custom","kind":"openai.compaction","providerOptions":{"openai":{"itemId":"opaque-id","encryptedContent":"sealed-value"}}}`},
		{"anthropic/claude-fable-5.2", "résumé", `{"type":"text","offset":0,"length":8,"providerOptions":{"anthropic":{"type":"compaction","signature":"opaque-id"}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, repo := t.TempDir(), t.TempDir()
			const id = "journal12345"
			dir := filepath.Join(root, "sessions", "v2", id)
			if err := os.MkdirAll(dir, 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "lock"), nil, 0600); err != nil {
				t.Fatal(err)
			}
			var lines strings.Builder
			seq := 0
			jsonText := func(value any) string {
				raw, err := json.Marshal(value)
				if err != nil {
					t.Fatal(err)
				}
				return string(raw)
			}
			record := func(body string) {
				seq++
				prefix := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, seq, seq, body)
				fmt.Fprintf(&lines, "%s,\"crc\":\"%08x\"}\n", prefix, crc32.Checksum([]byte(prefix), crc32.MakeTable(crc32.Castagnoli)))
			}
			record(fmt.Sprintf(`"kind":"session_created","role":"root","host":"app","workspace":%s,"id":%q`, jsonText(repo), id))
			record(fmt.Sprintf(`"kind":"set","key":"prefs","value":{"model":%s,"effort":"auto","fast_mode":false}`, jsonText(tc.name)))
			turn := func(n int, marker string) {
				record(fmt.Sprintf(`"kind":"turn_started","turn":%d`, n))
				item := func(name string, data any) {
					record(fmt.Sprintf(`"kind":"item","turn":%d,"type":%q,"data":%s`, n, name, jsonText(data)))
				}
				item("user", object{"text": "question " + marker, "images": []string{}})
				const text = "déjà"
				parts := fmt.Sprintf(`[{"type":"reasoning","text":"thought-%s"},{"type":"text","offset":0,"length":6}]`, marker)
				item("assistant", object{"text": text, "provider_replay": object{"source": object{"provider": "gateway", "model": "other-model"}, "parts_json": parts}})
				item("turn_end", object{"files": []string{}})
				record(fmt.Sprintf(`"kind":"turn_committed","turn":%d`, n))
			}
			turn(1, "before")
			summary := "fx-compactor-v1\n" + jsonText(object{"earlier": "portable record", "provider": object{"provider": "gateway", "model": tc.name, "text": tc.text, "parts_json": "[" + tc.part + "]", "runtime_context": []string{"frozen rules", "saved context"}, "reasoning_anchor": "medium", "kept_turns": 1}})
			record(`"kind":"compacted","data":` + jsonText(object{"summary": summary, "removed_turn_count": 0, "compaction_count": 1, "keep_from_turn": 1}))
			turn(2, "after")
			if err := os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(lines.String()), 0600); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				s, err := session.OpenID(root, repo, id)
				if err != nil {
					t.Fatal(err)
				}
				history := s.ContextMessages()
				base, err := s.PrepareRuntimeContext("")
				if err != nil || base != "frozen rules\n\nsaved context" {
					t.Fatalf("runtime base %q: %v", base, err)
				}
				if err = s.Close(); err != nil {
					t.Fatal(err)
				}
				if len(history) != 5 || history[0].Gateway == nil || history[0].Gateway.ReasoningAnchor != "medium" {
					t.Fatalf("history: %+v", history)
				}
				for _, route := range []struct {
					protocol, name string
					sealed, late   bool
				}{{"gateway", tc.name, true, false}, {"gateway", "other-model", false, true}, {"chat", tc.name, false, false}} {
					c := Client{Protocol: route.protocol}
					body, err := c.buildRequest(route.name, "", "", history, nil, nil)
					if err != nil {
						t.Fatal(err)
					}
					wire := jsonText(body)
					if strings.Contains(wire, "thought-before") || strings.Contains(wire, "opaque-id") != route.sealed || strings.Contains(wire, "portable record") == route.sealed || strings.Contains(wire, "thought-after") != route.late || strings.Contains(wire, `"offset"`) {
						t.Fatalf("route %s/%s: %s", route.protocol, route.name, wire)
					}
					if route.sealed && tc.text != "" && !strings.Contains(wire, tc.text) {
						t.Fatal(wire)
					}
					if !route.sealed && strings.Count(wire, `\u003ccompacted_conversation\u003e`) != 1 {
						t.Fatal(wire)
					}
				}
			}
		})
	}
}
