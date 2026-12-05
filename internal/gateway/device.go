package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const vercelIssuer = "https://vercel.com"
const defaultClientID = "cl_zzh5hiOZbwJ9bfqEcYqPIJv3TaPaEYL0"
const maxOAuthResponse = 128 << 10

type metadata struct {
	Revoke string `json:"revocation_endpoint"`
	Issuer string `json:"issuer"`
	Device string `json:"device_authorization_endpoint"`
	Token  string `json:"token_endpoint"`
}
type tokenGrant struct {
	Access  string `json:"access_token"`
	Refresh string `json:"refresh_token"`
	Type    string `json:"token_type"`
	Expires int64  `json:"expires_in"`
}
type oauthFailure string

func (e oauthFailure) Error() string { return "Vercel sign-in: " + string(e) }

func issuerURL() (string, error) {
	raw := strings.TrimRight(os.Getenv("GX_TEST_OAUTH_ISSUER_URL"), "/")
	if raw == "" {
		return vercelIssuer, nil
	}
	candidate, err := gatewayOrigin(raw)
	u, parseErr := url.Parse(raw)
	if err != nil || parseErr != nil || u.Path != "" {
		return "", errors.New("GX_TEST_OAUTH_ISSUER_URL requires a loopback HTTP origin")
	}
	return candidate, nil
}
func issuerEndpoint(issuer, raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil || u.Fragment != "" || !validKey([]byte(raw)) {
		return false
	}
	origin := u.Scheme + "://" + u.Host
	return origin == issuer || issuer == vercelIssuer && origin == "https://api.vercel.com"
}
func oauthJSON(ctx context.Context, endpoint string, form url.Values, dst any) error {
	method := http.MethodGet
	var body io.Reader
	if form != nil {
		method = http.MethodPost
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	res, err := gatewayHTTPClient().Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("could not contact the Vercel sign-in service")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxOAuthResponse+1))
	defer clear(raw)
	if err != nil || len(raw) > maxOAuthResponse {
		return errors.New("could not read Vercel sign-in response")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		var e struct{ Error string }
		_ = json.Unmarshal(raw, &e)
		if res.StatusCode == 400 || res.StatusCode == 403 {
			switch e.Error {
			case "authorization_pending", "slow_down", "expired_token", "access_denied", "invalid_grant":
				return oauthFailure(e.Error)
			}
		}
		return fmt.Errorf("Vercel sign-in service returned HTTP %d", res.StatusCode)
	}
	if dst != nil && json.Unmarshal(raw, dst) != nil {
		return errors.New("invalid Vercel sign-in response")
	}
	return nil
}

func discoverIssuer(ctx context.Context, issuer string) (metadata, error) {
	var m metadata
	if err := oauthJSON(ctx, issuer+"/.well-known/openid-configuration", nil, &m); err != nil {
		return m, err
	}
	if m.Issuer != issuer || !issuerEndpoint(issuer, m.Device) || !issuerEndpoint(issuer, m.Token) {
		return m, errors.New("invalid Vercel issuer metadata")
	}
	return m, nil
}

func DeviceLogin(ctx context.Context, notify func(page, code string), choose func(context.Context, []LoginTeam, int) (int, error)) (resultErr error) {
	issuer, err := issuerURL()
	if err != nil {
		return err
	}
	id := os.Getenv("GX_OAUTH_CLIENT_ID")
	if id == "" {
		id = defaultClientID
	}
	session, err := deviceGrant(ctx, issuer, id, "", notify)
	if err != nil {
		return err
	}
	defer func() {
		if resultErr != nil {
			resultErr = errors.Join(resultErr, discardGrant(ctx, session))
		}
	}()
	if err := session.selectTeam(ctx, choose); err != nil {
		return err
	}
	return saveDeviceLogin(ctx, session)
}
func deviceGrant(ctx context.Context, issuer, id, teamID string, notify func(page, code string)) (deviceSession, error) {
	m, err := discoverIssuer(ctx, issuer)
	if err != nil {
		return deviceSession{}, err
	}
	var d struct {
		Device   string `json:"device_code"`
		Code     string `json:"user_code"`
		URI      string `json:"verification_uri"`
		Complete string `json:"verification_uri_complete"`
		Expires  int64  `json:"expires_in"`
		Interval int64  `json:"interval"`
	}
	if err := oauthJSON(ctx, m.Device, url.Values{"client_id": {id}, "scope": {"openid offline_access"}}, &d); err != nil {
		return deviceSession{}, err
	}
	if !validKey([]byte(d.Device)) || !validKey([]byte(d.Code)) || !issuerEndpoint(issuer, d.URI) || d.Complete != "" && !issuerEndpoint(issuer, d.Complete) || d.Expires <= 0 || d.Expires > 86400 || d.Interval < 0 || d.Interval > 86400 {
		return deviceSession{}, errors.New("invalid Vercel device authorization")
	}
	page := d.Complete
	if page == "" {
		page = d.URI
	}
	pollCtx, cancel := context.WithTimeout(ctx, time.Duration(d.Expires)*time.Second)
	defer cancel()
	if teamID != "" {
		u, _ := url.Parse(page)
		q := u.Query()
		q.Set("team_id", teamID)
		u.RawQuery = q.Encode()
		page = u.String()
	}
	notify(page, d.Code)
	if d.Interval == 0 {
		d.Interval = 5
	}
	for {
		select {
		case <-pollCtx.Done():
			return deviceSession{}, pollCtx.Err()
		case <-time.After(time.Duration(d.Interval) * time.Second):
		}
		var grant tokenGrant
		err := oauthJSON(pollCtx, m.Token, url.Values{"client_id": {id}, "grant_type": {"urn:ietf:params:oauth:grant-type:device_code"}, "device_code": {d.Device}}, &grant)
		switch err {
		case oauthFailure("authorization_pending"):
			continue
		case oauthFailure("slow_down"):
			d.Interval += 5
			continue
		}
		if err != nil {
			return deviceSession{}, err
		}
		session := deviceSession{Issuer: issuer, Client: id}
		if err := session.apply(grant); err != nil {
			return deviceSession{}, err
		}
		return session, nil
	}
}
