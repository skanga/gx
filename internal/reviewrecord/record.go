// Package reviewrecord writes opt-in local permission reviewer diagnostics.
package reviewrecord

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"gx/internal/debugtrace"
	"gx/internal/model"
)

type key struct{}

var writeMu sync.Mutex

type Record struct {
	ctx     context.Context
	profile string
	Version int    `json:"v"`
	At      int64  `json:"at_ms"`
	Call    string `json:"target_call_id"`
	Attempt int    `json:"attempt"`
	Review  string `json:"review"`
	Model   string `json:"model"`
	Result  string `json:"result"`
	Elapsed int64  `json:"elapsed_ms"`
	Answer  string `json:"answer"`
	Payload string `json:"payload"`
}

func Begin(ctx context.Context, profile, call string, attempt int, confirming bool) (context.Context, *Record) {
	if os.Getenv("GX_DEBUG_REVIEW_RECORD") != "1" || profile == "" || runtime.GOARCH == "wasm" {
		return ctx, nil
	}
	r := &Record{ctx: ctx, profile: profile, Version: 1, Call: call, Attempt: attempt, Review: "first"}
	if confirming {
		r.Review = "confirm"
	}
	return context.WithValue(ctx, key{}, r), r
}

func Capture(ctx context.Context, modelID string, payload []byte) {
	if r, ok := ctx.Value(key{}).(*Record); ok {
		r.Model, r.Payload = modelID, string(payload)
	}
}

func (r *Record) Finish(result string, elapsed time.Duration, reply model.Message) {
	if r == nil || r.Payload == "" {
		return
	}
	now := time.Now().UTC()
	r.At, r.Result, r.Elapsed = now.UnixMilli(), result, elapsed.Milliseconds()
	if result == "answered" || result == "malformed" {
		r.Answer = reply.Content
		if len(reply.Calls) > 0 {
			r.Answer = reply.Calls[0].Arguments
		}
	}

	writeMu.Lock()
	step, err := r.append(now)
	writeMu.Unlock()
	if err != nil {
		// A PathError includes the local filename. Only log its underlying cause.
		var pathErr *os.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		trace := debugtrace.OpenContext(r.ctx, r.profile)
		defer trace.Close()
		trace.Line("review_record", "review record dropped call=%q attempt=%d step=%s err=%v", r.Call, r.Attempt, step, err)
	}
}

func (r *Record) append(now time.Time) (step string, err error) {
	dir := filepath.Join(r.profile, "review-records")
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return "create folder", err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return "open folder", err
	}
	if !info.IsDir() || !private(info) {
		return "open folder", errors.New("expected a private directory")
	}
	pid := os.Getpid()
	if runtime.GOOS == "windows" {
		pid = 0
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.jsonl", now.Format("2006-01-02"), pid))
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || !private(info)) {
		return "write", errors.New("expected a private regular file")
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return "write", err
	}
	defer func() {
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
	}()
	opened, err := f.Stat()
	if err != nil {
		return "write", err
	}
	entry, err := os.Lstat(path)
	if err != nil {
		return "write", err
	}
	if !opened.Mode().IsRegular() || !private(opened) || !os.SameFile(opened, entry) {
		return "write", errors.New("expected the same private regular file")
	}
	return "write", json.NewEncoder(f).Encode(r)
}

func private(info os.FileInfo) bool {
	return runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0
}
