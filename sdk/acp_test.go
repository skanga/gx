package sdk_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"gx/sdk"
)

func TestHostKernelIsSeparateFromEditorSessions(t *testing.T) {
	opts := sdk.Options{Workspace: t.TempDir(), StateDir: t.TempDir(), Model: "fixture", APIKey: "fixture"}
	const frames = `{"id":1,"method":"initialize","params":{"protocolVersion":1,"clientCapabilities":{"libfx":{"instructions":"Keep replies short."}}}}
{"id":2,"method":"libfx/new","params":{"sessionId":"host-1"}}
{"id":3,"method":"libfx/new","params":{"sessionId":"V2"}}
{"id":4,"method":"libfx/checkpoint","params":{"sessionId":"host-1"}}
{"id":5,"method":"session/list","params":{}}
{"id":6,"method":"session/remove","params":{"sessionId":"host-1"}}
`
	var out bytes.Buffer
	if err := sdk.ServeACP(context.Background(), strings.NewReader(frames), &out, opts); err != nil {
		t.Fatal(err)
	}
	d := json.NewDecoder(&out)
	for id, code := range []int{0, 0, -32602, 0, 0, -32601} {
		var reply struct {
			ID     int
			Result struct {
				SessionID  string
				Checkpoint []byte
				Sessions   []any
			}
			Error struct{ Code int }
		}
		if err := d.Decode(&reply); err != nil || reply.ID != id+1 || reply.Error.Code != code {
			t.Fatal(id, err, reply)
		}
		switch reply.ID {
		case 2:
			if reply.Result.SessionID != "host-1" {
				t.Fatal(reply)
			}
		case 4:
			if !bytes.HasPrefix(reply.Result.Checkpoint, []byte("FXCP")) {
				t.Fatal("invalid request displaced active kernel")
			}
		case 5:
			if reply.Result.Sessions == nil || len(reply.Result.Sessions) != 0 {
				t.Fatal("kernel leaked into catalog")
			}
		}
	}
	if err := d.Decode(new(any)); err != io.EOF {
		t.Fatal("extra reply", err)
	}
}
