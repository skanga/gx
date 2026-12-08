package googleauth

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"time"

	"gx/internal/gateway"
)

// Desktop app credentials belong to the distributor and are supplied at build time.
var desktopClientID, desktopClientSecret string

func Login(ctx context.Context, present func(string)) error {
	if desktopClientID == "" || desktopClientSecret == "" {
		return errClientUnavailable
	}
	path, err := gateway.ProfileKeyPath(SessionFile)
	if err != nil {
		return err
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	return serveLogin(ctx, listener, desktopClientID, desktopClientSecret, http.DefaultClient, "https://oauth2.googleapis.com/token", path, present)
}

func serveLogin(ctx context.Context, listener net.Listener, id, secret string, client *http.Client, endpoint, path string, present func(string)) error {
	defer listener.Close()
	addr := listener.Addr().(*net.TCPAddr)
	flow, err := prepareBrowser(id, secret, addr.Port)
	if err != nil {
		return err
	}
	completed := make(chan error, 1)
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, MaxHeaderBytes: 8192}
	srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.Host != addr.String() || r.URL.EscapedPath() != "/oauth2callback" {
			http.NotFound(w, r)
			return
		}
		callback := flow.grant.Redirect + "?" + r.URL.RawQuery
		result, err := flow.exchangeCallback(ctx, client, endpoint, callback, time.Now())
		if errors.Is(err, errCallbackState) || errors.Is(err, errCallbackReplay) || errors.Is(err, errCallback) {
			http.NotFound(w, r)
			return
		}
		if err == nil {
			err = saveExchange(ctx, path, result)
		}
		w.Header().Set("Cache-Control", "no-store")
		if err != nil {
			http.Error(w, "Google sign-in failed. Return to gx.", http.StatusBadRequest)
		} else {
			fmt.Fprintln(w, "Signed in to Google. Return to gx.")
		}
		select {
		case completed <- err:
		default:
		}
	})
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(listener) }()
	defer srv.Close()
	present(flow.authorizationURL())
	select {
	case err := <-completed:
		shutdown, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		srv.Shutdown(shutdown)
		return err
	case <-ctx.Done():
		return ctx.Err()
	case err := <-stopped:
		return err
	}
}
