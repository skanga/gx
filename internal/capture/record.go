package capture

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"time"
	"unicode/utf8"

	"gx/internal/filelock"
)

type sample struct {
	Path    string `json:"path,omitempty"`
	PathHex string `json:"path_hex,omitempty"`
	Reason  string `json:"reason"`
}

type exclusions struct {
	Total     int            `json:"total"`
	ByReason  map[string]int `json:"by_reason"`
	Sample    []sample       `json:"sample"`
	Truncated bool           `json:"sample_truncated"`
}

func summarize(entries []exclusion) exclusions {
	e := exclusions{Total: len(entries), ByReason: map[string]int{"missing": 0, "file_limit": 0, "too_large": 0, "sensitive": 0, "submodule": 0}, Sample: []sample{}}
	remaining := 32 * 1024
	for _, entry := range entries {
		e.ByReason[entry.Reason]++
		cost := len(entry.Path)
		valid := utf8.ValidString(entry.Path)
		if !valid {
			cost *= 2
		}
		if len(e.Sample) == 32 || cost > remaining {
			e.Truncated = true
			continue
		}
		s := sample{Reason: entry.Reason}
		if valid {
			s.Path = entry.Path
		} else {
			s.PathHex = hex.EncodeToString([]byte(entry.Path))
		}
		e.Sample = append(e.Sample, s)
		remaining -= cost
	}
	return e
}

// Record captures one turn boundary. Even a refused capture produces session
// metadata so callers can distinguish a missing snapshot from a disabled one.
func Record(ctx context.Context, folder, profile, session, phase, trigger string) json.RawMessage {
	raw, _ := RecordWithMaintenance(ctx, folder, profile, session, phase, trigger)
	return raw
}

func RecordWithMaintenance(ctx context.Context, folder, profile, session, phase, trigger string) (json.RawMessage, bool) {
	timeout := 2 * time.Second
	if phase == "start" {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	s, err := save(ctx, folder, profile, session, phase)
	e := summarize(s.excluded)
	r := map[string]any{"v": 1, "phase": phase, "status": "complete", "reason": nil, "work_tree": nil, "ref": nil, "head_state": "unknown", "head": nil, "tree": nil, "commit": nil, "object_format": nil, "listing": nil, "index": nil, "comparable": false, "trigger_tool": nil, "excluded": e}
	if trigger != "" {
		r["trigger_tool"] = trigger
	}
	if s.workTree != "" {
		r["work_tree"], r["ref"], r["object_format"] = s.workTree, s.ref, s.format
		r["head_state"] = "unborn"
		if s.head != "" {
			r["head_state"], r["head"] = "commit", s.head
		}
	}
	if err != nil {
		r["status"], r["reason"] = "unavailable", "not_git"
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			r["reason"] = "timeout"
		case ctx.Err() != nil:
			r["reason"] = "cancelled"
		case errors.Is(err, errInvalidRequest):
			r["status"], r["reason"] = "failed", "invalid_request"
		case errors.Is(err, errSparseIndex):
			r["reason"] = "index_sparse"
		case errors.Is(err, errBudget):
			r["reason"] = "budget"
		case errors.Is(err, errPrivateRoot):
			r["reason"] = "private_root"
		case errors.Is(err, errForeignDir):
			r["reason"] = "foreign_git_dir"
		case errors.Is(err, filelock.ErrBusy):
			r["reason"] = "capture_locked"
		case !errors.Is(err, errNotGit):
			r["status"], r["reason"] = "failed", "io_error"
		}
	} else {
		r["commit"], r["tree"] = s.commit, s.tree
		r["listing"], r["index"] = "git", "rebuilt"
		r["comparable"] = s.comparable
		for _, reason := range []string{"missing", "too_large", "file_limit", "sensitive", "submodule"} {
			if e.ByReason[reason] > 0 {
				if reason == "missing" {
					reason = "inconsistent"
				}
				r["status"], r["reason"] = "partial", reason
				break
			}
		}
	}
	b, _ := json.Marshal(r)
	return b, s.packDue || errors.Is(err, errBudget)
}
