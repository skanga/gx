package mcp

import (
	"context"
	"testing"
	"time"
)

func TestBrowserDestination(t *testing.T) {
	for _, tc := range []struct {
		raw, host string
		err       error
	}{
		{"HTTPS://exämple.test/a?token=x", "exämple.test", nil},
		{"https://%6cocalhost:443/x", "localhost", nil},
		{"http://LOCALHOST:8080/", "LOCALHOST", nil}, {"http://[::1]:0/", "[::1]", nil},
		{"http://127.0.0.1/", "127.0.0.1", nil},
		{"http://%6cocalhost/", "", unsafeDestination}, {"http://localhoſt/", "", unsafeDestination},
		{"http://a.localhost/", "", unsafeDestination}, {"http://127.1/", "", unsafeDestination},
		{"http://127.0.0.2/x", "", unsafeDestination}, {"http://example.test/x", "", unsafeDestination},
		{" https://example.test/x", "", malformedRound}, {"https://example.test/x ", "", malformedRound},
		{"https://[::1]\u00a0", "", malformedRound}, {"https://[::1]:foo]", "", malformedRound},
		{"ftp://x/y", "", unsafeDestination}, {"javascript:1", "", malformedRound},
		{"https://user:pw@x/y", "", malformedRound}, {"https://x /y", "", malformedRound},
		{"https://[]/", "", malformedRound}, {"https://[::1]x:80/y", "", malformedRound},
		{"https://[::1]:65536/", "", malformedRound}, {"https://x:/", "", malformedRound},
		{"https://x%2fevil/a", "", malformedRound}, {"https://x\\@other/y", "", malformedRound},
	} {
		got, err := browserRequest(tc.raw)
		if err != tc.err || err == nil && (got.Host != tc.host || got.URL != tc.raw) {
			t.Errorf("%q: got %+v %v, want %q %v", tc.raw, got, err, tc.host, tc.err)
		}
	}
}

func TestURLRoundChecksAllQuestionsBeforeConsent(t *testing.T) {
	valid := `{"method":"elicitation/create","params":{"mode":"url","message":"Authorize?","url":"https://example.test/x"}}`
	for _, tc := range []struct {
		url string
		err error
	}{
		{`"http://other.test/x"`, unsafeDestination},
		{`"https://user@example.test/x"`, malformedRound},
		{`"https:\/\/example.test/x"`, malformedRound},
		{`null`, malformedRound},
	} {
		result, err := object([]byte(`{"inputRequests":{"first":` + valid + `,"second":{"method":"elicitation/create","params":{"mode":"url","message":"Continue?","url":` + tc.url + `}}}}`))
		if err != nil {
			t.Fatal(err)
		}
		requests, err := inputRequests(result)
		if err != nil {
			t.Fatal(err)
		}
		_, _, err = answerConfirmations(context.Background(), "example", requests, 0, func(context.Context, string, Form) (FormAnswer, error) {
			t.Fatal("asked before validating both requests")
			return FormAnswer{}, nil
		})
		if err != tc.err {
			t.Errorf("%s: %v", tc.url, err)
		}
	}
}

func TestLegacyEditorURLCannotCompleteAReusedID(t *testing.T) {
	for _, ending := range []string{"expired", "disconnected", "session renewed", "declined"} {
		t.Run(ending, func(t *testing.T) {
			var urls legacyEditorURLs
			peer, cancel := context.WithCancel(context.Background())
			defer cancel()
			old := urls.reserve("source", peer)
			if old == nil || urls.reserve("source", peer) != nil {
				t.Fatal("source ID must have one claimant")
			}
			urls.complete("source")
			switch ending {
			case "expired":
				old.expires = time.Now().Add(-time.Second)
			case "disconnected":
				urls.detach(peer)
			case "session renewed":
				urls.reset()
			case "declined":
				urls.answer(old, nil)
			}
			next := urls.reserve("source", nil)
			if next == nil {
				t.Fatal("released source ID still reserved")
			}
			urls.answer(old, func() { t.Error("superseded consent published") })
			published := 0
			urls.answer(next, func() { published++ })
			if published != 0 {
				t.Fatal("new consent inherited the old completion")
			}
			urls.complete("source")
			urls.complete("source")
			if published != 1 {
				t.Fatalf("received %d completions", published)
			}
		})
	}
}
