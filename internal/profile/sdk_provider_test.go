package profile

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSDKProviderEndpoint(t *testing.T) {
	for _, endpoint := range []string{
		"https://example.com", "https://example.com/api/v1/", "https://example.com/a//b/%2f//",
		"http://LOCALHOST", "http://127.0.0.1:80/v1", "http://[::1]:65535/v1",
		"HTTPS://Example.com/API/V1", "https://[2001:db8::1]/v1",
	} {
		url, _ := json.Marshal(endpoint)
		p, err := ParseSDKProvider([]byte(`{"local":{"base_url":` + string(url) + `,"protocol":"openai-chat-completions","auth":{"type":"none"}}}`))
		if err != nil || p.BaseURL != strings.TrimSuffix(endpoint, "/") {
			t.Errorf("endpoint %q: %v, %v", endpoint, p, err)
		}
	}
	for _, endpoint := range []string{
		"https://user@example.com", "https://example.com?", "https://example.com#", "https://example.com/path with spaces",
		"https://example.com/%0a", "https://example.com/%7f", "https://example.com/%zz",
		"https://example.com:", "https://example.com:8_0", "https://example.com:65536", "https://example.com:0",
		"https://[::1]extra", "https://[not-ip]:80", "https://::1", "https://bad..host", "https://-bad.host",
		"https://bad_host", "http://example.com", "http://127.1", "http://[::ffff:127.0.0.1]",
	} {
		url, _ := json.Marshal(endpoint)
		if _, err := ParseSDKProvider([]byte(`{"local":{"base_url":` + string(url) + `,"protocol":"openai-chat-completions","auth":{"type":"none"}}}`)); err == nil {
			t.Errorf("accepted endpoint %q", endpoint)
		}
	}
}
