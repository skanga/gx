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

func (l vercelLogin) get(ctx context.Context, step, path string, out any) error {
	origin, token := "https://api.vercel.com", l.token
	override := os.Getenv("GX_TEST_VERCEL_API_URL")
	if match := loopback.FindStringSubmatch(override); match != nil {
		if port, _ := strconv.Atoi(match[1]); port <= 65535 {
			origin, token = override, "fx-test-token"
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, origin+path, nil)
	if err != nil {
		return setupFailure(step, "the request failed")
	}
	req.Header.Set("Authorization", "Bearer "+token)
	client := http.Client{Timeout: 10 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return setupFailure(step, "timed out")
		}
		return setupFailure(step, "the request failed")
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 401, 403:
		return errExpiredLogin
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
