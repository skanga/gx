package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"time"

	"gx/internal/jsonwire"
)

var loopback = regexp.MustCompile(`^http://(?:127\.0\.0\.1|\[::1\]):([1-9][0-9]{0,4})$`)

var errConflict = errors.New("Vercel project already exists")

func (l vercelLogin) get(ctx context.Context, step, path string, out any) error {
	return l.request(ctx, step, http.MethodGet, path, nil, out)
}

func (l vercelLogin) send(ctx context.Context, method, path string, body io.Reader) (*http.Response, error) {
	return l.sendWithTimeout(ctx, method, path, body, 10*time.Second)
}

func (l vercelLogin) sendWithTimeout(ctx context.Context, method, path string, body io.Reader, timeout time.Duration) (*http.Response, error) {
	headers := http.Header{}
	if body != nil {
		headers.Set("Content-Type", "application/json")
	}
	return l.sendRequest(ctx, method, path, body, headers, -1, timeout)
}

func (l vercelLogin) sendRequest(ctx context.Context, method, path string, body io.Reader, headers http.Header, length int64, timeout time.Duration) (*http.Response, error) {
	origin, token := "https://api.vercel.com", l.token
	override := os.Getenv("GX_TEST_VERCEL_API_URL")
	if match := loopback.FindStringSubmatch(override); match != nil {
		if port, _ := strconv.Atoi(match[1]); port <= 65535 {
			origin, token = override, "fx-test-token"
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, origin+path, body)
	if err != nil {
		return nil, errors.New("the request failed")
	}
	req.Header = headers.Clone()
	if length >= 0 {
		req.ContentLength = length
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, errors.New("timed out")
		}
		return nil, errors.New("the request failed")
	}
	return resp, nil
}

func (l vercelLogin) request(ctx context.Context, step, method, path string, body io.Reader, out any) error {
	resp, err := l.send(ctx, method, path, body)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return setupFailure(step, err.Error())
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 401, 403:
		return errExpiredLogin
	case 409:
		if method == http.MethodPost {
			return errConflict
		}
		return setupFailure(step, "HTTP 409")
	case 404:
		return errAbsent
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return setupFailure(step, fmt.Sprintf("HTTP %d", resp.StatusCode))
	}
	const limit = 256 << 10
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return setupFailure(step, "timed out")
		}
		return setupFailure(step, "the request failed")
	}
	if len(data) > limit {
		return setupFailure(step, "the reply was too large")
	}
	if !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 10000) || json.Unmarshal(data, out) != nil {
		return setupFailure(step, "unexpected reply")
	}
	return nil
}
