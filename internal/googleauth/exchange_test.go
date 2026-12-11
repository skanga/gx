package googleauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"gx/internal/testutil"
	"math/big"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestSingleUseExchange(t *testing.T) {
	for _, status := range []int{200, 400, 307} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			const code = "4/encoded+code"
			flow, err := prepareBrowser("client", "secret", 1234)
			if err != nil {
				t.Fatal(err)
			}
			count := 0
			var public ecdsa.PublicKey
			const endpoint = "http://127.0.0.1:1455/token"
			listener := testutil.NewPipeListener()
			srv := http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count++
				if r.Method != "POST" || r.FormValue("code") != code || r.FormValue("code_verifier") != flow.grant.Verifier || r.FormValue("redirect_uri") != "http://127.0.0.1:1234/oauth2callback" || r.FormValue("client_id") != "client" || r.FormValue("client_secret") != "secret" || r.FormValue("grant_type") != "authorization_code" {
					t.Error("invalid exchange form")
				}
				parts := strings.Split(r.Header.Get("DPoP"), ".")
				if len(parts) != 3 {
					t.Error("missing proof")
					return
				}
				decode := func(s string) []byte {
					b, e := base64.RawURLEncoding.Strict().DecodeString(s)
					if e != nil {
						t.Error(e)
					}
					return b
				}
				var header struct {
					Typ, Alg string
					JWK      map[string]string
				}
				if json.Unmarshal(decode(parts[0]), &header) != nil || header.Typ != "dpop+jwt" || header.Alg != "ES256" || len(header.JWK) != 4 || header.JWK["kty"] != "EC" || header.JWK["crv"] != "P-256" {
					t.Error("invalid proof header")
					return
				}
				public = ecdsa.PublicKey{Curve: elliptic.P256(), X: new(big.Int).SetBytes(decode(header.JWK["x"])), Y: new(big.Int).SetBytes(decode(header.JWK["y"]))}
				digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
				sig := decode(parts[2])
				if len(sig) != 64 || !ecdsa.Verify(&public, digest[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
					t.Error("invalid proof signature")
				}
				var claims map[string]any
				hash := sha256.Sum256([]byte(code))
				if json.Unmarshal(decode(parts[1]), &claims) != nil || len(claims) != 4 || claims["htm"] != "POST" || claims["htu"] != endpoint || claims["jti"] != base64.RawURLEncoding.EncodeToString(hash[:]) || claims["iat"] != float64(125) {
					t.Error("invalid proof claims")
				}
				w.Header().Set("DPoP-Nonce", "next")
				w.Header().Set("Location", endpoint+"/redirect")
				w.WriteHeader(status)
				if status == 200 {
					_, _ = w.Write(tokenResponse(t, func(token, claims map[string]any) { claims["nonce"] = flow.grant.Nonce }))
				} else {
					_, _ = w.Write([]byte(`{"error":"use_dpop_nonce"}`))
				}
			})}
			go srv.Serve(listener)
			defer srv.Close()
			client := &http.Client{Transport: &http.Transport{DialContext: listener.Dial}}
			defer client.CloseIdleConnections()
			callback := flow.grant.Redirect + "?state=" + flow.state + "&code=4%2Fencoded%2Bcode"
			result, err := flow.exchangeCallback(context.Background(), client, endpoint, callback, time.Unix(125, 0))
			if _, duplicate := flow.exchangeCallback(context.Background(), client, endpoint, callback, time.Unix(125, 0)); duplicate == nil {
				t.Fatal("replayed callback")
			}
			if count != 1 {
				t.Fatalf("sent %d requests", count)
			}
			if status != 200 {
				if err == nil || result != nil {
					t.Fatal("accepted failed exchange")
				}
				return
			}
			if err != nil || result.Nonce != "next" || result.Account.Subject != "account:123" || !result.Key.PublicKey.Equal(&public) {
				t.Fatal("lost exchange result")
			}
		})
	}
}
