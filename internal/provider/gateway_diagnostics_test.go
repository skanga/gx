package provider

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/netdiag"
)

func TestGatewayRejectedRequestTrace(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "private-fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	c := Client{Protocol: "gateway", Model: "fixture"}
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"error":{"message":"Invalid input: expected string, received array","param":["prompt",0,"content"]}}`)
	}))
	_, err := c.Turn(context.Background(), []model.Message{{Role: "system", Content: "private-system"}, {Role: "user", Content: "private-user"}}, nil, nil)
	if err == nil {
		t.Fatal("expected request rejection")
	}
	snap := netdiag.Process.Snapshot()
	for _, rows := range [][]netdiag.NetworkCall{snap.Recent, snap.Failed} {
		row := rows[len(rows)-1]
		if row.Status != 400 || row.GatewaySchema != "path=prompt.0.content expected=string received=array" || !strings.Contains(row.RequestShape, "prompt.0 role=system content=string prompt.1 role=user content=array parts=1") || strings.Contains(row.RequestShape, "private") {
			t.Fatalf("%+v", row)
		}
	}
}

func TestGatewayShapePrivacy(t *testing.T) {
	body := `{"prompt":[{"role":"assistant","content":[{"input":"SECRET_ARGS"}]},{"role":"tool","content":[{"output":"SECRET_OUTPUT"}]}],"tools":[{"name":"SECRET_NAME","inputSchema":{"key":"SECRET_SCHEMA"}}],"toolChoice":{"type":"auto"},"providerOptions":{"SECRET_KEY":{}}}`
	shape := gatewayRequestShape([]byte(body))
	if strings.Contains(shape, "SECRET") || !strings.Contains(shape, "tools_count=1 toolChoice=auto providerOptions=object providerOptions_count=1") {
		t.Fatal(shape)
	}
	large := `{"prompt":[` + strings.Repeat(`{"role":"assistant","content":[{}]},`, 30) + `{}]}`
	if s := gatewayRequestShape([]byte(large)); len(s) != 512 || !strings.Contains(s, "prompt_count=31") {
		t.Fatal(s)
	}
}

func TestGatewaySchemaDiagnostics(t *testing.T) {
	for body, want := range map[string]string{
		`{"error":{"message":"Invalid input: expected string, received array","param":[{"code":"invalid_type","path":["prompt",0,"content"]}]}}`: "path=prompt.0.content expected=string received=array",
		`{"error":{"param":{"path":"tools.3.inputSchema"},"expected":"object","received":"null"}}`:                                               "path=tools.3.inputSchema expected=object received=null",
		`{"error":{"param":"private-fixture","expected":"private-fixture","message":"received SECRET"}}`:                                         "",
		`{"error":{"param":` + strings.Repeat(`{"path":`, 20) + `["prompt"]` + strings.Repeat("}", 20) + `,"expected":"string"}}`:                "expected=string",
		`broken`: "",
	} {
		if got := gatewaySchema([]byte(body)); got != want {
			t.Errorf("got %q want %q", got, want)
		}
	}
}
