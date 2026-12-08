package googleauth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"gx/internal/gateway"
	"gx/internal/profile"
)

// Desktop app credentials belong to the distributor and are supplied at build time.
var desktopClientID, desktopClientSecret string

type LoginUI struct {
	ConfirmConsent func(context.Context) (bool, error)
	Present        func(string)
	Notice         func(string)
	ReadLine       func(context.Context) (string, error)
}

// ConnectedNotice identifies the granted account on a single terminal line.
func ConnectedNotice(email string) string {
	return fmt.Sprintf("Google AI Ultra plan connected (%s).\nRequests follow the Gemini API Unpaid Services Terms: https://ai.google.dev/gemini-api/terms#unpaid-services", displayEmail(email))
}

func displayEmail(email string) string {
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, email)
}

func Login(ctx context.Context, ui LoginUI) (string, error) {
	if desktopClientID == "" || desktopClientSecret == "" {
		return "", errClientUnavailable
	}
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return "", err
	}
	email, err := loginWithConsent(ctx, ui, func(force bool) (string, error) {
		if err := checkSignInStorage(ctx, path); err != nil {
			return "", fmt.Errorf("Google sign-in credential storage is unavailable: %w", err)
		}
		listener, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			return "", err
		}
		ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
		defer cancel()
		return serveLogin(ctx, listener, desktopClientID, desktopClientSecret, http.DefaultClient, tokenEndpoint, path, ui, force)
	})
	if err == nil {
		_, err = profile.SetGoogleCredentialSource(filepath.Dir(path), "")
	}
	return email, err
}

func loginWithConsent(ctx context.Context, ui LoginUI, attempt func(bool) (string, error)) (string, error) {
	email, err := attempt(false)
	if !errors.Is(err, errScopeMissing) || ui.ConfirmConsent == nil {
		return email, err
	}
	retry, confirmErr := ui.ConfirmConsent(ctx)
	if confirmErr != nil {
		return "", confirmErr
	}
	if !retry {
		return "", err
	}
	return attempt(true)
}

func serveLogin(ctx context.Context, listener net.Listener, id, secret string, client *http.Client, endpoint, path string, ui LoginUI, forceConsent bool) (string, error) {
	defer listener.Close()
	addr := listener.Addr().(*net.TCPAddr)
	flow, err := prepareBrowser(id, secret, addr.Port)
	if err != nil {
		return "", err
	}
	ctx, stopExchange := context.WithCancel(ctx)
	complete := func(callback string) (string, error) {
		result, err := flow.exchangeCallback(ctx, client, endpoint, callback, time.Now())
		if err != nil {
			return "", err
		}
		if err := saveExchange(ctx, path, result); err != nil {
			return "", err
		}
		return result.Account.Email, nil
	}
	type outcome struct {
		email string
		err   error
	}
	completed := make(chan outcome, 1)
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Host != addr.String() || r.URL.EscapedPath() != "/oauth2callback" {
			http.NotFound(w, r)
			return
		}
		callback := flow.grant.Redirect + "?" + r.URL.RawQuery
		email, err := complete(callback)
		if errors.Is(err, errCallbackState) || errors.Is(err, errCallbackReplay) || errors.Is(err, errCallback) {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			http.Error(w, "Google sign-in failed. Return to gx.", http.StatusBadRequest)
		} else {
			fmt.Fprintln(w, "Signed in to Google. Return to gx.")
		}
		select {
		case completed <- outcome{email, err}:
		default:
		}
	})
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(listener) }()
	defer func() {
		stopExchange()
		// A browser handler may still be recording a grant for revocation.
		shutdown, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			srv.Close()
		}
	}()
	ui.Present(flow.authorizationURL(forceConsent))
	type inputLine struct {
		text string
		err  error
	}
	var input chan inputLine
	if ui.ReadLine != nil {
		input = make(chan inputLine)
		readCtx, stop := context.WithCancel(ctx)
		readerDone := make(chan struct{})
		defer func() { stop(); <-readerDone }()
		go func(out chan<- inputLine) {
			defer close(readerDone)
			defer close(out)
			for readCtx.Err() == nil {
				line, err := ui.ReadLine(readCtx)
				select {
				case out <- inputLine{line, err}:
				case <-readCtx.Done():
					return
				}
				if err != nil {
					return
				}
			}
		}(input)
	}
	for {
		select {
		case line, ok := <-input:
			if !ok {
				input = nil
				continue
			}
			if line.err != nil && !errors.Is(line.err, io.EOF) {
				return "", line.err
			}
			if len(line.text) > 4096 {
				return "", errors.New("Google callback URL exceeds 4096 bytes")
			}
			if line.text == "" {
				continue
			}
			email, err := complete(line.text)
			switch {
			case errors.Is(err, errCallbackReplay):
				continue
			case errors.Is(err, errCallback):
				ui.Notice("Paste the full callback URL from your browser (http://127.0.0.1:.../oauth2callback?...).")
			case errors.Is(err, errCallbackState):
				ui.Notice("Ignored callback URL for a different sign-in attempt. Paste the current callback URL or finish in the browser.")
			default:
				return email, err
			}

		case result := <-completed:
			return result.email, result.err
		case <-ctx.Done():
			return "", ctx.Err()
		case err := <-stopped:
			return "", err
		}
	}
}
