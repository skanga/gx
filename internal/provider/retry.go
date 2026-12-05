package provider

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"strconv"
	"syscall"
	"time"

	"gx/internal/model"
)

func connectionFailure(err error) error {
	var timed *phaseTimeout
	if errors.As(err, &timed) {
		label := "Connection lost"
		if timed.phase == firstResponsePhase {
			label = fmt.Sprintf("%s did not send a first response within %d ms; raise timeouts.first_response_ms", timed.connection, timed.bound.Milliseconds())
		}
		return &model.RetryFailure{Cause: "dropped", Label: label, Err: timed}
	}
	failure := errors.New("provider connection failed")
	var dns *net.DNSError
	if errors.As(err, &dns) || errors.Is(err, syscall.ENETUNREACH) || errors.Is(err, syscall.EHOSTUNREACH) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.ENETDOWN) || errors.Is(err, syscall.EADDRNOTAVAIL) {
		return &model.RetryFailure{Cause: "offline", Label: "Offline", Err: failure}
	}
	var ne net.Error
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.As(err, &ne) && ne.Timeout() {
		return &model.RetryFailure{Cause: "dropped", Label: "Connection lost", Err: failure}
	}
	return failure
}

func streamReadFailure(err error) error {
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

func responseFailure(resp *http.Response, quota bool) error {
	err := fmt.Errorf("provider returned HTTP %d", resp.StatusCode)
	cause, label := "server", "Gateway error"
	switch n := resp.StatusCode; {
	case n == 429 && !quota:
		cause, label = "rate_limited", "Rate limited"
	case n >= 500 && n <= 599 && n != 501 && n != 505:
	default:
		return err
	}
	seconds, _ := strconv.ParseUint(resp.Header.Get("Retry-After"), 10, 64)
	delay := time.Duration(min(seconds, uint64(math.MaxInt64/int64(time.Second)))) * time.Second
	return &model.RetryFailure{Cause: cause, Label: label, After: delay, Err: err}
}
