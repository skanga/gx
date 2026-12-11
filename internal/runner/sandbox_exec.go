package runner

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"gx/internal/jsonwire"
)

const cwdRefused = "fx: did not run: the sandbox could not prepare the cwd"
const sandboxWrapper = `for f in .git/fx-delete-*; do [ -f "$f" ] || continue; { xargs -0 rm -f -- < "$f" && rm -f "$f"; } || echo "fx: could not apply $f" >&2; done; mkdir -p "$2" && touch "$1" && sleep 0.05 && cd "$2" || { echo '` + cwdRefused + `' >&2; exit 125; }; exec bash -c "$3"`

var errUnknownExit = errors.New("the remote command result is unknown")
var errCwdRefused = errors.New(cwdRefused)

var errStoppedBeforeSend = errors.New("stopped before the command was sent")

// The transport may still be dialing when an interrupt arrives. Once it has
// started reading the body, let it finish so we can receive the command ID
// and ask the service to stop it.
type commandUpload struct {
	ctx   context.Context
	body  *bytes.Reader
	state atomic.Int32
}

const (
	commandWaiting int32 = iota
	commandSending
	commandStopped
)

func (u *commandUpload) Read(p []byte) (int, error) {
	if u.ctx.Err() != nil {
		u.state.CompareAndSwap(commandWaiting, commandStopped)
	}
	u.state.CompareAndSwap(commandWaiting, commandSending)
	if u.state.Load() == commandStopped {
		return 0, errStoppedBeforeSend
	}
	return u.body.Read(p)
}

type commandResult struct {
	ID        string
	Code      int
	Confirmed bool // A valid remote exit was observed, including after an interrupt.
}

type commandStream struct {
	commandResult
	sinks   [2]io.Writer
	written [2]int64
	refused bool
	onID    func(string)
}

func (s *commandStream) read(r io.Reader) error {
	skip := s.written // Each connection starts its replay at byte zero on both streams.
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), (256<<10)+1)
	for scan.Scan() {
		var event struct {
			Command *struct {
				ID       string
				ExitCode *int64
			}
			Stream string
			Data   *string
		}
		raw := scan.Bytes()
		if !jsonwire.Valid(raw) || json.Unmarshal(raw, &event) != nil {
			return errUnknownExit
		}
		if cmd := event.Command; cmd != nil {
			if !boundedName(cmd.ID, 256) || cmd.ID == "." || cmd.ID == ".." || (s.ID != "" && s.ID != cmd.ID) {
				return errUnknownExit
			}
			if s.ID == "" {
				s.ID = cmd.ID
				s.onID(cmd.ID)
			}
			if cmd.ExitCode != nil {
				if *cmd.ExitCode < 0 || *cmd.ExitCode > 255 {
					return errUnknownExit
				}
				s.Code = int(*cmd.ExitCode)
				s.Confirmed = true
				return nil
			}
			continue
		}
		if event.Data == nil {
			return errUnknownExit
		}
		i := 0
		switch event.Stream {
		case "stderr":
			i = 1
			if strings.Contains(*event.Data, cwdRefused) {
				s.refused = true
			}
		case "stdout":
		default:
			return errUnknownExit
		}
		data := *event.Data
		n := min(int64(len(data)), skip[i])
		skip[i] -= n
		if n < int64(len(data)) {
			_, _ = io.WriteString(s.sinks[i], data[n:])
			s.written[i] += int64(len(data)) - n
		}
	}
	return scan.Err()
}

