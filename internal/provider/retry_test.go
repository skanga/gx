package provider

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"gx/internal/model"
)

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
		if err == nil || errors.As(err, &failure) {
			t.Fatal(err)
		}
	}
}
