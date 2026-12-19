package provider

import (
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"syscall"
	"testing"
	"testing/iotest"
	"time"

	"gx/internal/model"
)

func TestTransportErrorsExposeSafeCodes(t *testing.T) {
	for _, tc := range []struct {
		err         error
		code, cause string
	}{
		{os.NewSyscallError("socket", syscall.EPERM), "Unexpected", "dropped"},
		{os.NewSyscallError("connect", syscall.EACCES), "AccessDenied", ""},
		{syscall.ECONNREFUSED, "ConnectionRefused", "offline"},
		{&net.DNSError{IsNotFound: true}, "UnknownHostName", "offline"},
		{syscall.ECONNRESET, "ConnectionResetByPeer", "dropped"},
	} {
		err := connectionFailure(&url.Error{Op: "Post", URL: "https://example.invalid/private-token", Err: tc.err})
		var transport TransportError
		var retry *model.RetryFailure
		if !errors.As(err, &transport) || transport.Code != tc.code || strings.Contains(err.Error(), "private-token") || !errors.Is(err, errProviderConnection) {
			t.Fatalf("error = %v, code = %q, want %q", err, transport.Code, tc.code)
		}
		if errors.As(err, &retry) != (tc.cause != "") || retry != nil && retry.Cause != tc.cause {
			t.Fatalf("%s: retry = %+v", tc.code, retry)
		}
	}
}

func TestHTTPRecoveryClassification(t *testing.T) {
	for _, tc := range []struct {
		status      int
		body, cause string
	}{
		{429, `{"error":{"code":"rate_limit_exceeded"}}`, "rate_limited"},
		{429, `{"providerError":{"error":{"type":"insufficient_quota"}}}`, ""},
		{500, "", "server"}, {502, "", "server"}, {503, "", "server"}, {504, "", "server"}, {599, "", "server"},
		{501, "", ""}, {505, "", ""}, {400, "", ""}, {403, "", ""}, {404, "", ""},
	} {
		e := responseFailure(&http.Response{StatusCode: tc.status, Header: http.Header{"Retry-After": {"999"}}}, quotaExceeded([]byte(tc.body)))
		var retry *model.RetryFailure
		if errors.As(e, &retry) != (tc.cause != "") || retry != nil && (retry.Cause != tc.cause || retry.After != 999*time.Second) {
			t.Fatal(tc, e, retry)
		}
	}
}

func TestStreamRetryRequiresMissingFinishOrTransportFailure(t *testing.T) {
	for _, wire := range []string{"", events("[DONE]"), events(`{"choices":[{"delta":{"content":"ab"}}]}`)} {
		_, err := readStream(strings.NewReader(wire), false, nil)
		var failure *model.RetryFailure
		if !errors.As(err, &failure) || failure.Cause != "dropped" {
			t.Fatalf("%q: %v", wire, err)
		}
	}
	for _, read := range []func(io.Reader) (model.Message, error){
		func(r io.Reader) (model.Message, error) { return readStream(r, true, nil) },
		func(r io.Reader) (model.Message, error) { return readStream(r, false, nil) },
		func(r io.Reader) (model.Message, error) { return readAnthropic(r, nil, true) },
	} {
		for _, input := range []io.Reader{strings.NewReader(""), iotest.ErrReader(io.ErrUnexpectedEOF)} {
			_, err := read(input)
			var failure *model.RetryFailure
			if !errors.As(err, &failure) || failure.Cause != "dropped" {
				t.Fatal(err)
			}
		}
		_, err := read(strings.NewReader(events("bad json")))
		var failure *model.RetryFailure
		if !errors.As(err, &failure) || failure.Cause != "unreadable" {
			t.Fatal(err)
		}
		for _, bad := range []string{`{"type":"ping","type":"ping"}`, `{"choices":[],"choices":[]}`, strings.Repeat("[", 65), `{"type":42}`} {
			_, err := read(strings.NewReader(events(bad)))
			if err == nil || errors.As(err, &failure) {
				t.Fatalf("expected permanent failure for %q: %v", bad, err)
			}
		}
	}
}

func TestExplicitStreamErrorRecovery(t *testing.T) {
	for _, tc := range []struct{ wire, cause string }{
		{`{"type":"response.failed","response":{"error":{"code":"server_error"}}}`, "server"},
		{`{"type":"response.done","response":{"status":"failed","error":{"code":"server_error"}}}`, "server"},
		{`{"type":"response.done","response":{"error":{"code":"rate_limit_exceeded"}}}`, "rate_limited"},
		{`{"type":"error","code":"rate_limit_exceeded"}`, "rate_limited"},
		{`{"type":"response.failed","response":{"status":"completed","error":{"code":"server_error"}}}`, ""},
		{`{"type":"response.failed","response":{"error":{"code":"invalid_prompt"}}}`, ""},
		{`{"type":"error","code":"insufficient_quota"}`, ""},
		{`{"type":"error","code":"unknown_code"}`, ""},
		{`{"type":"response.incomplete","response":{"status":"incomplete"}}`, "server"},
		{`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"something_new"}}}`, "server"},
		{`{"type":"response.done","response":{"status":"cancelled"}}`, "server"},
		{`{"type":"response.incomplete","response":{"incomplete_details":{"reason":"content_filter"}}}`, ""},
	} {
		msg, err := readStream(strings.NewReader(events(tc.wire)), true, nil)
		var retry *model.RetryFailure
		if err == nil || len(msg.Calls) != 0 || errors.As(err, &retry) != (tc.cause != "") || retry != nil && retry.Cause != tc.cause {
			t.Fatal(tc, msg, err)
		}
	}
	for kind, want := range map[string]string{"rate_limit_error": "rate_limited", "overloaded_error": "server", "api_error": "server", "timeout_error": "server", "authentication_error": "", "invalid_request_error": "", "unknown": ""} {
		msg, err := readAnthropic(strings.NewReader(events(`{"type":"error","error":{"type":"`+kind+`"}}`)), nil, true)
		var retry *model.RetryFailure
		if err == nil || len(msg.Calls) != 0 || errors.As(err, &retry) != (want != "") || retry != nil && retry.Cause != want {
			t.Fatal(kind, msg, err)
		}
	}
}
