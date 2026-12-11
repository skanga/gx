package runner

import (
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
	"path/filepath"
	"strings"
	"time"

	"gx/internal/gateway"
	"gx/internal/jsonwire"
)

// sandboxSession is the persistent sandbox.json record shared by runs of one repository.
type sandboxSession struct {
	Name      string `json:"name"`
	ID        string `json:"session_id"`
	Expires   *int64 `json:"expires_at_ms"`
	VCPUs     int    `json:"vcpus"`
	Requested *int   `json:"vcpus_requested"`
}

func (s sandboxSession) valid(name string) bool {
	return s.Name == name && boundedName(s.ID, 128) && s.ID != "." && s.ID != ".." && s.Expires != nil && *s.Expires >= 0 && s.VCPUs >= 1 && s.VCPUs <= 1024 && (s.Requested == nil || *s.Requested >= 1 && *s.Requested <= 1024)
}

type persistentSandbox struct {
	login         vercelLogin
	team, project string
	vcpus         int
	dir           *os.File
}

type sandboxStatus struct {
	code   int
	detail string
	size   bool
}

func (e *sandboxStatus) Error() string {
	if e.code == 401 || e.code == 403 {
		return fmt.Sprintf("Vercel rejected the login (%d). Run `vercel whoami` or `vercel login`.", e.code)
	}
	return fmt.Sprintf("the Vercel sandbox could not start: %d %s", e.code, e.detail)
}

// establish reuses an unexpired session and atomically saves each new session ID.
// Callers doing a file sync use withSession to hold the lock through the upload.
func (s persistentSandbox) establish(ctx context.Context, now time.Time) (sandboxSession, bool, error) {
	name := "fx-" + filepath.Base(s.dir.Name())
	raw, err := readBounded(filepath.Join(s.dir.Name(), "sandbox.json"), 16<<10)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return sandboxSession{}, false, err
	}
	var state sandboxSession
	saved := jsonwire.Valid(raw) && jsonwire.ValidWithinDepth(string(raw), 8) && json.Unmarshal(raw, &state) == nil && state.valid(name)
	if saved && *state.Expires > now.UnixMilli() {
		return state, false, nil
	}
	var created bool
	if saved {
		state, created, err = s.resumeOrCreate(ctx, name)
	} else {
		state, err = s.call(ctx, name, true)
		created = err == nil
		var failure *sandboxStatus
		if errors.As(err, &failure) {
			switch {
			case failure.code == 409:
				state, created, err = s.resumeOrCreate(ctx, name)
			case failure.code == 400 && !failure.size:
				state, err = s.call(ctx, name, false)
				if isSandboxStatus(err, 404) {
					err = failure
				}
			}
		}
	}
	if err != nil {
		return sandboxSession{}, false, err
	}
	return state, created, s.saveSession(state)
}

func (s persistentSandbox) saveSession(state sandboxSession) error {
	data, err := json.Marshal(state)
	if err != nil {
		return err
	}
	return replaceRecord(s.dir, "sandbox.json", data)
}

// withSession serializes creation, recovery, and the file push for this
// repository. The user command executes after this synchronization finishes.
func (s persistentSandbox) withSession(ctx context.Context, report *syncReport, syncFiles func(sandboxSession, bool) error) (sandboxSession, error) {
	lock, err := lockRunnerFile(ctx, s.dir, "lock")
	if err != nil {
		return sandboxSession{}, err
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return sandboxSession{}, err
	}
	report.JournalSetAside, err = s.foldBackJournal()
	if err != nil {
		return sandboxSession{}, err
	}
	state, created, err := s.establish(ctx, time.Now())
	if err != nil {
		return sandboxSession{}, err
	}
	if err = syncFiles(state, created); err != nil {
		return sandboxSession{}, err
	}
	return state, nil
}

func isSandboxStatus(err error, code int) bool {
	var failure *sandboxStatus
	return errors.As(err, &failure) && failure.code == code
}

func (s persistentSandbox) resumeOrCreate(ctx context.Context, name string) (sandboxSession, bool, error) {
	state, err := s.call(ctx, name, false)
	if !isSandboxStatus(err, 404) {
		return state, false, err
	}
	state, err = s.call(ctx, name, true)
	return state, err == nil, err
}

func (s persistentSandbox) call(ctx context.Context, name string, create bool) (sandboxSession, error) {
	team := url.QueryEscape(s.team)
	path := "/v2/sandboxes/" + url.PathEscape(name) + "?projectId=" + url.QueryEscape(s.project) + "&resume=true&teamId=" + team
	if create {
		return s.createSandbox(ctx, name, nil)
	}
	return s.sessionRequest(ctx, name, "resume", http.MethodGet, path, nil)
}

