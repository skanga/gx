package runner

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

//go:embed sandbox_back.sh
var backScriptSource string

type backStamp struct {
	name        string
	hasBaseline bool
}

func backArgs(runID string, pending []backStamp, spent []string) ([]string, error) {
	if !lowerHex(runID, 16) {
		return nil, errors.New("invalid run ID")
	}
	script := strings.NewReplacer("@@MAX_FILES@@", strconv.Itoa(backMaxFiles), "@@MAX_BYTES@@", strconv.Itoa(backMaxBytes), "@@MAX_FILE_BYTES@@", strconv.Itoa(backMaxBytes)).Replace(backScriptSource)
	args := []string{"-c", script, "fx", "fx-stamp-" + runID, strconv.Itoa(len(pending)), strconv.Itoa(len(spent))}
	valid := func(name string) bool { id, ok := strings.CutPrefix(name, "fx-stamp-"); return ok && lowerHex(id, 16) }
	for _, name := range spent {
		if !valid(name) {
			return nil, errors.New("invalid spent stamp")
		}
		args = append(args, name)
	}
	for _, stamp := range pending {
		if !valid(stamp.name) {
			return nil, errors.New("invalid pending stamp")
		}
		prefix := "n"
		if stamp.hasBaseline {
			prefix = "b"
		}
		args = append(args, prefix+stamp.name)
	}
	return args, nil
}

// commandStream treats a closed display sink as nonfatal. A file transfer
// must retain any write error and refuse to apply incomplete output.
type backSink struct {
	w    io.Writer
	left int64
	err  error
}

func (s *backSink) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	if int64(len(p)) > s.left {
		s.err = errors.New("returned workspace response exceeded its size limit")
		return 0, s.err
	}
	n, err := s.w.Write(p)
	s.left -= int64(n)
	s.err = err
	return n, err
}

type backNotes struct {
	invalid                                   backSkips
	Root                                      string
	Missing, Covered, Skipped, Deferred, Gone []string
	Dropped, Linked                           int
}

func decodeBackName(s string) (string, bool) {
	var out strings.Builder
	for len(s) > 0 {
		i := strings.IndexByte(s, '\\')
		if i < 0 {
			out.WriteString(s)
			break
		}
		out.WriteString(s[:i])
		s = s[i+1:]
		if s == "" {
			return "", false
		}
		switch s[0] {
		case '\\':
			out.WriteByte('\\')
		case 'n':
			out.WriteByte('\n')
		case 'r':
			out.WriteByte('\r')
		default:
			return "", false
		}
		s = s[1:]
	}
	return strings.TrimPrefix(out.String(), "./"), true
}

func parseBackNotes(raw string) backNotes {
	var n backNotes
	for _, line := range strings.Split(raw, "\n") {
		key, value, _ := strings.Cut(line, " ")
		if value == "" {
			continue
		}
		switch key {
		case "root", "covered", "missing":
			id, ok := strings.CutPrefix(value, "fx-stamp-")
			if !ok || !lowerHex(id, 16) {
				continue
			}
			switch key {
			case "root":
				n.Root = value
			case "covered":
				n.Covered = append(n.Covered, value)
			case "missing":
				n.Missing = append(n.Missing, value)
			}
		case "deferred", "gone":
			name, ok := decodeBackName(value)
			if !ok {
				if key == "deferred" {
					n.invalid.Path++
				}
				continue
			}
			if key == "gone" {
				if validBackName(name) {
					n.Gone = append(n.Gone, name)
				}
			} else if !n.invalid.rejects(name) {
				n.Deferred = append(n.Deferred, name)
			}
		case "skipped":
			if len(value) <= 128 {
				n.Skipped = append(n.Skipped, value)
			}
		case "dropped", "linked":
			v, err := strconv.Atoi(value)
			if err == nil && v >= 0 {
				if key == "linked" {
					n.Linked = v
				} else {
					n.Dropped = v
				}
			}
		}
	}
	return n
}

// Stage the bounded reply privately before changing the checkout. This also
// allows root notes on stderr to arrive after the archive on stdout.
func (s persistentSandbox) fetchBack(ctx context.Context, session sandboxSession, root, runID string, pending []backStamp, spent []string, baselines map[string]map[string]backFile, a backArchive) (backReport, backNotes, error) {
	var report backReport
	var notes backNotes
	args, err := backArgs(runID, pending, spent)
	if err != nil {
		return report, notes, err
	}
	body, err := json.Marshal(map[string]any{"command": "bash", "args": args, "cwd": sandboxPath(root), "wait": true, "logs": true, "env": map[string]string{}})
	if err != nil {
		return report, notes, err
	}
	tmp, err := os.CreateTemp("", "gx-return-*.base64")
	if err != nil {
		return report, notes, err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	p := "/v2/sandboxes/sessions/" + url.PathEscape(session.ID) + "/cmd?teamId=" + url.QueryEscape(s.team)
	resp, err := s.login.sendWithTimeout(ctx, http.MethodPost, p, bytes.NewReader(body), 0)
	if err != nil {
		return report, notes, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return report, notes, &sandboxStatus{code: resp.StatusCode, detail: "the workspace download was refused"}
	}
	var stderr strings.Builder
	out := backSink{w: tmp, left: 112 << 20}
	log := backSink{w: &stderr, left: 16 << 20}
	st := commandStream{sinks: [2]io.Writer{&out, &log}, onID: func(string) {}}
	err = st.read(resp.Body)
	if err = errors.Join(err, out.err, log.err); err != nil {
		return report, notes, err
	}
	if !st.Confirmed || st.Code != 0 {
		return report, notes, fmt.Errorf("workspace download did not finish successfully (confirmed %t, exit %d)", st.Confirmed, st.Code)
	}
	notes = parseBackNotes(stderr.String())
	a.baseline = baselines[notes.Root]
	if _, err := tmp.Seek(0, io.SeekStart); err != nil {
		return report, notes, err
	}
	report, err = a.apply(ctx, base64.NewDecoder(base64.StdEncoding, tmp))
	report.Kind += notes.Linked
	report.Path += notes.invalid.Path
	report.Git += notes.invalid.Git
	return report, notes, err
}