func (run builtinRun) commandBody(runID string) ([]byte, int64, error) {
	ms := func(key string) (int64, error) {
		return strconv.ParseInt(strings.ReplaceAll(run.flags[key], "_", ""), 10, 64)
	}
	grace, err := ms("--grace-ms")
	if err != nil || grace < 0 || !lowerHex(runID, 16) {
		return nil, 0, errors.New("invalid remote command arguments")
	}
	timeout := int64(18_000_000)
	if run.flags["--timeout-ms"] != "" {
		n, err := ms("--timeout-ms")
		if err != nil || n < 1 || n > math.MaxInt64-grace {
			return nil, 0, errors.New("invalid command timeout")
		}
		timeout = n + grace
	}
	env := map[string]string{}
	for _, name := range run.env {
		if v, ok := os.LookupEnv(name); ok {
			env[name] = v
		}
	}
	root := sandboxPath(run.flags["--root"])
	body, err := json.Marshal(map[string]any{
		"command": "bash", "cwd": root, "env": env, "wait": true, "logs": true, "timeout": timeout,
		"args": []string{"-c", sandboxWrapper, "fx", path.Join(root, ".git/fx-stamp-"+runID), sandboxPath(run.flags["--cwd"]), run.command},
	})
	return body, grace, err
}

// executeCommand posts the user command once. After a disconnect only reads
// against the known command ID can resolve its outcome.
func (s persistentSandbox) executeCommand(ctx context.Context, session sandboxSession, run builtinRun, runID string, stdout, stderr io.Writer) (commandResult, error) {
	body, grace, err := run.commandBody(runID)
	if err != nil {
		return commandResult{Code: 125}, err
	}
	if ctx.Err() != nil {
		return commandResult{Code: 143}, errors.Join(errStoppedBeforeSend, ctx.Err())
	}
	base := "/v2/sandboxes/sessions/" + url.PathEscape(session.ID) + "/cmd"
	query := "teamId=" + url.QueryEscape(s.team)
	readCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	ids := make(chan string, 1)
	watched := make(chan commandWatchResult, 1)
	st := commandStream{commandResult: commandResult{Code: 255}, sinks: [2]io.Writer{stdout, stderr}, onID: func(id string) { ids <- id }}
	go func() {
		watched <- s.watchCommand(ctx, readCtx, cancel, base, query, ids, grace, 20*time.Minute)
	}()
	upload := commandUpload{ctx: ctx, body: bytes.NewReader(body)}
	stop := context.AfterFunc(ctx, func() {
		if upload.state.CompareAndSwap(commandWaiting, commandStopped) {
			cancel()
		}
	})
	err = s.streamCommand(readCtx, base, query, &upload, int64(len(body)), &st)
	stop()
	cancel()
	watch := <-watched
	if watch.warning != "" {
		fmt.Fprintf(stderr, "gx: could not extend the sandbox time limit: %s; the run continued\n", watch.warning)
	}
	if watch.gone != nil {
		return st.commandResult, watch.gone
	}
	if ctx.Err() != nil {
		st.Code = 143
		if upload.state.Load() != commandSending && st.ID == "" {
			return st.commandResult, errors.Join(errStoppedBeforeSend, ctx.Err())
		}
		return st.commandResult, ctx.Err()
	}
	if st.Confirmed && st.Code == 125 && st.refused {
		return st.commandResult, errCwdRefused
	}
	return st.commandResult, err
}

type commandWatchResult struct {
	warning string
	gone    error
}

