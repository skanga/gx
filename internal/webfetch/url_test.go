package webfetch

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	for input, want := range map[string]string{
		"http://Example.COM.:80/docs?q=1#frag": "https://example.com/docs?q=1",
		"https://example.com:8443":             "https://example.com:8443/",
		"https://[64:ff9b::40ef:7b41]/":        "https://[64:ff9b::40ef:7b41]/",
	} {
		u, err := normalize(input)
		if err != nil || u.String() != want {
			t.Errorf("normalize(%q) = %v, %v; want %s", input, u, err, want)
		}
	}
	for _, host := range strings.Fields("localhost metadata.google.internal metadata.goog 127.0.0.1 10.0.0.1 100.64.0.1 169.254.169.254 198.51.100.3 [::1] [::ffff:8.8.8.8] [64:ff9b::7f00:1] [2002::1]") {
		if _, err := normalize("https://" + host); !errors.Is(err, errNonPublic) {
			t.Errorf("host %s: %v", host, err)
		}
	}
	for _, input := range strings.Fields("https://exa%6dple.com https://éxample.com https://K.com https://127.1 https://0177.0.0.1 https://example.com/%xx https://example.com:65536 https://[fe80::1%25eth0]") {
		if _, err := normalize(input); !errors.Is(err, errMalformed) {
			t.Errorf("%s: %v", input, err)
		}
	}
}

func TestArgumentsBeforeApproval(t *testing.T) {
	for raw, want := range map[string]string{
		"null":                                "web_fetch arguments must be an object",
		"{":                                   "web_fetch arguments must be valid JSON",
		"{}":                                  `web_fetch field "url" is required`,
		`{"url":false}`:                       `web_fetch field "url" must be a string`,
		`{"url":"https://token@example.com"}`: "web_fetch refuses credential-bearing URLs",
		`{"bad\u001b[31m\u0007\n\"key":1}`:    `web_fetch field "bad&#x1b;[31m&#x07;&#x0a;&quot;key" is not allowed`,
	} {
		if _, err := ParseArguments(raw); err == nil || err.Error() != want {
			t.Errorf("%s: %v, want %s", raw, err, want)
		}
	}
	raw, _ := json.Marshal(map[string]string{"url": "http://Example.COM.:80"})
	u, err := ParseArguments(string(raw))
	if err != nil || u.Domain() != "domain:example.com" {
		t.Fatalf("approval target for %s: %v %v", raw, u, err)
	}
}

func TestRedirectTarget(t *testing.T) {
	current, err := normalize("https://example.com/a/b/page?x=1")
	if err != nil {
		t.Fatal(err)
	}
	for location, want := range map[string]string{
		"../next?q=1":                 "https://example.com/a/next?q=1",
		"next//./docs/?q=//":          "https://example.com/a/b/next/docs/?q=//",
		"?page=2":                     "https://example.com/a/b/?page=2",
		"#a fragment":                 "https://example.com/a/b/page?x=1",
		"//www.example.com/next#frag": "https://www.example.com/next",
		"/a/../b":                     "https://example.com/a/../b",
		"https://example.com/a/../b":  "https://example.com/a/../b",
		"sub%2Fdir/file":              "https://example.com/a/b/sub%2Fdir/file",
	} {
		got, err := redirectTarget(current, location)
		if err != nil || got.String() != want {
			t.Errorf("%q: got %v, %v, want %s", location, got, err, want)
		}
	}
	for location, want := range map[string]string{"javascript:alert(1)": "UnsupportedScheme", "/a b": "RequestTargetWhitespace", "/x\ny": "ControlByte", "https://internal/": "MalformedLocation", "//other.org:8443/": "PortChanged"} {
		_, err := redirectTarget(current, location)
		if err == nil || transportErrorName(err) != want {
			t.Errorf("%q: got %v, want %s", location, err, want)
		}
	}
}
