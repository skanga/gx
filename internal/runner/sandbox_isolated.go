package runner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"gx/internal/gateway"
	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

type sandboxNetwork struct {
	Mode    string   `json:"mode"`
	Domains []string `json:"allowedDomains,omitempty"`
}

func isolatedNetwork(profile string, args []string) (sandboxNetwork, error) {
	n := sandboxNetwork{}
	for len(args) > 0 {
		flag := args[0]
		if len(args) >= 2 {
			v := args[1]
			args = args[2:]
			switch flag {
			case "--network":
				if n.Mode == "" {
					if v == "deny-all" || v == "allow-all" {
						n.Mode = v
						continue
					}
					flag = v
				}
			case "--allow-domain":
				if (n.Mode == "" || n.Mode == "custom") && v != "" {
					n.Mode = "custom"
					n.Domains = append(n.Domains, v)
					continue
				}
			}
		}
		return n, fmt.Errorf("profile %s has an unknown argument %s", gateway.SafeLine(profile), gateway.SafeLine(flag))
	}
	if n.Mode == "" {
		n.Mode = "deny-all"
	}
	return n, nil
}

func (s persistentSandbox) deleteIsolated(ctx context.Context, name string) error {
	p := "/v2/sandboxes/" + url.PathEscape(name) + "?projectId=" + url.QueryEscape(s.project) + "&teamId=" + url.QueryEscape(s.team)
	resp, err := s.login.send(ctx, http.MethodDelete, p, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func (s persistentSandbox) sweepIsolated(ctx context.Context, prefix string, now time.Time) {
	q := url.Values{"project": {s.project}, "sortBy": {"name"}, "namePrefix": {prefix}, "teamId": {s.team}}
	for remaining := 200; remaining > 0 && ctx.Err() == nil; {
		resp, err := s.login.send(ctx, http.MethodGet, "/v2/sandboxes?"+q.Encode(), nil)
		if err != nil {
			return
		}
		b, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
		resp.Body.Close()
		var page struct {
			Sandboxes []struct {
				Name, Status string
				Created      *int64 `json:"createdAt"`
			}
			Pagination struct{ Next json.RawMessage }
		}
		if err != nil || resp.StatusCode != 200 || len(b) > 256<<10 || !jsonwire.Valid(b) || json.Unmarshal(b, &page) != nil || len(page.Sandboxes) == 0 {
			return
		}
		for _, v := range page.Sandboxes {
			if remaining == 0 || ctx.Err() != nil {
				return
			}
			remaining--
			suffix, ours := strings.CutPrefix(v.Name, prefix)
			if ours && lowerHex(suffix, 12) && v.Status != "" && v.Status != "running" && v.Created != nil && *v.Created >= 0 && *v.Created < now.Add(-time.Hour).UnixMilli() {
				_ = s.deleteIsolated(ctx, v.Name)
			}
		}
		var cursor string
		if json.Unmarshal(page.Pagination.Next, &cursor) != nil {
			var number int64
			if json.Unmarshal(page.Pagination.Next, &number) != nil {
				return
			}
			cursor = fmt.Sprint(number)
		}
		if cursor == "" || cursor == q.Get("until") {
			return
		}
		q.Set("until", cursor)
	}
}

func pruneIsolatedRuns(state *os.File) {
	runs, err := safepath.Open(filepath.Join(state.Name(), "runs"), true)
	if err != nil {
		return
	}
	defer runs.Close()
	entries, err := runs.ReadDir(-1)
	if err != nil {
		return
	}
	var found []os.FileInfo
	for _, entry := range entries {
		if entry.IsDir() && lowerHex(entry.Name(), 16) {
			if info, err := entry.Info(); err == nil {
				found = append(found, info)
			}
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].ModTime().After(found[j].ModTime()) })
	for _, old := range found[min(len(found), 20):] {
		_ = removeStateEntry(runs, old.Name())
	}
}

func (s persistentSandbox) pushIsolated(ctx context.Context, session sandboxSession, run builtinRun) error {
	root := run.flags["--root"]
	remote := sandboxPath(root)
	if err := s.ensureRoot(ctx, session, remote); err != nil {
		return err
	}
	_, code, err := s.setupCommand(ctx, session, "bash", []string{"-c", `cd "$1" && git init -q`, "gx", remote}, false)
	if err != nil {
		return err
	}
	if code != 0 {
		return errors.New("the sandbox repository could not be set up")
	}
	list, err := listSyncFiles(ctx, root, nil)
	if err != nil {
		return err
	}
	plan, err := planSync(ctx, root, list, nil)
	if err != nil {
		return err
	}
	meta := map[string]string{}
	if list.excludes != "" {
		meta[".git/info/exclude"] = list.excludes
	}
	if len(plan.next) > 0 {
		meta[".git/fx-pushed"] = nulList(slices.Sorted(maps.Keys(plan.next)))
	}
	if len(run.bringBack) > 0 {
		for _, rel := range run.bringBack {
			if !validSyncName(rel) {
				return errors.New("unsafe bring-back path")
			}
		}
		meta[".git/fx-bring-back"] = nulList(run.bringBack)
	}
	if len(meta) == 0 {
		return nil
	}
	return s.uploadChunks(ctx, root, session.ID, plan.changed, meta)
}

func (s persistentSandbox) isolatedOutput(ctx context.Context, session sandboxSession, run builtinRun, id string) (string, backReport, error) {
	var report backReport
	runs, err := consentDir(s.dir, "runs")
	if err != nil {
		return "", report, err
	}
	defer runs.Close()
	dir, err := consentDir(runs, id)
	if err != nil {
		return "", report, err
	}
	defer dir.Close()
	a := backArchive{root: dir.Name(), brought: map[string]syncRecord{}}
	report, notes, err := s.fetchBack(ctx, session, run.flags["--root"], id, nil, nil, nil, a)
	report.Skipped += notes.Linked + notes.Dropped + len(notes.Skipped) + len(notes.Deferred)
	return dir.Name(), report, err
}

func (s persistentSandbox) runIsolated(ctx context.Context, run builtinRun, stdout, stderr io.Writer) int {
	net, err := isolatedNetwork(run.flags["--profile"], run.profileArgs)
	if err != nil {
		return refuseRemote(ctx, stderr, err)
	}
	host, err := os.Hostname()
	if err != nil {
		return refuseRemote(ctx, stderr, err)
	}
	key := sha256.Sum256([]byte(run.flags["--user-id"] + "\n" + host))
	prefix := "fx-iso-" + hex.EncodeToString(key[:4]) + "-"
	var nonce [14]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return refuseRemote(ctx, stderr, err)
	}
	name := prefix + hex.EncodeToString(nonce[:6])
	id := hex.EncodeToString(nonce[6:])
	s.sweepIsolated(ctx, prefix, time.Now())
	pruneIsolatedRuns(s.dir)
	if ctx.Err() != nil {
		return refuseRemote(ctx, stderr, ctx.Err())
	}
	session, err := s.createSandbox(ctx, name, &net)
	if err != nil {
		return refuseRemote(ctx, stderr, err)
	}
	defer func() {
		if err := s.deleteIsolated(context.WithoutCancel(ctx), name); err != nil {
			fmt.Fprintf(stderr, "gx: could not delete isolated sandbox %s: %s\n", name, gateway.SafeLine(err.Error()))
		}
	}()
	err = s.pushIsolated(ctx, session, run)
	if errors.Is(err, errUploadFolderMissing) {
		err = s.pushIsolated(ctx, session, run)
	}
	if err != nil {
		return refuseRemote(ctx, stderr, err)
	}
	if err := s.extendBeforeCommand(ctx, session, stderr); err != nil {
		return refuseRemote(ctx, stderr, err)
	}
	run.env = nil
	result, err := s.executeCommand(ctx, session, run, id, stdout, stderr)
	if err != nil {
		return reportCommandError(ctx, result, err, stderr)
	}
	dir, report, err := s.isolatedOutput(ctx, session, run, id)
	if err != nil {
		fmt.Fprintln(stderr, "gx: did not bring back the files:", gateway.SafeLine(err.Error()))
	} else {
		if report.Skipped != 0 {
			fmt.Fprintf(stderr, "gx: skipped %d %s during file recovery\n", report.Skipped, fileNoun(report.Skipped))
		}
		fmt.Fprintf(stderr, "gx: ran isolated on vercel:%s/%s; %d %s saved in %s\n", gateway.SafeLine(run.flags["--team-slug"]), gateway.SafeLine(run.flags["--project-name"]), report.Written, fileNoun(report.Written), gateway.SafeLine(dir))
	}
	return result.Code
}
