package provider

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

// Copilot CLI owns the subscription credential. Each provider request uses
// a fresh SDK protocol v4 process, so sessions and concurrent agents cannot
// accidentally share a workspace, tool set or conversation.
type copilotRPC struct {
	in   io.Writer
	out  *bufio.Reader
	next int
	dir  string
}

type copilotFrame struct {
	ID     int
	Method string
	Result json.RawMessage
	Error  *struct{ Code int }
	Params struct {
		SessionID string
		Event     struct {
			Type string
			Data json.RawMessage
		}
	}
}

const copilotInstall = "install GitHub Copilot CLI on PATH, then run gx login copilot"

var ErrCopilotLogin = errors.New("sign in with GitHub Copilot using gx login copilot")

func withCopilot(ctx context.Context, run func(*copilotRPC) error) error {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	dir, err := os.MkdirTemp("", "gx-copilot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	cmd := exec.CommandContext(ctx, "copilot", "--headless", "--stdio", "--no-auto-update", "--disable-builtin-mcps", "--no-custom-instructions")
	cmd.Dir = dir
	in, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	defer out.Close()
	if err = cmd.Start(); err != nil {
		return fmt.Errorf("%s: %w", copilotInstall, err)
	}
	defer func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	}()
	rpc := &copilotRPC{in: in, out: bufio.NewReader(out), dir: dir}
	err = rpc.connect()
	if err == nil {
		err = run(rpc)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return err
}

func (r *copilotRPC) read() (copilotFrame, error) {
	var msg copilotFrame
	size := -1
	for i := 0; ; i++ {
		line, err := r.out.ReadSlice('\n')
		if err != nil || i > 16 {
			return msg, errors.New("Copilot CLI closed or sent an invalid SDK header")
		}
		h := strings.TrimSpace(string(line))
		if h == "" {
			break
		}
		k, v, _ := strings.Cut(h, ":")
		if strings.EqualFold(k, "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if size != -1 || err != nil || n <= 0 || n > 16<<20 {
				return msg, errors.New("invalid Copilot SDK frame length")
			}
			size = n
		}
	}
	if size < 1 {
		return msg, errors.New("missing Copilot SDK frame length")
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(r.out, data); err != nil {
		return msg, fmt.Errorf("reading Copilot SDK response: %w", err)
	}
	if !jsonwire.Valid(data) || json.Unmarshal(data, &msg) != nil {
		return msg, errors.New("invalid Copilot SDK response")
	}
	if msg.Method != "" && msg.ID != 0 {
		return msg, errors.New("Copilot requested an unsupported host action")
	}
	return msg, nil
}

func (r *copilotRPC) send(method string, params object) error {
	r.next++
	b, err := json.Marshal(object{"jsonrpc": "2.0", "method": method, "params": params, "id": r.next})
	if err != nil {
		return err
	}
	if _, err = fmt.Fprintf(r.in, "Content-Length: %d\r\n\r\n", len(b)); err != nil {
		return err
	}
	_, err = r.in.Write(b)
	return err
}

func (r *copilotRPC) call(method string, params object, result any) error {
	if err := r.send(method, params); err != nil {
		return err
	}
	for {
		f, err := r.read()
		if err != nil {
			return err
		}
		if f.Method != "" {
			continue
		}
		if f.ID != r.next {
			return errors.New("unexpected Copilot SDK response ID")
		}
		if f.Error != nil {
			return fmt.Errorf("Copilot %s failed (code %d)", method, f.Error.Code)
		}
		return json.Unmarshal(f.Result, result)
	}
}

func (r *copilotRPC) connect() error {
	var info struct {
		OK              bool
		ProtocolVersion int
	}
	if err := r.call("connect", object{}, &info); err != nil {
		return err
	}
	if !info.OK || info.ProtocolVersion != 4 {
		return errors.New("gx requires GitHub Copilot CLI with SDK protocol v4")
	}
	var auth struct{ IsAuthenticated bool }
	if err := r.call("auth.getStatus", object{}, &auth); err != nil {
		return err
	}
	if !auth.IsAuthenticated {
		return ErrCopilotLogin
	}
	return nil
}

func copilotModels(ctx context.Context) ([]CatalogModel, error) {
	rows := []CatalogModel{{ID: "auto", Source: "copilot"}}
	err := withCopilot(ctx, func(r *copilotRPC) error {
		var result struct {
			Models []struct {
				ID, Name string
				Policy   *struct{ State string }
			}
		}
		if err := r.call("models.list", object{}, &result); err != nil {
			return err
		}
		seen := map[string]bool{"auto": true}
		for _, m := range result.Models {
			if seen[m.ID] || !model.ValidModelID(m.ID) || m.Policy != nil && m.Policy.State == "disabled" {
				continue
			}
			seen[m.ID] = true
			rows = append(rows, CatalogModel{ID: m.ID, DisplayName: m.Name, Source: "copilot"})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}