func (s persistentSandbox) watchCommand(ctx, readCtx context.Context, cancel context.CancelFunc, base, query string, ids <-chan string, grace int64, interval time.Duration) (result commandWatchResult) {
	timer := time.NewTimer(30 * time.Second)
	defer timer.Stop()
	var id string
	select {
	case <-readCtx.Done():
		return
	case <-timer.C:
		cancel()
		return
	case id = <-ids:
	case <-ctx.Done():
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	extendCtx, stopExtend := context.WithCancel(readCtx)
	detach := context.AfterFunc(ctx, stopExtend)
	defer func() { detach(); stopExtend() }()
	for ctx.Err() == nil {
		select {
		case <-readCtx.Done():
			return
		case <-ctx.Done():
		case <-ticker.C:
			p := strings.TrimSuffix(base, "/cmd") + "/extend-timeout?" + query
			resp, err := s.login.send(extendCtx, http.MethodPost, p, strings.NewReader(`{"duration":1800000}`))
			if extendCtx.Err() != nil {
				if resp != nil {
					resp.Body.Close()
				}
				continue
			}
			if err == nil {
				resp.Body.Close()
				switch resp.StatusCode {
				case 404, 410:
					result.gone = &sandboxStatus{code: resp.StatusCode, detail: "the sandbox session ended"}
					cancel()
					return
				default:
					if resp.StatusCode < 200 || resp.StatusCode >= 300 {
						err = fmt.Errorf("HTTP %d", resp.StatusCode)
					}
				}
			}
			if err != nil && result.warning == "" {
				result.warning = err.Error()
			}
		}
	}
	quarter := time.Duration(min(max(grace-200, 0), math.MaxInt64/int64(time.Millisecond))) * time.Millisecond / 4
	if id == "" {
		select {
		case id = <-ids:
		case <-readCtx.Done():
			return
		case <-time.After(quarter):
			cancel()
			return
		}
	}
	for _, signal := range []string{"15", "9"} {
		killCtx, stop := context.WithTimeout(readCtx, max(quarter, time.Millisecond))
		resp, _ := s.login.send(killCtx, http.MethodPost, base+"/"+url.PathEscape(id)+"/kill?"+query, strings.NewReader(`{"signal":`+signal+`}`))
		if resp != nil {
			resp.Body.Close()
		}
		stop()
		select {
		case <-readCtx.Done():
			return
		case <-time.After(quarter):
		}
	}
	cancel()
	return
}

func (s persistentSandbox) streamCommand(ctx context.Context, base, query string, body *commandUpload, length int64, st *commandStream) error {
	resp, err := s.login.sendRequest(ctx, http.MethodPost, base+"?"+query, body, http.Header{"Content-Type": {"application/json"}}, length, 0)
	if err != nil {
		if body.state.Load() != commandSending {
			st.Code = 125
			return fmt.Errorf("sending the command failed: %w", err)
		}
		return errUnknownExit
	}
	if resp.StatusCode != 200 {
		resp.Body.Close()
		switch resp.StatusCode {
		case 401, 403, 404, 410:
			st.Code = 125
			return &sandboxStatus{code: resp.StatusCode, detail: "the command was refused"}
		}
		return errUnknownExit
	}
	_ = st.read(resp.Body)
	resp.Body.Close()
	if st.Confirmed {
		return nil
	}
	if st.ID == "" {
		return errUnknownExit
	}
	cmdPath := base + "/" + url.PathEscape(st.ID)
	for failures := 0; failures < 3 && ctx.Err() == nil; {
		failures++
		logs, err := s.login.sendWithTimeout(ctx, "GET", cmdPath+"/logs?"+query, nil, 0)
		if err == nil {
			status := logs.StatusCode
			if status == 200 {
				err = st.read(logs.Body)
			}
			logs.Body.Close()
			if status == 404 || status == 410 {
				return &sandboxStatus{code: status, detail: "the sandbox session ended"}
			}
			if st.Confirmed {
				return nil
			}
			if status == 200 && err == nil {
				code, ok := s.waitCommand(ctx, cmdPath+"?wait=true&"+query)
				if ok {
					if code != nil {
						st.Code = int(*code)
						st.Confirmed = true
						return nil
					}
					failures = 0
				}
			}
		}
		if failures < 3 {
			select {
			case <-ctx.Done():
				return errUnknownExit
			case <-time.After(time.Second):
			}
		}
	}
	return errUnknownExit
}

func (s persistentSandbox) waitCommand(ctx context.Context, p string) (*int64, bool) {
	resp, err := s.login.sendWithTimeout(ctx, http.MethodGet, p, nil, 0)
	if err != nil {
		return nil, false
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, false
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (16<<10)+1))
	var reply struct{ Command *struct{ ExitCode *int64 } }
	if err != nil || len(raw) > 16<<10 || !jsonwire.Valid(raw) || json.Unmarshal(raw, &reply) != nil || reply.Command == nil {
		return nil, false
	}
	code := reply.Command.ExitCode
	return code, code == nil || (*code >= 0 && *code <= 255)
}
