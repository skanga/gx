// Package reviewrecord writes opt-in local permission reviewer diagnostics.
package reviewrecord

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"gx/internal/model"
)

type key struct{}

var writeMu sync.Mutex

type Record struct {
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
	r := &Record{profile: profile, Version: 1, Call: call, Attempt: attempt, Review: "first"}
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
	defer writeMu.Unlock()
	dir := filepath.Join(r.profile, "review-records")
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || !private(info) {
		return
	}
	pid := os.Getpid()
	if runtime.GOOS == "windows" {
		pid = 0
	}
	path := filepath.Join(dir, fmt.Sprintf("%s-%d.jsonl", now.Format("2006-01-02"), pid))
	if info, err := os.Lstat(path); err == nil && (!info.Mode().IsRegular() || !private(info)) {
		return
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	opened, err := f.Stat()
	entry, statErr := os.Lstat(path)
	if err == nil && statErr == nil && opened.Mode().IsRegular() && private(opened) && os.SameFile(opened, entry) {
		_ = json.NewEncoder(f).Encode(r)
	}
}

func private(info os.FileInfo) bool {
	return runtime.GOOS == "windows" || info.Mode().Perm()&0077 == 0
}
