package googleauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/gateway"
)

const tokenEndpoint = "https://oauth2.googleapis.com/token"

var errSignIn = errors.New("Google plan sign-in required. Run gx login google.")

// Access identifies the account as well as the token so a rejected turn cannot
// be replayed under an account selected by another gx process.
type Access struct{ Subject, Token string }

func PlanAccess(ctx context.Context, rejected Access) (Access, error) {
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return Access{}, err
	}
	return planAccess(ctx, path, http.DefaultClient, tokenEndpoint, desktopClientSecret, rejected)
}

func planAccess(ctx context.Context, path string, client *http.Client, endpoint, secret string, rejected Access) (Access, error) {
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) && rejected.Subject == "" && !sessionInKeychain(path) {
		return Access{}, nil
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return Access{}, err
	}
	defer lock.Close()
	rec, err := loadRecord(path)
	if errors.Is(err, os.ErrNotExist) {
		if rejected.Subject != "" {
			return Access{}, errSignIn
		}
		return Access{}, nil
	}
	if err != nil {
		return Access{}, err
	}
	a := rec.Accounts[rec.Active]
	now := time.Now().Unix()
	if a.RefreshExpires <= now || rejected.Subject != "" && a.Subject != rejected.Subject {
		return Access{}, errSignIn
	}
	if a.AccessExpires > now+300 && a.AccessToken != rejected.Token {
		return Access{a.Subject, a.AccessToken}, nil
	}
	if secret == "" {
		return Access{}, errClientUnavailable
	}
	if err := ctx.Err(); err != nil {
		return Access{}, err
	}
	// A server can rotate the refresh token after the caller cancels. Finish
	// that bounded exchange and persist the new grant before releasing the lock.
	mutation := context.WithoutCancel(ctx)
	err = refreshAccount(mutation, client, endpoint, secret, &a)
	if errors.Is(err, errSignIn) {
		if removeErr := removeActive(mutation, path, rec); removeErr != nil {
			return Access{}, removeErr
		}
	}
	if err != nil {
		return Access{}, err
	}
	rec.Accounts[a.Subject] = a
	if err := writeRecord(mutation, path, rec); err != nil {
		return Access{}, err
	}
	if err := ctx.Err(); err != nil {
		return Access{}, err
	}
	return Access{a.Subject, a.AccessToken}, nil
}

func refreshAccount(ctx context.Context, client *http.Client, endpoint, secret string, a *account) error {
	raw, err := base64.RawURLEncoding.DecodeString(a.PrivateKey)
	if err != nil {
		return ErrDamagedSession
	}
	curve := elliptic.P256()
	x, y := curve.ScalarBaseMult(raw)
	key := ecdsa.PrivateKey{PublicKey: ecdsa.PublicKey{Curve: curve, X: x, Y: y}, D: new(big.Int).SetBytes(raw)}
	clear(raw)
	form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {a.RefreshToken}, "client_id": {a.ClientID}, "client_secret": {secret}}
	issued := time.Now()
	nonce := a.DPoPNonce
	var triedNonce, triedClock bool
	for {
		var entropy [24]byte
		if _, err := rand.Read(entropy[:]); err != nil {
			return err
		}
		proof, err := signedProof(&key, endpoint, base64.RawURLEncoding.EncodeToString(entropy[:]), nonce, issued)
		if err != nil {
			return err
		}
		fields, header, status, err := refreshResponse(ctx, client, endpoint, form, proof)
		if err != nil {
			return err
		}
		if status == 200 {
			if rotated := header.Get("DPoP-Nonce"); rotated != "" {
				nonce = rotated
			}
			a.DPoPNonce = nonce
			return applyRefresh(a, fields, time.Now().Unix())
		}
		if status == 400 {
			switch textField(fields, "error") {
			case "invalid_grant", "unauthorized_client":
				return errSignIn
			case "use_dpop_nonce":
				if challenge := header.Get("DPoP-Nonce"); challenge != "" && !triedNonce {
					nonce = challenge
					triedNonce = true
					continue
				}
			case "invalid_dpop_proof":
				if server, err := http.ParseTime(header.Get("Date")); err == nil && !triedClock {
					issued = server
					triedClock = true
					continue
				}
			}
		}
		return fmt.Errorf("Google plan token refresh failed (HTTP %d)", status)
	}
}

func refreshResponse(ctx context.Context, client *http.Client, endpoint string, form url.Values, proof string) (map[string]json.RawMessage, http.Header, int, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	resp, err := postToken(ctx, client, endpoint, form, proof)
	if err != nil {
		return nil, nil, 0, err
	}
	defer resp.Body.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	defer clear(data)
	if err != nil {
		return nil, nil, 0, err
	}
	var fields map[string]json.RawMessage
	if len(data) > limit || json.Unmarshal(data, &fields) != nil {
		if resp.StatusCode == 200 {
			return nil, nil, 0, errInvalidResponse
		}
		fields = nil
	}
	return fields, resp.Header, resp.StatusCode, nil
}

func applyRefresh(a *account, fields map[string]json.RawMessage, now int64) error {
	if _, ok := fields["token_type"]; ok && !strings.EqualFold(textField(fields, "token_type"), "Bearer") {
		return errInvalidResponse
	}
	a.AccessToken = textField(fields, "access_token")
	if !validStoredText(a.AccessToken) {
		return errInvalidResponse
	}
	ttl, ok := fields["expires_in"]
	if !ok {
		ttl = json.RawMessage("3599")
	}
	var err error
	a.AccessExpires, err = expiresAt(ttl, now)
	if err != nil {
		return err
	}
	if _, ok := fields["refresh_token"]; ok {
		a.RefreshToken = textField(fields, "refresh_token")
		if !validStoredText(a.RefreshToken) {
			return errInvalidResponse
		}
	}
	if ttl, ok := fields["refresh_token_expires_in"]; ok {
		a.RefreshExpires, err = expiresAt(ttl, now)
	}
	return err
}
