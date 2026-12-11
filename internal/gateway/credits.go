// Package gateway implements Vercel AI Gateway account requests.
package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type TokenPass struct {
	Remaining *string `json:"remaining"`
	ResetsAt  *string `json:"resets_at"`
}

type Credits struct {
	NoTokenPass bool       `json:"-"`
	Kind        string     `json:"kind"`
	Balance     *string    `json:"balance"`
	Used        *string    `json:"used"`
	Plan        *string    `json:"plan"`
	TokenPass   *TokenPass `json:"token_pass"`
}

func (c Credits) Text(prefix string) string {
	var lines []string
	add := func(key string, value *string) {
		if value != nil {
			lines = append(lines, prefix+key+"="+SafeLine(*value))
		}
	}
	add("balance", c.Balance)
	add("used", c.Used)
	add("plan", c.Plan)
	if c.TokenPass != nil {
		add("token_pass_remaining", c.TokenPass.Remaining)
		add("token_pass_resets_at", c.TokenPass.ResetsAt)
	}
	if len(lines) == 0 && c.TokenPass == nil {
		return prefix + "no data returned by gateway"
	}
	return strings.Join(lines, "\n")
}

func SafeLine(s string) string {
	var out strings.Builder
	for _, r := range s {
		switch {
		case r < 32 || r == 127:
			fmt.Fprintf(&out, `\x%02x`, r)
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029':
			fmt.Fprintf(&out, `\u{%04x}`, r)
		default:
			out.WriteRune(r)
		}
	}
	return out.String()
}

const defaultOrigin = "https://ai-gateway.vercel.sh"

func gatewayOrigin(raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return defaultOrigin, nil
	}
	u, err := url.Parse(raw)
	if err == nil && u.Scheme == "http" && u.User == nil && u.Port() != "" && !strings.ContainsAny(raw, " \t\r\n") {
		_, _, hostErr := net.SplitHostPort(u.Host)
		_, portErr := strconv.ParseUint(u.Port(), 10, 16)
		switch strings.ToLower(u.Hostname()) {
		case "localhost", "127.0.0.1", "::1":
			if hostErr == nil && portErr == nil && u.RawQuery == "" && u.Fragment == "" {
				return strings.TrimRight(raw, "/"), nil
			}
		}
	}
	return "", errors.New("GX_GATEWAY_BASE_URL requires a loopback HTTP address with a port")
}

var amount = regexp.MustCompile(`^-?([0-9]+(\.[0-9]*)?|\.[0-9]+)$`)
var resetTime = regexp.MustCompile(`^[0-9TZ:.+-]{1,40}$`)

func Origin() (string, error) { return gatewayOrigin(os.Getenv("GX_GATEWAY_BASE_URL")) }

func Credential() string {
	key, _, _ := LocalCredential()
	return key
}

func gatewayHTTPClient() *http.Client {
	return &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func FetchCredits(ctx context.Context) (Credits, error) {
	origin, err := Origin()
	if err != nil {
		return Credits{}, err
	}
	auth, err := RequestCredential(ctx)
	if err != nil {
		return Credits{}, err
	}
	return fetchCredits(ctx, origin, auth.Key, auth.Team)
}

func fetchCredits(ctx context.Context, origin, key, team string) (Credits, error) {
	var zero Credits
	client := gatewayHTTPClient()
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, "GET", origin+"/coding-agent/v1/credits", nil)
		if err != nil {
			return zero, err
		}
		if key != "" {
			req.Header.Set("Authorization", "Bearer "+key)
			if team != "" {
				req.URL.RawQuery = "teamId=" + team
			}
		}
		req.Header.Set("Accept", "application/json")
		const limit = 1 << 20
		var body []byte
		resp, err := client.Do(req)
		if err == nil {
			body, err = io.ReadAll(io.LimitReader(resp.Body, limit+1))
			resp.Body.Close()
		}
		// A response can be cut off in either its headers or its body.
		cutOff := errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF)
		if cutOff && attempt == 0 {
			select {
			case <-ctx.Done():
				return zero, ctx.Err()
			case <-time.After(250 * time.Millisecond):
				continue
			}
		}
		if err != nil && resp == nil && !cutOff {
			return zero, errors.New("failed to fetch credits from gateway")
		}
		if err != nil || len(body) > limit {
			return zero, errors.New("unexpected response from gateway")
		}
		if resp.StatusCode != http.StatusOK {
			return zero, denial(resp.StatusCode, body)
		}
		return parseCredits(body)
	}
}

func denial(status int, body []byte) error {
	title := "API request failed"
	if status == 401 || status == 403 {
		title = "API access denied"
	}
	msg := fmt.Sprintf("%s · HTTP %d", title, status)
	var detail struct {
		Error struct{ Code, Message string }
	}
	if json.Unmarshal(body, &detail) == nil && detail.Error.Message != "" {
		msg += " · "
		if detail.Error.Code != "" {
			msg += detail.Error.Code + ": "
		}
		msg += detail.Error.Message
	}
	return errors.New(msg)
}

func parseCredits(body []byte) (Credits, error) {
	var value any
	if json.Unmarshal(body, &value) != nil {
		return Credits{}, errors.New("invalid JSON response from gateway")
	}
	obj, ok := value.(map[string]any)
	if !ok {
		return Credits{}, errors.New("unexpected response format from gateway")
	}
	str := func(v any) *string {
		if s, ok := v.(string); ok {
			return &s
		}
		return nil
	}
	c := Credits{Kind: "credits", Balance: str(obj["balance"]), Used: str(obj["total_used"]), Plan: str(obj["plan"])}
	if c.Used == nil {
		c.Used = str(obj["used"])
	}
	pass, present := obj["token_pass"]
	c.NoTokenPass = present && pass == nil
	if p, ok := pass.(map[string]any); ok {
		c.TokenPass = &TokenPass{}
		if v := str(p["remaining"]); v != nil && len(*v) <= 32 && amount.MatchString(*v) {
			c.TokenPass.Remaining = v
		}
		if v := str(p["resets_at"]); v != nil && resetTime.MatchString(*v) {
			c.TokenPass.ResetsAt = v
		}
	}
	return c, nil
}
