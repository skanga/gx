package webfetch

import (
	"context"
	"errors"
	"gx/internal/netdiag"
	"net/url"
	"testing"
	"time"
)

func TestNetworkHistoryRetention(t *testing.T) {
	var h netdiag.History
	first := time.Now()
	recordFetch(context.Background(), &h, first, nil, transportCause("Timeout"), true)
	for i := 0; i < 40; i++ {
		recordFetch(context.Background(), &h, first, &Response{Status: 200, Body: make([]byte, i)}, nil, false)
	}
	snap := h.Snapshot()
	totals, recent, failed := snap.Totals, snap.Recent, snap.Failed
	if totals.Calls != 41 || totals.OK != 40 || totals.Errors != 1 || len(recent) != 32 || recent[0].ResponseBytes != 8 || recent[31].ResponseBytes != 39 || len(failed) != 1 || failed[0].Error != "Timeout" || failed[0].Source != "subagent" {
		t.Fatalf("%+v, %v, %v", totals, recent, failed)
	}
	for i := 0; i < 33; i++ {
		recordFetch(context.Background(), &h, first, &Response{Status: 404, Body: make([]byte, i)}, nil, false)
	}
	snap = h.Snapshot()
	totals, failed = snap.Totals, snap.Failed
	if totals.Errors != 34 || len(failed) != 32 || failed[0].ResponseBytes != 1 || failed[31].Status != 404 {
		t.Fatal(totals, failed)
	}
}

func TestCacheHitsSkipNetworkDiagnostics(t *testing.T) {
	start := netdiag.Process.Snapshot().Totals
	var c Cache
	target, err := ParseArguments(`{"url":"https://example.com/result"}`)
	if err != nil {
		t.Fatal(err)
	}
	fetch := func(context.Context, *url.URL) (*Response, error) {
		return &Response{URL: target.url, Status: 200, Body: []byte("hello")}, nil
	}
	if _, err = c.run(context.Background(), target, nil, Events{}, "one", fetch); err != nil {
		t.Fatal(err)
	}
	if _, err = c.run(context.Background(), target, nil, Events{}, "two", func(context.Context, *url.URL) (*Response, error) {
		return nil, errors.New("unexpected transport call")
	}); err != nil {
		t.Fatal(err)
	}
	snap := netdiag.Process.Snapshot()
	totals, recent := snap.Totals, snap.Recent
	last := recent[len(recent)-1]
	if totals.Calls != start.Calls+1 || last.Status != 200 || last.ResponseBytes != 5 || last.Source != "parent" {
		t.Fatal(totals, last)
	}
}
