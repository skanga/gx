package slack

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/gateway"
)

const bridgeOrigin = "https://fx.sh"
const botScope = "app_mentions:read"

var loopbackOrigin = regexp.MustCompile(`^http://127\.0\.0\.1:([0-9]+)$`)
var clientID = regexp.MustCompile(`^[0-9]{1,32}\.[0-9]{1,32}$`)
var invalidReply = errors.New("invalid Slack response")
var identityMismatch = errors.New("Slack bot installation identity mismatch")

type object map[string]json.RawMessage

func (obj object) text(key string) string {
	var s string
	if json.Unmarshal(obj[key], &s) != nil || len(s) > 4096 {
		return ""
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return ""
		}
	}
	return s
}

func (obj object) botResponse() bool {
	var ok bool
	if json.Unmarshal(obj["ok"], &ok) != nil || !ok {
		return false
	}
	if raw, exists := obj["is_enterprise_install"]; exists {
		return string(raw) == "false"
	}
	return true
}

func request(ctx context.Context, client *http.Client, address string, form url.Values, bearer string) (object, error) {
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method = http.MethodPost
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, address, body)
	if err != nil {
		return nil, err
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	res, err := client.Do(req)
	if err != nil {
		return nil, errors.New("Slack request failed")
	}
	defer res.Body.Close()
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, errors.New("Slack request failed")
	}
	raw, err := io.ReadAll(io.LimitReader(res.Body, 65537))
	defer clear(raw)
	var obj object
	if err != nil || len(raw) > 65536 || json.Unmarshal(raw, &obj) != nil || obj == nil {
		return nil, invalidReply
	}
	return obj, nil
}

// Refresh renews a rotating workspace bot token and verifies its identity before saving.
func Refresh(ctx context.Context, home string, out io.Writer, asJSON bool) error {
	origin := os.Getenv("GX_TEST_SLACK_ORIGIN")
	if origin == "" {
		origin = bridgeOrigin
	}
	api := "https://slack.com"
	if origin != bridgeOrigin {
		match := loopbackOrigin.FindStringSubmatch(origin)
		if match == nil {
			return errors.New("invalid Slack test origin")
		}
		port, err := strconv.ParseUint(match[1], 10, 16)
		if err != nil || port < 1024 {
			return errors.New("invalid Slack test origin")
		}
		api = origin
	}
	client := &http.Client{Timeout: 15 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return refresh(ctx, home, out, asJSON, origin, api, client)
}

func refresh(ctx context.Context, home string, out io.Writer, asJSON bool, origin, api string, client *http.Client) error {
	path, err := filepath.Abs(filepath.Join(home, "slack", "installation.json"))
	if err != nil {
		return err
	}
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	lock, err := filelock.ForPath(wait, path)
	if err != nil {
		return err
	}
	defer lock.Close()
	r, err := load(home)
	if err != nil {
		return err
	}
	if r == nil {
		return errors.New("no local Slack bot installation")
	}
	if r.Origin != origin {
		return errors.New("Slack installation origin mismatch")
	}
	config, err := request(ctx, client, origin+"/api/slack/install/config", nil, "")
	if err != nil {
		return err
	}
	if !clientID.MatchString(config.text("client_id")) || config.text("redirect_uri") != bridgeOrigin+"/api/slack/oauth/callback" || config.text("scope") != botScope || config.text("client_id") != r.ClientID || config.text("team_id") != r.TeamID || config.text("app_id") != r.AppID {
		return identityMismatch
	}
	if r.RefreshToken == nil {
		return render("refresh", r, out, asJSON)
	}
	now := time.Now()
	if *r.RefreshExpires <= now.UnixMilli() {
		return errors.New("Slack refresh credentials expired")
	}
	exchange, err := request(ctx, client, api+"/api/oauth.v2.access", url.Values{"client_id": {r.ClientID}, "grant_type": {"refresh_token"}, "refresh_token": {*r.RefreshToken}}, "")
	if err != nil {
		return err
	}
	if !exchange.botResponse() {
		return invalidReply
	}
	for key, want := range map[string]string{"app_id": r.AppID, "scope": r.Scope, "bot_user_id": r.BotUserID, "token_type": "bot"} {
		if _, ok := exchange[key]; ok && exchange.text(key) != want {
			return identityMismatch
		}
	}
	if raw, ok := exchange["team"]; ok {
		var team object
		if json.Unmarshal(raw, &team) != nil || team.text("id") != r.TeamID {
			return identityMismatch
		}
	}
	access, token := exchange.text("access_token"), exchange.text("refresh_token")
	var seconds int64
	if access == "" || token == "" || json.Unmarshal(exchange["expires_in"], &seconds) != nil || seconds < 1 || seconds > 86400 {
		return invalidReply
	}
	identity, err := request(ctx, client, api+"/api/auth.test", url.Values{}, access)
	if err != nil {
		return err
	}
	if !identity.botResponse() || identity.text("user_id") != r.BotUserID || identity.text("team_id") != r.TeamID || identity.text("bot_id") != r.BotID {
		return identityMismatch
	}
	expiry, refreshExpiry := now.Add(time.Duration(seconds)*time.Second).UnixMilli(), now.Add(30*24*time.Hour).UnixMilli()
	r.AccessToken, r.RefreshToken, r.Expires, r.RefreshExpires = access, &token, &expiry, &refreshExpiry
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if err := gateway.WritePrivateFile(path, data); err != nil {
		return err
	}
	return render("refresh", r, out, asJSON)
}
