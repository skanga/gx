package slack

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

// Install authorizes a workspace bot through a single-use loopback callback.
func Install(ctx context.Context, home string, out, notes io.Writer, asJSON bool, open func(context.Context, string) bool) error {
	if runtime.GOOS == "windows" {
		return errors.New("Slack bot installation requires Unix")
	}
	origin, api, client, err := endpoints()
	if err != nil {
		return err
	}
	return install(ctx, home, out, notes, asJSON, open, origin, api, client, net.Listen)
}

func install(ctx context.Context, home string, out, notes io.Writer, asJSON bool, open func(context.Context, string) bool, origin, api string, client *http.Client, listen func(string, string) (net.Listener, error)) error {
	home, err := filepath.Abs(home)
	if err != nil {
		return err
	}
	dir := filepath.Join(home, "slack")
	for _, parent := range []string{home, dir} {
		if err := os.MkdirAll(parent, 0700); err != nil {
			return err
		}
		d, err := safepath.Open(parent, true)
		if err != nil {
			return err
		}
		info, err := d.Stat()
		d.Close()
		if err != nil {
			return err
		}
		if !privateDirectory(info) {
			return errors.New("unsafe Slack installation directory")
		}
	}
	path := filepath.Join(dir, "installation.json")
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	lock, err := filelock.ForPath(wait, path)
	cancel()
	if err != nil {
		return err
	}
	defer lock.Close()
	previous, err := load(home)
	if err != nil {
		return err
	}
	if previous != nil && previous.Origin != origin {
		return errors.New("Slack installation origin mismatch")
	}
	config, err := request(ctx, client, origin+"/api/slack/install/config", nil, "")
	if err != nil {
		return err
	}
	if !validConfig(config) {
		return errors.New("invalid Slack installation configuration")
	}
	r := installation{Version: 1, Origin: origin, ClientID: config.text("client_id"), TeamID: config.text("team_id"), AppID: config.text("app_id"), Scope: botScope}
	ln, err := listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer ln.Close()
	ctx, cancel = context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	err = authorize(ctx, ln, origin, notes, open, func(code, verifier string) error {
		form := url.Values{"client_id": {r.ClientID}, "code": {code}, "code_verifier": {verifier}, "redirect_uri": {config.text("redirect_uri")}}
		return exchangeAndSave(ctx, path, api, client, form, &r, true)
	})
	if err != nil {
		return err
	}
	return render("install", &r, out, asJSON)
}

func randomValue() (string, error) {
	var b [32]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b[:]), nil
}

var invalidCallback = errors.New("invalid Slack authorization callback")
var unrelated = errors.New("unrelated authorization callback")

func parseCallback(body, state string) (string, error) {
	fields := map[string]string{}
	for _, field := range strings.Split(body, "&") {
		name, raw, ok := strings.Cut(field, "=")
		name, err := url.QueryUnescape(name)
		if !ok || err != nil || name != "state" && name != "code" && name != "error" || fields[name] != "" {
			return "", invalidCallback
		}
		value, err := url.QueryUnescape(raw)
		if err != nil || value == "" || name == "code" && len(value) > 2048 {
			return "", invalidCallback
		}
		for i := 0; i < len(value); i++ {
			if value[i] < 0x21 || value[i] > 0x7e {
				return "", invalidCallback
			}
		}
		fields[name] = value
	}
	if subtle.ConstantTimeCompare([]byte(fields["state"]), []byte(state)) != 1 {
		return "", unrelated
	}
	if (fields["code"] == "") == (fields["error"] == "") {
		return "", invalidCallback
	}
	if fields["error"] != "" {
		return "", errors.New("Slack authorization denied")
	}
	return fields["code"], nil
}

func authorize(ctx context.Context, ln net.Listener, origin string, notes io.Writer, open func(context.Context, string) bool, exchange func(string, string) error) error {
	state, err := randomValue()
	if err != nil {
		return err
	}
	verifier, err := randomValue()
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(verifier))
	host := ln.Addr().String()
	_, port, err := net.SplitHostPort(host)
	if err != nil {
		return err
	}
	params := url.Values{"state": {state}, "challenge": {base64.RawURLEncoding.EncodeToString(digest[:])}, "port": {port}}
	address := origin + "/api/slack/install?" + params.Encode()
	if err := ctx.Err(); err != nil {
		return err
	}
	if _, err := fmt.Fprintln(notes, "Authorize the workspace installation in your browser. Keep gx running."); err != nil {
		return err
	}
	if open == nil || !open(ctx, address) {
		if _, err := fmt.Fprintln(notes, "Open on this computer:", address); err != nil {
			return err
		}
	}
	var consumed atomic.Bool
	done := make(chan error, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		media, _, err := mime.ParseMediaType(req.Header.Get("Content-Type"))
		if err != nil || media != "application/x-www-form-urlencoded" || req.Method != "POST" || req.RequestURI != "/slack/oauth/callback" || req.Host != host || len(req.Header.Values("Origin")) != 1 || req.Header.Get("Origin") != origin || len(req.Header.Values("Content-Type")) != 1 || req.ContentLength < 1 || req.ContentLength > 8192 || len(req.TransferEncoding) != 0 {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(req.Body, 8193))
		if err != nil || int64(len(raw)) != req.ContentLength {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		code, err := parseCallback(string(raw), state)
		clear(raw)
		if err == unrelated || !consumed.CompareAndSwap(false, true) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if err == nil {
			if err = ctx.Err(); err == nil {
				err = exchange(code, verifier)
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		if err == invalidCallback {
			w.WriteHeader(http.StatusBadRequest)
		} else {
			result := "success"
			if err != nil {
				result = "failed"
			}
			w.Header().Set("Location", origin+"/api/slack/install/complete?result="+result)
			w.WriteHeader(http.StatusSeeOther)
		}
		done <- err
	})
	server := &http.Server{Handler: handler, ReadTimeout: 5 * time.Second, MaxHeaderBytes: 8192, ErrorLog: log.New(io.Discard, "", 0)}
	served := make(chan error, 1)
	go func() { served <- server.Serve(ln) }()
	defer server.Close()
	select {
	case err := <-done:
		// Wait for the final browser redirect to be flushed.
		deadline, stop := context.WithTimeout(context.Background(), 2*time.Second)
		defer stop()
		server.SetKeepAlivesEnabled(false)
		_ = server.Shutdown(deadline)
		return err
	case err := <-served:
		return err
	case <-ctx.Done():
		server.Close()
		// A callback that started the exchange must finish before the profile lock is released.
		if !consumed.CompareAndSwap(false, true) {
			<-done
		}
		return ctx.Err()
	}
}
