package webfetch

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/url"
	"testing"
)

func TestSupportedHTTPEncodings(t *testing.T) {
	for coding, wire := range map[string]string{
		"gzip":    "1f8b0800000000000003cb48cdc9c9070086a6103605000000",
		"deflate": "789ccb48cdc9c90700062c0215",
		"ZsTd":    "28b52ffd045829000068656c6c6fa36d9f88",
	} {
		data, err := hex.DecodeString(wire)
		if err != nil {
			t.Fatal(err)
		}
		got, err := decodeBody(200, []string{coding}, data)
		if err != nil || string(got) != "hello" {
			t.Fatalf("%s got %q, %v", coding, got, err)
		}
	}
}

func TestZstdBodyLimit(t *testing.T) {
	// A single-segment frame containing 65,536 repetitions of 'x'.
	frame := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x60, 0x00, 0xff, 0x03, 0x00, 0x08, 'x'}
	encoded := bytes.Repeat(frame, maxBodyBytes/(64<<10))
	decoded, err := decodeBody(200, []string{"zstd"}, encoded)
	if err != nil || len(decoded) != maxBodyBytes || bytes.Count(decoded, []byte{'x'}) != maxBodyBytes {
		t.Fatalf("at limit: %d %v", len(decoded), err)
	}
	one := []byte{0x28, 0xb5, 0x2f, 0xfd, 0x20, 1, 9, 0, 0, 'x'}
	if _, err := decodeBody(200, []string{"zstd"}, append(encoded, one...)); !errors.Is(err, errBodyTooLarge) {
		t.Fatalf("over limit: %v", err)
	}
}

func TestEncodingFailureDetails(t *testing.T) {
	target, err := ParseArguments(`{"url":"https://example.com/signed?token=private"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		status int
		enc    []string
	}{
		{200, []string{"gzip", "identity"}}, {200, []string{"gzip, identity"}}, {200, []string{"br"}}, {200, []string{"zstd"}}, {404, []string{"gzip"}},
	} {
		_, err := (*Cache)(nil).run(context.Background(), target, nil, Events{}, "", func(context.Context, *url.URL) (*Response, error) {
			_, err := decodeBody(tc.status, tc.enc, []byte("invalid"))
			return nil, err
		})
		if err == nil {
			t.Fatal(tc)
		}
		var envelope struct {
			Error struct {
				Type, Message string
				Details       struct {
					Status   int
					Encoding string `json:"content_encoding"`
					URL      string
				}
			}
		}
		if e := json.Unmarshal([]byte(err.Error()), &envelope); e != nil {
			t.Fatal(e)
		}
		failure := envelope.Error
		if failure.Type != "tool_execution_failed" || failure.Message != "web_fetch received unsupported content encoding" || failure.Details.Status != tc.status || failure.Details.Encoding != tc.enc[0] || failure.Details.URL != "https://example.com/signed?token=[redacted]" {
			t.Fatalf("%+v: %s", tc, err)
		}
	}
}
