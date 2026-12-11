package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
)

func TestConfirmationRoundOrder(t *testing.T) {
	const form = `{"method":"elicitation/create","params":{"message":"Continue?","requestedSchema":{"type":"object","required":["confirmed"],"properties":{"confirmed":{"type":"boolean"}}}}}`
	raw := fmt.Sprintf(`{"inputRequests":{"z":%s, "a\u0062":%s, "c":%s}}`, form, form, form)
	result, err := object([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	items, err := inputRequests(result)
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	responses, cancelled, err := answerConfirmations(context.Background(), "fixture", items, 0, func(_ context.Context, server string, form Form) (FormAnswer, error) {
		message, field := form.Message, form.Fields[0].Name
		if server != "fixture" || message != "Continue?" || field != "confirmed" {
			t.Fatalf("prompt: %q %q %q", server, message, field)
		}
		calls++
		if calls == 1 {
			return FormAnswer{Action: "accept", Content: map[string]json.RawMessage{"confirmed": json.RawMessage("false")}}, nil
		}
		return FormAnswer{Action: "cancel"}, nil
	})
	const want = `{"z":{"action":"accept","content":{"confirmed":false}},"a\u0062":{"action":"cancel"},"c":{"action":"cancel"}}`
	if err != nil || !cancelled || calls != 2 || string(responses) != want {
		t.Fatalf("calls=%d cancelled=%v response=%s err=%v", calls, cancelled, responses, err)
	}
	items[2].raw = json.RawMessage(`{"method":"roots/list"}`)
	_, _, err = answerConfirmations(context.Background(), "fixture", items, 0, func(context.Context, string, Form) (FormAnswer, error) {
		t.Fatal("showed a partial round")
		return FormAnswer{}, nil
	})
	if err != unsupportedInput {
		t.Fatal(err)
	}
	items[2].raw = json.RawMessage(`{"method":"elicitation/create","params":{"mode":"url","message":"Visit","url":"https://example.com/"}}`)
	_, _, err = answerConfirmations(context.Background(), "fixture", items, EditorForm, func(context.Context, string, Form) (FormAnswer, error) {
		t.Fatal("form-only editor saw a partial mixed-mode round")
		return FormAnswer{}, nil
	})
	if err != unsupportedInput {
		t.Fatal(err)
	}

}

func TestConfirmationSecretNames(t *testing.T) {
	for _, s := range []string{"userAccessToken", "APIKey", "my_PRIVATE_KEY", "OAuthCredentials", "Social security number", "pin"} {
		if !secretFieldText(s) {
			t.Errorf("accepted %q", s)
		}
	}
	for _, s := range []string{"shippingAddress", "tokenized", "spinning"} {
		if secretFieldText(s) {
			t.Errorf("rejected %q", s)
		}
	}
}
