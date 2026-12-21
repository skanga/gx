package runner

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/gateway"
)

func (s persistentSandbox) extendBeforeCommand(ctx context.Context, session sandboxSession, stderr io.Writer) error {
	if time.Until(time.UnixMilli(*session.Expires)) >= 30*time.Minute {
		return nil
	}
	p := "/v2/sandboxes/sessions/" + url.PathEscape(session.ID) + "/extend-timeout?teamId=" + url.QueryEscape(s.team)
	resp, err := s.login.send(ctx, http.MethodPost, p, strings.NewReader(`{"duration":1800000}`))
	if err == nil {
		resp.Body.Close()
		switch resp.StatusCode {
		case 401, 403, 404, 410:
			return &sandboxStatus{code: resp.StatusCode, detail: "the session extension was refused"}
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			err = fmt.Errorf("HTTP %d", resp.StatusCode)
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		fmt.Fprintf(stderr, "gx: could not extend the sandbox time limit: %s; the run continued\n", gateway.SafeLine(err.Error()))
	}
	return nil
}

// Another call may already have resumed the repository. Only invalidate the
// session whose refusal we observed.
func (s persistentSandbox) expireSession(ctx context.Context, id string) error {
	lock, err := lockRunnerFile(ctx, s.dir, "lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	raw, err := readBounded(filepath.Join(s.dir.Name(), "sandbox.json"), 16<<10)
	if err != nil {
		return err
	}
	var state sandboxSession
	if err := json.Unmarshal(raw, &state); err != nil {
		return err
	}
	if state.ID != id {
		return nil
	}
	var expired int64
	state.Expires = &expired
	return s.saveSession(state)
}

func (r syncReport) writeRecoveryNotes(w io.Writer) {
	if r.ManifestReset {
		fmt.Fprintln(w, "gx: the sync record for this repository could not be read and was reset; all files are sent again")
	}
	if r.JournalSetAside {
		fmt.Fprintln(w, "gx: the sync journal was damaged, so gx set it aside; files from the last bring-back count as changed on this machine")
	}
	if r.PendingCleared > 0 {
		noun := "runs"
		if r.PendingCleared == 1 {
			noun = "run"
		}
		fmt.Fprintf(w, "gx: files from %d earlier stopped %s were not brought back, because the sandbox was replaced or its record was reset\n", r.PendingCleared, noun)
	}
}

func (s persistentSandbox) runRemote(ctx context.Context, run builtinRun, stdout, stderr io.Writer) int {

	var nonce [8]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return refuseRemote(ctx, stderr, err)
	}
	id := hex.EncodeToString(nonce[:])
	root := run.flags["--root"]
	start := time.Now().UnixMilli()
	baseline, err := backBaseline(ctx, root, run.bringBack)
	if err != nil {
		baseline = map[string]backFile{}
	}
	var state sandboxSession
	var result commandResult
	for attempt := 0; ; attempt++ {
		var report syncReport
		state, report, err = s.uploadWorkspace(ctx, root, id, run.include, run.bringBack)
		report.writeRecoveryNotes(stderr)
		if err != nil {
			return refuseRemote(ctx, stderr, err)
		}
		if report.SizeNote != "" {
			fmt.Fprintln(stderr, "gx:", report.SizeNote)
		}
		if !report.Complete {
			fmt.Fprintln(stderr, "gx: the file list was cut short, so nothing was deleted in the sandbox")
		}
		for _, rel := range report.Missing {
			fmt.Fprintf(stderr, "gx: include path %s was not found\n", gateway.SafeLine(rel))
		}
		if err = s.extendBeforeCommand(ctx, state, stderr); err != nil {
			result = commandResult{Code: 125}
		} else {
			if ctx.Err() != nil {
				return refuseRemote(ctx, stderr, ctx.Err())
			}
			result, err = s.executeCommand(ctx, state, run, id, stdout, stderr)
		}
		// Retry once only when the service explicitly refused the command
		// before it started. A lost stream can never trigger another POST.
		if result.Code != 125 || result.Confirmed || !(isSandboxStatus(err, 404) || isSandboxStatus(err, 410)) {
			break
		}
		if expireErr := s.expireSession(ctx, state.ID); expireErr != nil {
			return refuseRemote(ctx, stderr, expireErr)
		}
		if attempt > 0 || report.Recovered {
			break
		}
	}
	pending := func(files map[string]backFile) {
		if e := s.savePendingBack(id, start, files); e != nil {
			fmt.Fprintf(stderr, "gx: could not record the files this run left in the sandbox: %s; the next run may not bring them back\n", gateway.SafeLine(e.Error()))
		}
	}
	if err != nil {
		if result.Code != 125 && !errors.Is(err, errStoppedBeforeSend) {
			pending(nil)
		}
		return reportCommandError(ctx, result, err, stderr)
	}
	report, err := s.returnWorkspace(ctx, state, root, id, run.bringBack, baseline)
	if err != nil {
		fmt.Fprintln(stderr, "gx: did not bring back the files:", gateway.SafeLine(err.Error()))
		pending(baseline)
	} else {
		report.writeNotes(stderr, false)
		fmt.Fprintf(stderr, "gx: ran on remote vercel:%s/%s; %d %s back\n", gateway.SafeLine(run.flags["--team-slug"]), gateway.SafeLine(run.flags["--project-name"]), report.Written, fileNoun(report.Written))
	}
	return result.Code
}
func fileNoun(n int) string {
	if n == 1 {
		return "file"
	}
	return "files"
}

func refuseRemote(ctx context.Context, stderr io.Writer, err error) int {
	if ctx.Err() != nil {
		fmt.Fprintln(stderr, "gx: stopped before the command was sent")
		return 143
	}
	fmt.Fprintln(stderr, "gx: did not run:", gateway.SafeLine(err.Error()))
	return 125
}
func reportCommandError(ctx context.Context, result commandResult, err error, stderr io.Writer) int {
	if errors.Is(err, errStoppedBeforeSend) {
		return refuseRemote(ctx, stderr, err)
	}
	if errors.Is(err, errCwdRefused) {
		return 125
	}
	if result.Code == 125 {
		return refuseRemote(ctx, stderr, err)
	}
	switch {
	case result.Code == 143 && result.Confirmed:
		fmt.Fprintln(stderr, "gx: stopped; the remote command was killed")
	case result.Code == 143:
		fmt.Fprintln(stderr, "gx: stopped; the remote command may still be running")
	case isSandboxStatus(err, 404) || isSandboxStatus(err, 410):
		fmt.Fprintln(stderr, "gx: the sandbox session ended")
	case result.ID != "":
		fmt.Fprintf(stderr, "gx: lost contact with remote command %s; its result is unknown\n", gateway.SafeLine(result.ID))
	default:
		fmt.Fprintln(stderr, "gx: result unknown; the remote command may have run")
	}
	return result.Code
}
