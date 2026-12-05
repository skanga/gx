package gateway

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

func TestDeviceLoginPolling(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GX_HOME", root)
	const issuer = "http://127.0.0.1:4321"
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", issuer)
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	polls := 0
	var timestamps []time.Time
	http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
		var body string
		status := 200
		switch req.URL.Path {
		case "/.well-known/openid-configuration":
			body = fmt.Sprintf(`{"issuer":%q,"device_authorization_endpoint":%q,"token_endpoint":%q}`, issuer, issuer+"/authorize", issuer+"/token")
		case "/authorize":
			body = fmt.Sprintf(`{"verification_uri":%q,"user_code":"VERIFY","device_code":"private","interval":1,"expires_in":30}`, issuer+"/verify")
		case "/token":
			timestamps = append(timestamps, time.Now())
			polls++
			status = 400
			switch polls {
			case 1:
				body = `{"error":"authorization_pending"}`
			case 2:
				body = `{"error":"slow_down"}`
			default:
				body = `{"error":"access_denied","error_description":"private"}`
			}
		default:
			t.Fatalf("unexpected endpoint %s", req.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	notify := func(page, code string) {
		if page != issuer+"/verify" || code != "VERIFY" {
			t.Fatal("unexpected verification instruction")
		}
	}
	if err := DeviceLogin(context.Background(), notify, nil); err != oauthFailure("access_denied") {
		t.Fatalf("denial: %v", err)
	}
	if polls != 3 || timestamps[2].Sub(timestamps[1]) < 6*time.Second {
		t.Fatal("did not honor slow_down")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := DeviceLogin(ctx, func(page, code string) { notify(page, code); cancel() }, nil); !errors.Is(err, context.Canceled) || polls != 3 {
		t.Fatal("cancelled login polled the issuer", err)
	}
	path, _ := loginPath()
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("unsuccessful login created a credential file")
	}
}

func TestIssuerEndpoints(t *testing.T) {
	for _, endpoint := range []string{"https://api.vercel.com/login/oauth/device-authorization", "https://api.vercel.com/login/oauth/token", "https://vercel.com/verify"} {
		if !issuerEndpoint(vercelIssuer, endpoint) {
			t.Fatal(endpoint)
		}
	}
	for _, endpoint := range []string{"http://api.vercel.com/token", "https://api.vercel.com.example.org/token", "https://user@vercel.com/token", "https://vercel.com/verify\x1b"} {
		if issuerEndpoint(vercelIssuer, endpoint) {
			t.Fatal("accepted untrusted endpoint")
		}
	}
}
