// Package googleauth implements Google desktop OAuth for gx.
package googleauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type codeExchange struct {
	Code, Verifier, Redirect, ClientID, ClientSecret, Nonce string
}

type exchangeResult struct {
	Key     *ecdsa.PrivateKey
	Nonce   string
	Account *account
}

func signedProof(key *ecdsa.PrivateKey, endpoint, jti, nonce string, now time.Time) (string, error) {
	if strings.ContainsAny(endpoint, "?#") {
		return "", errors.New("invalid Google token endpoint")
	}
	encode := base64.RawURLEncoding.EncodeToString
	header := map[string]any{"typ": "dpop+jwt", "alg": "ES256", "jwk": map[string]string{
		"kty": "EC", "crv": "P-256", "x": encode(key.X.FillBytes(make([]byte, 32))), "y": encode(key.Y.FillBytes(make([]byte, 32))),
	}}
	claims := map[string]any{"htm": "POST", "htu": endpoint, "iat": now.Unix(), "jti": jti}
	if nonce != "" {
		claims["nonce"] = nonce
	}
	h, err := json.Marshal(header)
	if err != nil {
		return "", err
	}
	p, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	input := encode(h) + "." + encode(p)
	digest := sha256.Sum256([]byte(input))
	r, s, err := ecdsa.Sign(rand.Reader, key, digest[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	s.FillBytes(sig[32:])
	return input + "." + encode(sig), nil
}

func exchangeCode(ctx context.Context, client *http.Client, endpoint string, grant codeExchange, now time.Time) (*exchangeResult, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	hash := sha256.Sum256([]byte(grant.Code))
	proof, err := signedProof(key, endpoint, base64.RawURLEncoding.EncodeToString(hash[:]), "", now)
	if err != nil {
		return nil, err
	}
	form := url.Values{"grant_type": {"authorization_code"}, "code": {grant.Code}, "code_verifier": {grant.Verifier}, "redirect_uri": {grant.Redirect}, "client_id": {grant.ClientID}, "client_secret": {grant.ClientSecret}}
	resp, err := postToken(ctx, client, endpoint, form, proof)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Google code exchange rejected (HTTP %d)", resp.StatusCode)
	}
	const limit = 1 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, err
	}
	defer clear(body)
	if len(body) > limit {
		return nil, errors.New("Google token response exceeds size limit")
	}
	account, err := parseAccount(body, grant.ClientID, grant.Nonce, now.Unix())
	if err != nil {
		return nil, err
	}
	return &exchangeResult{Key: key, Account: account, Nonce: resp.Header.Get("DPoP-Nonce")}, nil
}

func postToken(ctx context.Context, client *http.Client, endpoint string, form url.Values, proof string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("DPoP", proof)
	// An authorization code is single-use. A redirect must never replay the grant.
	c := *client
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c.Do(req)
}
