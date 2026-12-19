package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"os"
	"strconv"
	"syscall"
	"time"

	"gx/internal/model"
	"gx/internal/netdiag"
)

var errProviderConnection = errors.New("provider connection failed")

// TransportError carries a stable code and a local diagnostic. A transport's original error
// can include the full URL, request headers, or credential helper output.
type TransportError struct {
	Code    string
	message string
}

var ErrUnexpectedSocket = TransportError{"Unexpected", "unexpected"}

func (e TransportError) ProviderErrorCode() string { return e.Code }
func (e TransportError) Error() string             { return e.message }
func (e TransportError) Unwrap() error             { return errProviderConnection }

func connectionFailure(err error) error {
	var timed *phaseTimeout
	if errors.As(err, &timed) {
		label := "Connection lost"
		if timed.phase == firstResponsePhase {
			label = fmt.Sprintf("%s did not send a first response within %d ms; raise timeouts.first_response_ms", timed.connection, timed.bound.Milliseconds())
		}
		return &model.RetryFailure{Cause: "dropped", Label: label, Err: timed}
	}
	var dns *net.DNSError
	var code TransportError
	switch {
	case errors.As(err, &dns):
		code = TransportError{"NameServerFailure", "DNS lookup failed"}
		if dns.IsNotFound {
			code = TransportError{"UnknownHostName", "cannot resolve host"}
		}
	case errors.Is(err, syscall.ENETUNREACH):
		code = TransportError{"NetworkUnreachable", "network unreachable"}
	case errors.Is(err, syscall.EHOSTUNREACH):
		code = TransportError{"HostUnreachable", "host unreachable"}
	case errors.Is(err, syscall.ECONNREFUSED):
		code = TransportError{"ConnectionRefused", "connection refused"}
	case errors.Is(err, syscall.ENETDOWN):
		code = TransportError{"NetworkDown", "network is down"}
	case errors.Is(err, syscall.EADDRNOTAVAIL):
		code = TransportError{"AddressUnavailable", "address unavailable"}
	}
	if code.Code != "" {
		return &model.RetryFailure{Cause: "offline", Label: "Offline", Err: code}
	}
	var op *os.SyscallError
	if errors.As(err, &op) && (errors.Is(op, syscall.EPERM) || errors.Is(op, syscall.EACCES)) {
		switch op.Syscall {
		case "socket":
			now := time.Now().UTC().Truncate(time.Millisecond)
			number, name := syscall.EPERM, "EPERM"
			if errors.Is(op, syscall.EACCES) {
				number, name = syscall.EACCES, "EACCES"
			}
			netdiag.Process.RecordOSError(netdiag.OSError{At: now, AtMS: now.UnixMilli(), Call: "connect", Errno: int(number), Name: name})
			return &model.RetryFailure{Cause: "dropped", Label: "Connection lost", Err: ErrUnexpectedSocket}
		case "connect":
			return TransportError{"AccessDenied", "access denied"}
		}
	}
	var ne net.Error
	switch {
	case errors.Is(err, syscall.ECONNRESET):
		code = TransportError{"ConnectionResetByPeer", "connection reset"}
	case errors.Is(err, syscall.EPIPE):
		code = TransportError{"BrokenPipe", "broken pipe"}
	case errors.As(err, &ne) && ne.Timeout():
		code = TransportError{"ConnectionTimedOut", "connection timed out"}
	}
	if code.Code != "" {
		return &model.RetryFailure{Cause: "dropped", Label: "Connection lost", Err: code}
	}
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return &model.RetryFailure{Cause: "dropped", Label: "Connection lost", Err: errProviderConnection}
	}
	return errProviderConnection
}

func streamReadFailure(err error) error {
	var frame StreamDecodeError
	if errors.As(err, &frame) {
		return err
	}
	var retry *model.RetryFailure
	if errors.As(connectionFailure(err), &retry) {
		return retry
	}
	return errors.New("provider stream read failed")
}

