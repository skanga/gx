package monitor_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/monitor"
	"gx/internal/session"
)

func TestMonitorDeliveryAcrossIdleAndActiveTurn(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	now := time.Unix(121, 0)
	var q monitor.Events
	post := func(frame string) error { _, err := s.PostChildMessage(frame); return err }
	child := session.ChildMessageHeader + "{}\n"
	if err := post(child); err != nil {
		t.Fatal(err)
	}
	q.Hold("first", now.Add(-2*time.Minute))
	if err := q.Deliver("ci", "shell-1", "", now, post); !errors.Is(err, session.ErrMonitorQueueBusy) {
		t.Fatal(err)
	}
	if err := s.BeginTurn(model.Message{Role: "user", ChildMail: true, Content: child}, "", true); err != nil {
		t.Fatal(err)
	}
	q.Hold("second", now.Add(-time.Minute))
	if err := q.Deliver("ci", "shell-1", "/log", now, post); err != nil {
		t.Fatal(err)
	}
	q.Hold("third", now)
	if err := q.Deliver("ci", "shell-1", "", now, post); !errors.Is(err, session.ErrMonitorQueueBusy) {
		t.Fatal(err)
	}
	_, cancel, err := s.StartRequest(context.Background(), "")
	if err != nil {
		t.Fatal(err)
	}
	defer cancel()
	msg := s.Messages()[1]
	if msg.Role != "steering" || !msg.ChildMail {
		t.Fatal(msg)
	}
	frame := decode(t, msg.Content)
	if frame["message"] != "[2m ago]\nfirst\n\n[60s ago]\nsecond\n" || frame["output_file"] != "/log" || frame["child_id"] != "shell-1" || frame["agent"] != "ci" || frame["source"] != "monitor" {
		t.Fatal(frame)
	}
	if err := q.Deliver("ci", "shell-1", "", now, post); err != nil {
		t.Fatal(err)
	}
}

func decode(t *testing.T, text string) map[string]string {
	t.Helper()
	raw, ok := strings.CutPrefix(text, monitor.Header)
	var frame map[string]string
	if !ok || strings.Count(raw, "\n") != 1 || json.Unmarshal([]byte(raw), &frame) != nil {
		t.Fatal(text)
	}
	return frame
}

func TestMonitorDigestKeepsNewestEvents(t *testing.T) {
	at := time.Unix(100, 0)
	for _, tc := range []struct{ count, size, dropped int }{{21, 1, 1}, {8, 4096, 5}, {1, 16484, 0}} {
		var q monitor.Events
		body := strings.Repeat("q", tc.size)
		for i := 0; i < tc.count; i++ {
			q.Hold(body, at)
		}
		calls := 0
		post := func(text string) error {
			calls++
			f := decode(t, text)
			if _, ok := f["output_file"]; ok {
				t.Fatal(f)
			}
			switch tc.dropped {
			case 0:
				if f["message"] != body {
					t.Fatal("single event truncated")
				}
			case 1:
				if !strings.HasPrefix(f["message"], "+1 earlier event dropped\n\n") {
					t.Fatal(f["message"])
				}
			case 5:
				if !strings.HasPrefix(f["message"], "+5 earlier events dropped\n\n") {
					t.Fatal("missing byte-limit count")
				}
			}
			return nil
		}
		for i := 0; i < 2; i++ {
			if err := q.Deliver("ci", "shell-1", "", at, post); err != nil {
				t.Fatal(err)
			}
		}
		if calls != 1 {
			t.Fatal(calls)
		}
	}
}
