package provider

import (
	"net/http"
	"testing"

	"gx/internal/testutil"
)

func pipeClient(t *testing.T, l *testutil.PipeListener) *http.Client {
	transport := &http.Transport{DialContext: l.Dial}
	t.Cleanup(transport.CloseIdleConnections)
	return &http.Client{Transport: transport}
}
func localServer(t *testing.T, handler http.Handler) *http.Client {
	l := testutil.NewPipeListener()
	srv := &http.Server{Handler: handler}
	go srv.Serve(l)
	t.Cleanup(func() { srv.Close() })
	return pipeClient(t, l)
}
