package mcp

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"gx/internal/model"
)

const LoginUsage = "usage: gx mcp login [--no-browser] NAME\n  --no-browser  print the address instead of opening it"

func loginNonce() (string, error) {
	var b [32]byte
	_, err := rand.Read(b[:])
	return base64.RawURLEncoding.EncodeToString(b[:]), err
}

func openLoginPage(ctx context.Context, address string) { startBrowser(ctx, address) }

// OpenBrowser opens an authorization URL if the current environment supports a browser.
func OpenBrowser(ctx context.Context, address string) bool {
	return canOpenBrowser() && startBrowser(ctx, address)
}

func startBrowser(ctx context.Context, address string) bool {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		command = exec.CommandContext(ctx, "open", address)
	case "windows":
		command = exec.CommandContext(ctx, "rundll32", "url.dll,FileProtocolHandler", address)
	default:
		command = exec.CommandContext(ctx, "xdg-open", address)
	}
	if command.Start() == nil {
		go command.Wait()
		return true
	}
	return false
}

func loginClient(ctx context.Context, s Server, m issuerMetadata, redirect string) (id, secret, method string, err error) {
	id, secret = s.oauth.ClientID, s.oauthSecret
	if id == "" && m.ClientMetadata {
		id = s.oauth.ClientMetadataURL
	}
	if id == "" {
		if m.Register == "" {
			return "", "", "", errors.New("authorization server requires a configured OAuth client ID")
		}
		payload, _ := json.Marshal(map[string]any{"client_name": "gx", "redirect_uris": []string{redirect}, "grant_types": []string{"authorization_code", "refresh_token"}, "response_types": []string{"code"}, "token_endpoint_auth_method": "none"})
		var result struct {
			ID     string `json:"client_id"`
			Secret string `json:"client_secret"`
			Method string `json:"token_endpoint_auth_method"`
		}
		if err = loginJSON(ctx, "POST", m.Register, bytes.NewReader(payload), &result); err != nil {
			return "", "", "", err
		}
		if result.ID == "" {
			return "", "", "", errors.New("authorization server returned no client ID")
		}
		id, secret, method = result.ID, result.Secret, result.Method
	}
	if method == "" {
		switch {
		case secret == "":
			method = "none"
		case slices.Contains(m.AuthMethods, "client_secret_post") && !slices.Contains(m.AuthMethods, "client_secret_basic"):
			method = "client_secret_post"
		default:
			method = "client_secret_basic"
		}
	}
	if !slices.Contains([]string{"none", "client_secret_basic", "client_secret_post"}, method) {
		return "", "", "", errors.New("unsupported OAuth client authentication method")
	}
	return id, secret, method, nil
}

type loginCallback struct {
	code, failure string
}

func parseLoginCallback(query, state string, meta issuerMetadata) (loginCallback, bool) {
	p, err := url.ParseQuery(query)
	if err != nil || len(p["state"]) != 1 || subtle.ConstantTimeCompare([]byte(p.Get("state")), []byte(state)) != 1 {
		return loginCallback{}, false
	}
	if (meta.CheckIssuer || p.Has("iss")) && (len(p["iss"]) != 1 || p.Get("iss") != meta.Issuer) {
		return loginCallback{}, false
	}
	if p.Has("error") {
		detail := p.Get("error_description")
		if strings.Trim(detail, oauthSpace+".") == "" {
			detail = p.Get("error")
		}
		return loginCallback{failure: model.RedactDiagnostic(detail)}, len(p["error"]) == 1 && p.Get("error") != "" && !p.Has("code")
	}
	return loginCallback{code: p.Get("code")}, len(p["code"]) == 1 && p.Get("code") != ""
}