// EOF is valid only when the protocol has already accepted its finish marker.
func incompleteStream() error {
	return &model.RetryFailure{Cause: "dropped", Label: "Connection lost", Err: errIncomplete}
}

func quotaExceeded(raw []byte) bool {
	type detail struct {
		Code, Type string
		Error      *struct{ Code, Type string }
	}
	var reply struct {
		Code                 string
		Error, ProviderError detail
	}
	if json.Unmarshal(raw, &reply) != nil {
		return false
	}
	for _, code := range []string{reply.Code, reply.Error.Code, reply.Error.Type, reply.ProviderError.Code, reply.ProviderError.Type} {
		if code == "insufficient_quota" {
			return true
		}
	}
	for _, d := range []detail{reply.Error, reply.ProviderError} {
		if d.Error != nil && (d.Error.Code == "insufficient_quota" || d.Error.Type == "insufficient_quota") {
			return true
		}
	}
	return false
}

// A stream error uses the same backoff and notices as the equivalent HTTP status.
func serverFailure(err error) *model.RetryFailure {
	return &model.RetryFailure{Cause: "server", Label: "Gateway error", Err: err}
}

func rateLimitFailure(err error) *model.RetryFailure {
	return &model.RetryFailure{Cause: "rate_limited", Label: "Rate limited", Err: err}
}

type httpFailure struct {
	updatesRefused bool
	status         int
	quota          bool
	detail         string
}

type gatewayRequestRejected struct {
	httpFailure
	reason string
}

func (e gatewayRequestRejected) Error() string {
	base := e.httpFailure.Error()
	if e.detail == "" && e.reason != "" {
		return base + ": " + e.reason
	}
	return base
}

func (e gatewayRequestRejected) RecoveryNotice() string {
	if e.reason != "" {
		return e.reason
	}
	return e.Error()
}

func (gatewayRequestRejected) Unwrap() error { return model.ErrRequestRejected }

// SignInExpired carries an opaque credential fingerprint for comparing
// a saved login after restart. The access token stays in the credential store.
type SignInExpired struct {
	httpFailure
	Account     string
	Fingerprint string
	Provider    string
	cause       error
}

func (e *SignInExpired) Unwrap() error { return e.cause }

type gatewayCreditFailure struct{ httpFailure }

func (gatewayCreditFailure) Unwrap() error       { return model.ErrOutOfCredits }
func (gatewayCreditFailure) FailureKind() string { return "quota_exhausted" }

func (e httpFailure) HTTPStatus() int { return e.status }

func (e httpFailure) Error() string {
	if e.detail != "" {
		return e.detail
	}
	return fmt.Sprintf("provider returned HTTP %d", e.status)
}
func (e httpFailure) FailureKind() string {
	switch e.status {
	case 400:
		return "invalid_request"
	case 401:
		return "unauthorized"
	case 403:
		return "forbidden"
	case 413:
		return "request_too_large"
	case 429:
		if e.quota {
			return "quota_exhausted"
		}
		return "rate_limited"
	case 502:
		return "bad_gateway"
	case 503:
		return "unavailable"
	case 504:
		return "gateway_timeout"
	}
	if e.status >= 500 && e.status < 600 && e.status != 501 && e.status != 505 {
		return "server_error"
	}
	return "provider_error"
}

func responseFailure(resp *http.Response, quota bool) error {
	err := httpFailure{status: resp.StatusCode, quota: quota}
	var failure *model.RetryFailure
	switch n := resp.StatusCode; {
	case n == 429 && !quota:
		failure = rateLimitFailure(err)
	case n >= 500 && n <= 599 && n != 501 && n != 505:
		failure = serverFailure(err)
	default:
		return err
	}
	seconds, _ := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 64)
	failure.After = time.Duration(min(seconds, uint64(math.MaxInt64/int64(time.Second)))) * time.Second
	return failure
}
