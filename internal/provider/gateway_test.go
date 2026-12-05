package provider

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestGatewayStreamToolArguments(t *testing.T) {
	for _, ended := range []bool{true, false} {
		frames := []string{`{"type":"tool-input-start","id":"one","toolName":"read_file"}`, `{"type":"tool-input-delta","id":"one","delta":"{\"path\":\"fixture\"}"}`}
		if ended {
			frames = append(frames, `{"type":"tool-input-end","id":"one"}`)
		}
		frames = append(frames, `{"type":"tool-call","toolCallId":"one"}`, `{"type":"finish","finishReason":{"unified":"tool-calls"}}`)
		msg, err := readGatewayReply(strings.NewReader("data: "+strings.Join(frames, "\n\ndata: ")+"\n\n"), nil, "m")
		if err != nil || len(msg.Calls) != 1 {
			t.Fatal(msg, err)
		}
		call := msg.Calls[0]
		if ended && (call.Arguments != `{"path":"fixture"}` || call.ArgumentError != "") || !ended && call.ArgumentError == "" {
			t.Fatal(call)
		}
	}
}

type gatewayStreamTransport struct{}

func (gatewayStreamTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r, w := io.Pipe()
	go func() {
		_, err := io.WriteString(w, "data: "+`{"type":"text-delta","id":"answer","delta":"visible"}`+"\n\n")
		if err == nil {
			<-req.Context().Done()
		}
		w.CloseWithError(req.Context().Err())
	}()
	return &http.Response{StatusCode: 200, Body: r}, nil
}
func TestGatewayCancelAfterVisibleText(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	client := Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: gatewayStreamTransport{}}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var received string
	msg, err := client.Turn(ctx, []model.Message{{Role: "user", Content: "test"}}, nil, func(text string) { received += text; cancel() })
	if !errors.Is(err, context.Canceled) || received != "visible" || len(msg.Calls) != 0 {
		t.Fatal(msg, received, err)
	}
}

func TestGatewaySummaryModelsRequireCurrentTeamCoverage(t *testing.T) {
	const primary = "MOONSHOTAI/kimi-k3"
	const alternate = "zai/glm-5.3"
	const standard = "anthropic/claude-sonnet-5"
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "first-team")
	c := Client{Protocol: "gateway", Model: primary}
	setCatalog := func(primaryPaid, alternatePaid bool) {
		c.capabilityCatalog.Store(&capabilityCatalog{connection: c.ConnectionID(), credential: c.catalogCredential(), models: map[string]Capabilities{
			"moonshotai/kimi-k3": {TokenPass: primaryPaid}, "ZAI/GLM-5.3": {TokenPass: alternatePaid},
		}})
	}
	check := func(want string) {
		t.Helper()
		p, f := c.SummaryModels()
		if p != primary || f != want {
			t.Fatalf("models = %q, %q; want %q, %q", p, f, primary, want)
		}
	}
	check(standard)
	setCatalog(true, false)
	check(standard)
	setCatalog(false, true)
	check(standard)
	setCatalog(true, true)
	check(alternate)
	t.Setenv("AI_GATEWAY_API_KEY", "second-team")
	check(standard)
}