func canOpenBrowser() bool {
	for _, key := range []string{"GX_NO_OPEN_BROWSER", "FX_NO_OPEN_BROWSER", "SSH_CONNECTION"} {
		if _, set := os.LookupEnv(key); set {
			return false
		}
	}
	return runtime.GOOS == "darwin" || runtime.GOOS == "windows" || os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

func (r *Runtime) signInAfterAdd(ctx context.Context, storage, cwd string, edit editRequest, out, notes io.Writer) error {
	_, err := r.Refresh(ctx, storage, cwd)
	s := r.server(edit.name)
	if err == nil {
		if s == nil || s.Source != "profile" || s.Transport != "http" || s.Status != "not_started" {
			return nil
		}
		// Another process may have replaced the definition after the add released its lock.
		expected := *s
		if err := expected.setIdentity(edit.definition); err != nil || expected.identity != s.identity {
			return nil
		}
		err = r.load(s)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err == nil {
		return nil
	}
	if storeUnreadable(err) {
		_, err = fmt.Fprintln(notes, err)
		return err
	}
	if !needsHTTPLogin(err) {
		_, err = fmt.Fprintf(notes, "Couldn't check whether %s needs a login: %s. gx mcp login %s signs in.\n", edit.name, safeText(err.Error()), edit.name)
		return err
	}
	if !canOpenBrowser() {
		_, err = fmt.Fprintf(out, "%s needs a login. Sign in with: gx mcp login %s\n", edit.name, edit.name)
		return err
	}
	if _, err := fmt.Fprintf(out, "%s needs a login.\n", edit.name); err != nil {
		return err
	}
	if err := r.login(ctx, storage, cwd, *s, out, true); err != nil && ctx.Err() == nil {
		_, writeErr := fmt.Fprintf(notes, "%s is added. Sign in later with: gx mcp login %s (%s)\n", edit.name, edit.name, safeText(err.Error()))
		return writeErr
	}
	return ctx.Err()
}

func (r *Runtime) withLoginContext(ctx context.Context, run func(context.Context) error) error {
	if r.WatchLogin != nil {
		return r.WatchLogin(ctx, run)
	}
	return run(ctx)
}

var listenLoginCallback = net.Listen

var errSignedOutDuringLogin = errors.New("signed out before the server answered")
var errConfigChangedDuringLogin = errors.New("the MCP config changed before the browser came back")

func (r *Runtime) login(ctx context.Context, storage, cwd string, s Server, out io.Writer, browser bool) error {
	run := func(ctx context.Context) error {
		return r.loginWith(ctx, storage, cwd, s, out, browser && canOpenBrowser(), listenLoginCallback, openLoginPage)
	}
	commands := r.LoginCommands
	if commands == nil {
		return run(ctx)
	}
	inventory := Runtime{WorkspaceOnly: r.WorkspaceOnly, EditorServers: r.EditorServers, EditorInventory: r.EditorInventory, AgentServers: r.AgentServers}
	defer inventory.Close()
	loginCtx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	finished := make(chan error, 1)
	go func() { finished <- run(loginCtx) }()
	for {
		select {
		case err := <-finished:
			return err
		case line, ok := <-commands:
			if !ok {
				commands = nil
				continue
			}

			if line == "/mcp list" || line == "/mcp list --json" {
				// List saved credentials without probing them or modifying the
				// runtime that owns the in-flight token verification.
				var listing strings.Builder
				err := inventory.Command(ctx, storage, cwd, strings.Fields(line)[1:], &listing, &listing)
				if err != nil {
					fmt.Fprintln(&listing, err)
				}
				if _, err := io.WriteString(out, listing.String()); err != nil {
					cancel(err)
					<-finished
					return err
				}
				continue
			}
			if line == "/mcp logout "+s.Name {
				// Stop the pending token before removing any saved grant. A
				// sign-out with no previous grant must also prevent a late save.
				cancel(errSignedOutDuringLogin)
				loginErr := <-finished
				logoutErr := r.Command(ctx, storage, cwd, []string{"logout", s.Name}, out, out)
				return errors.Join(loginErr, logoutErr)
			}
			if line != "/mcp remove "+s.Name {
				continue
			}
			// The browser check owns r. Use a separate command runtime for the
			// edit, then join the login before updating the session catalog.
			var message strings.Builder
			if err := Command(ctx, storage, cwd, []string{"remove", s.Name}, &message, &message); err != nil {
				fmt.Fprintln(out, err)
				continue
			}
			cancel(errConfigChangedDuringLogin)
			err := <-finished
			r.dropServer(s.Name)
			delete(r.startupRetries, s.Name)
			delete(r.challenges, s.Name)
			_, refreshErr := r.Refresh(ctx, storage, cwd)
			if _, printErr := io.WriteString(out, message.String()); printErr != nil {
				return errors.Join(err, refreshErr, printErr)
			}
			return errors.Join(err, refreshErr)
		}
	}
}

func (r *Runtime) loginWith(ctx context.Context, storage, cwd string, s Server, out io.Writer, browser bool, listen func(string, string) (net.Listener, error), open func(context.Context, string)) (loginErr error) {
	// Run after the callback server and the login lock have been released.
	defer func(parent context.Context) {
		if loginErr == nil {
			RetrySignOuts(parent, storage)
		}
	}(ctx)
	if s.Transport == "stdio" {
		return fmt.Errorf("%s runs a command, so it has no login.", safeText(s.Name))
	}
	if s.Source == "acp" {
		return errors.New("editor-provided MCP servers do not have a profile login")
	}
	if s.Status != "not_started" {
		if s.Status == "waiting_for_approval" {
			return fmt.Errorf("%s is waiting for approval: gx mcp approve %s.", safeText(s.Name), commandWord(s.Name))
		}
		return fmt.Errorf("%s is %s.", safeText(s.Name), s.statusText())
	}
	kind, reason := "sign_in_failed", "store_unreadable"
	defer func(parent context.Context) {
		if loginErr != nil {
			cause := context.Cause(parent)
			switch cause {
			case errSignedOutDuringLogin, errConfigChangedDuringLogin:
				if cause == errSignedOutDuringLogin {
					reason = "signed_out"
				} else {
					reason = "config_changed"
				}
				kind = "sign_in_failed"
				loginErr = fmt.Errorf("Couldn't sign in to %s: %w.", s.Name, cause)
			default:
				if errors.Is(loginErr, context.Canceled) || errors.Is(parent.Err(), context.Canceled) {
					reason = "cancelled"
				}
			}
		}
		if challenge, ok := r.challenges[s.Name]; ok && kind == "sign_in_failed" && reason == "login_refused" {
			challenge.refusedNew = time.Now()
			r.challenges[s.Name] = challenge
		}
		if reason != "" {
			signIns.record(s.Name, kind, reason)
		}
	}(ctx)
	previous, existed, err := storedCredential(ctx, storage, cwd, s, nil)
	if err != nil {
		return signInStoreError("sign in to", s.Name, storage, err)
	}
	port := int(s.oauth.CallbackPort)
	ln, err := listen("tcp4", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		reason = ""
		// No sign-in started. Windows returns the native Winsock WSAEADDRINUSE.
		if port != 0 && (errors.Is(err, syscall.EADDRINUSE) || runtime.GOOS == "windows" && errors.Is(err, syscall.Errno(10048))) {
			return fmt.Errorf("Couldn't sign in to %s: port %d is in use, maybe by another app signing in. Try again once it's free.", safeText(s.Name), port)
		}
		return errors.New("couldn't bind the MCP sign-in callback port")
	}
	defer ln.Close()
	ctx, stop := context.WithTimeout(ctx, 5*time.Minute)
	defer stop()
	reason = "discovery"
	probe, _ := probeLogin(ctx, s, "")
	if probe != nil {
		probe.Body.Close()
		// This explicit probe omits the bearer. It establishes a missing login
		// only when no credential exists for the server.
		if !existed && probe.StatusCode == http.StatusUnauthorized {
			r.observeLogin(&s, httpStatusError(http.StatusUnauthorized))
			r.publishCompletions("")
		}
	}
	meta, resource, scopes, err := discoverLogin(ctx, s, probe)
	if err != nil {
		return err
	}
	redirect := "http://" + ln.Addr().String() + "/callback"
	reason = "registration"
	id, secret, method, err := loginClient(ctx, s, meta, redirect)
	if err != nil {
		return err
	}
	reason = "response"
	state, err := loginNonce()
	if err != nil {
		return err
	}
	verifier, err := loginNonce()
	if err != nil {
		return err
	}
	digest := sha256.Sum256([]byte(verifier))
	page, _ := url.Parse(meta.Authorize)
	q := page.Query()
	for k, v := range map[string]string{"response_type": "code", "client_id": id, "redirect_uri": redirect, "resource": resource, "state": state, "code_challenge_method": "S256", "code_challenge": base64.RawURLEncoding.EncodeToString(digest[:])} {
		q.Set(k, v)
	}
	if len(scopes) > 0 {
		q.Set("scope", strings.Join(scopes, " "))
	}
	page.RawQuery = q.Encode()
	callback := make(chan loginCallback, 1)
	srv := http.Server{ReadHeaderTimeout: 5 * time.Second, MaxHeaderBytes: 16 << 10, Handler: http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Referrer-Policy", "no-referrer")
		answer, valid := parseLoginCallback(req.URL.RawQuery, state, meta)
		if req.Method != "GET" || req.Host != ln.Addr().String() || req.URL.EscapedPath() != "/callback" || !valid {
			http.Error(w, "Invalid callback.", 400)
			return
		}
		select {
		case callback <- answer:
			fmt.Fprintln(w, "Return to gx to see the sign-in result.")
		default:
			http.Error(w, "Callback already received.", 409)
		}
	})}
	stopped := make(chan error, 1)
	go func() { stopped <- srv.Serve(ln) }()
	defer srv.Close()
	if _, err = fmt.Fprintf(out, "Open this address in a browser and approve:\n  %s\n", page.String()); err != nil {
		return err
	}
	if browser {
		open(ctx, page.String())
	}
	if r.LoginReadLine != nil {
		if _, err := fmt.Fprintln(out, "Then paste the address the browser ends on here, or wait if it comes back on its own."); err != nil {
			return err
		}
		readCtx, cancelRead := context.WithCancel(ctx)
		done := make(chan struct{})
		defer func() { cancelRead(); <-done }()
		go func() {
			defer close(done)
			for readCtx.Err() == nil {
				line, err := r.LoginReadLine(readCtx)
				address, query, ok := strings.Cut(strings.TrimSpace(line), "?")
				if ok && len(line) <= 16<<10 && address == redirect && !strings.Contains(query, "#") {
					if answer, valid := parseLoginCallback(query, state, meta); valid {
						select {
						case callback <- answer:
						case <-readCtx.Done():
						}
						return
					}
				}
				if err != nil {
					return
				}
			}
		}()
	}
	var answer loginCallback
	select {
	case <-ctx.Done():
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			reason = "browser_timeout"
		}
		return ctx.Err()
	case <-stopped:
		return errors.New("MCP callback server stopped")
	case answer = <-callback:
	}
	code := answer.code
	if code == "" {
		return loginFailure(s.Name, "the sign-in page returned an error", strings.ReplaceAll(answer.failure, state, "[redacted]"))
	}
	reason = "redemption"
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {redirect}, "code_verifier": {verifier}, "resource": {resource}}
	resp, err := postOAuthForm(ctx, meta.Token, method, id, secret, form, 30*time.Second)
	const redemption = "it didn't accept the sign-in"
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return loginFailure(s.Name, redemption, "its token endpoint couldn't be reached")
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, (1<<20)+1))
	defer clear(raw)
	if err != nil || len(raw) > 1<<20 {
		return loginFailure(s.Name, redemption, "couldn't read its token response")
	}
	token, detail := parseLoginToken(resp.StatusCode, raw, code, verifier, secret)
	if token.Access == "" {
		return loginFailure(s.Name, redemption, detail)
	}
	grant := map[string]any{"access": token.Access, "refresh": token.Refresh, "client_id": id, "method": method, "resource": resource, "token_endpoint": meta.Token, "revocation_endpoint": meta.Revoke, "scope": scopes, "step_up": []string{}}
	if secret != "" {
		grant["client_secret"] = secret
	}
	if token.Expires != nil {
		ms := int64(min(*token.Expires, math.MaxInt32)) * 1000
		grant["expires_at_ms"] = time.Now().UnixMilli() + ms
		grant["skew_ms"] = min(int64(30000), ms/2)
	}
	data, err := json.Marshal(grant)
	if err != nil {
		return err
	}
	replacement := string(data)
	checked := false
	reason = "login_refused"
	var rejected error
	for attempt := 0; attempt < 2; attempt++ {
		response, e := probeLogin(ctx, s, token.Access)
		if response != nil {
			response.Body.Close()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e != nil || response.StatusCode >= 500 {
			if rejected != nil {
				return rejected
			}
			break
		}
		if response.StatusCode == 403 {
			if bearerParameters(response.Header)["error"] == "insufficient_scope" {
				checked = true
				break
			}
			return errors.New("MCP server refused the new login")
		}
		if response.StatusCode != 401 {
			checked = true
			break
		}
		rejected = fmt.Errorf("Couldn't sign in to %s: %w.", s.Name, refusedLogin(s.Name, "new", token.Access, response.Header))
		if attempt != 0 || token.Refresh == nil || *token.Refresh == "" {
			return rejected
		}
		c := savedGrant{TokenEndpoint: meta.Token, Resource: &resource, ClientID: &id, Secret: secret, Method: method, Refresh: *token.Refresh}
		renewed, e := c.refresh(ctx, replacement)
		if e != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return rejected
		}
		replacement = *renewed
		token.Access = c.Access
	}
	reason = "store_write_failed"
	lock, err := lockLogin(ctx, storage, cwd, s)
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err = r.Refresh(ctx, storage, cwd); err != nil {
		return err
	}
	if !sameServer(&s, r.server(s.Name)) {
		reason = "config_changed"
		return errors.New("MCP server changed during sign-in")
	}
	// A confirmed interactive login supersedes an independently updated grant.
	// If the original grant was deleted during the check, respect the sign-out.
	edit := credentialEdit{replacement: &replacement, expectAbsent: !existed && !checked, requirePresent: existed}
	if existed && !checked {
		edit.expected = &previous
	}
	if _, changed, err := storedCredential(ctx, storage, cwd, s, &edit); err != nil {
		kind = "not_saved"
		return err
	} else if !changed {
		reason = "signed_out"
		return fmt.Errorf("Couldn't sign in to %s: %w.", s.Name, errSignedOutDuringLogin)
	}

	if r.starting[s.Name] != nil {
		r.discardStartup(s.Name)
	}
	r.dropServer(s.Name)
	delete(r.failures, s.Name)
	delete(r.startupRetries, s.Name)
	delete(r.challenges, s.Name)
	r.publishCompletions("")
	kind, reason = "signed_in", "none"
	if !checked {
		kind = "signed_in_unchecked"
		_, err = fmt.Fprintf(out, "Signed in to %s, but gx couldn't check the login with it.\n", safeText(s.Name))
		return err
	}
	_, err = fmt.Fprintf(out, "Signed in to %s.\n", safeText(s.Name))
	return err
}