func (s persistentSandbox) createSandbox(ctx context.Context, name string, network *sandboxNetwork) (sandboxSession, error) {
	request := map[string]any{"name": name, "projectId": s.project, "persistent": network == nil, "timeout": 2700000}
	if network != nil {
		request["networkPolicy"] = network
	}
	if s.vcpus != 0 {
		request["resources"] = map[string]int{"vcpus": s.vcpus}
	}
	data, err := json.Marshal(request)
	if err != nil {
		return sandboxSession{}, err
	}
	return s.sessionRequest(ctx, name, "create", http.MethodPost, "/v3/sandboxes?teamId="+url.QueryEscape(s.team), bytes.NewReader(data))
}

func (s persistentSandbox) sessionRequest(ctx context.Context, name, step, method, path string, body io.Reader) (sandboxSession, error) {
	resp, err := s.login.send(ctx, method, path, body)
	if err != nil {
		return sandboxSession{}, fmt.Errorf("the Vercel sandbox could not start: %w", err)
	}
	defer resp.Body.Close()
	const limit = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(raw) > limit {
		return sandboxSession{}, errors.New("the Vercel sandbox could not start: could not read the reply")
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		detail := "no detail"
		var problem struct{ Error struct{ Message string } }
		if json.Unmarshal(raw, &problem) == nil && len(problem.Error.Message) > 0 && len(problem.Error.Message) <= 256 {
			message := problem.Error.Message
			if s.login.token != "" {
				message = strings.ReplaceAll(message, s.login.token, "[redacted]")
			}
			detail = gateway.SafeLine(message)
		}
		size := resp.StatusCode == 400 && (bytes.Contains(raw, []byte("vcpus")) || bytes.Contains(raw, []byte("resources")))
		if size {
			detail = "vcpus: " + detail
		}
		return sandboxSession{}, &sandboxStatus{resp.StatusCode, detail, size}
	}
	var reply struct {
		Sandbox struct {
			VCPUs   int
			Expires *int64 `json:"expiresAt"`
		}
		Session struct {
			ID      string
			Started *int64 `json:"startedAt"`
			Timeout *int64
		}
	}
	bad := fmt.Errorf("the Vercel sandbox could not start: %d %s: the answer is malformed", resp.StatusCode, step)
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 10000) || json.Unmarshal(raw, &reply) != nil {
		return sandboxSession{}, bad
	}
	expires := reply.Sandbox.Expires
	if expires == nil {
		start, timeout := reply.Session.Started, reply.Session.Timeout
		if start == nil || timeout == nil || *timeout < 0 || *start < 0 || *start > math.MaxInt64-*timeout {
			return sandboxSession{}, bad
		}
		end := *start + *timeout
		expires = &end
	}
	state := sandboxSession{Name: name, ID: reply.Session.ID, Expires: expires, VCPUs: reply.Sandbox.VCPUs}
	if !state.valid(name) {
		return sandboxSession{}, bad
	}
	return state, nil
}

// A resumed sandbox can keep its old resources until the next session.
// Remember an acknowledged request so each command doesn't PATCH it again.
func (s persistentSandbox) applySize(ctx context.Context, state *sandboxSession) (string, error) {
	wanted := s.vcpus
	switch {
	case wanted == 0:
		return "", nil
	case wanted == state.VCPUs:
		if state.Requested == nil {
			return "", nil
		}
		state.Requested = nil
		return "", s.saveSession(*state)
	case state.Requested != nil && *state.Requested == wanted:
		return "", nil
	}
	endpoint := "/v2/sandboxes/" + url.PathEscape(state.Name) + "?projectId=" + url.QueryEscape(s.project) + "&teamId=" + url.QueryEscape(s.team)
	body, err := json.Marshal(map[string]any{"resources": map[string]int{"vcpus": wanted, "memory": wanted * 2048}})
	if err != nil {
		return "", err
	}
	failure := func(detail string) (string, error) {
		return fmt.Sprintf("could not change the sandbox size to %d: %s", wanted, detail), nil
	}
	resp, err := s.login.send(ctx, http.MethodPatch, endpoint, bytes.NewReader(body))
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return failure(err.Error())
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 401, 403, 404, 410:
		return "", &sandboxStatus{code: resp.StatusCode, detail: "the sandbox size change was refused"}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return failure(fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
	if err != nil {
		return failure("the reply could not be read")
	}
	var reply struct {
		Sandbox struct {
			VCPUs   int
			Expires *int64 `json:"expiresAt"`
		}
	}
	if len(raw) > 256<<10 || !jsonwire.Valid(raw) || json.Unmarshal(raw, &reply) != nil || reply.Sandbox.VCPUs < 1 || reply.Sandbox.VCPUs > 1024 || reply.Sandbox.Expires != nil && *reply.Sandbox.Expires < 0 {
		return failure("the reply was malformed")
	}
	state.VCPUs = reply.Sandbox.VCPUs
	if reply.Sandbox.Expires != nil {
		state.Expires = reply.Sandbox.Expires
	}
	note := ""
	state.Requested = nil
	if wanted != state.VCPUs {
		state.Requested = &wanted
		note = fmt.Sprintf("vcpus %d applies from the next session of this repository's sandbox; it now has %d", wanted, state.VCPUs)
	}
	return note, s.saveSession(*state)
}
