package provider

import (
	"errors"
	"net/http"
	"testing"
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
