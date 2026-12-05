package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"time"

	"gx/internal/subprocess"
)

type helperCredential struct {
	Token   string            `json:"token"`
	Expiry  *int64            `json:"expires_at"`
	Headers map[string]string `json:"headers"`
}

var helperHeader = regexp.MustCompile("^[A-Za-z0-9-]{1,64}$")

type helperOutput struct {
	buffer bytes.Buffer
	limit  int
	cancel context.CancelFunc
}

func (w *helperOutput) Write(p []byte) (int, error) {
	if len(p) > w.limit-w.buffer.Len() {
		w.cancel()
		return 0, errors.New("helper output too large")
	}
	return w.buffer.Write(p)
}

func (c *Client) helperCredential(ctx context.Context) (*helperCredential, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		c.helperMu.Lock()
		if cred := c.helper; cred != nil && (cred.Expiry == nil || *cred.Expiry > time.Now().Unix()+60) {
			c.helperMu.Unlock()
			return cred, nil
		}
		if loading := c.helperLoading; loading != nil {
			c.helperMu.Unlock()
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-loading:
				continue
			}
		}
		c.helperLoading = make(chan struct{})
		c.helperMu.Unlock()
		cred, err := c.runHelper(ctx)
		c.helperMu.Lock()
		if err == nil {
			c.helper = cred
		}
		close(c.helperLoading)
		c.helperLoading = nil
		c.helperMu.Unlock()
		return cred, err
	}
}

func (c *Client) runHelper(ctx context.Context) (*helperCredential, error) {
	run, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	args := c.Connection.Command
	cmd := exec.CommandContext(run, args[0], args[1:]...)
	subprocess.Configure(cmd)
	cmd.Dir = c.Connection.WorkingDir
	if cmd.Dir == "" {
		cmd.Dir, _ = os.UserHomeDir()
	}
	stdout := helperOutput{limit: 16 << 10, cancel: cancel}
	stderr := helperOutput{limit: 4 << 10, cancel: cancel}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = time.Second
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("configured credential helper failed")
	}
	var cred helperCredential
	invalid := errors.New("invalid configured credential helper output")
	if json.Unmarshal(stdout.buffer.Bytes(), &cred) != nil || cred.Token == "" || strings.IndexFunc(cred.Token, func(r rune) bool { return r < 0x21 || r > 0x7e }) >= 0 || len(cred.Headers) > 16 {
		return nil, invalid
	}
	if cred.Expiry != nil && (*cred.Expiry <= 0 || *cred.Expiry >= 1<<40) {
		return nil, invalid
	}
	seen := make(map[string]bool)
	for key, value := range cred.Headers {
		name := http.CanonicalHeaderKey(key)
		if !helperHeader.MatchString(key) || seen[name] || slices.Contains([]string{"Authorization", "Content-Type", "Content-Length", "Host", "Accept", "Accept-Encoding", "User-Agent", "Connection", "Transfer-Encoding"}, name) || len(value) > 4096 || strings.IndexFunc(value, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
			return nil, invalid
		}
		seen[name] = true
	}
	return &cred, nil
}

func (c *Client) rejectHelper(lease *helperCredential) {
	c.helperMu.Lock()
	defer c.helperMu.Unlock()
	if lease == c.helper {
		c.helper = nil
	}
}
