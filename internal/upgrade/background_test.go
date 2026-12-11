package upgrade

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestBackgroundChecksRetainInstalledBaseline(t *testing.T) {
	current := Build{Channel: "stable", Version: "1.0.0"}
	first := Build{Channel: "dev", Version: "1.1.0", Revision: "abcdef0123456789", Number: 1}
	second := Build{Channel: "dev", Version: "1.2.0", Revision: "abcdef0123456aaa", Number: 2}
	type attempt struct {
		base    Build
		channel string
	}
	calls := make(chan attempt, 1)
	type answer struct {
		result Result
		err    error
	}
	answers := make(chan answer)
	ready, stop := startChecks(current, "dev", time.Millisecond, time.Millisecond, func(ctx context.Context, b Build, c string) (Result, error) {
		select {
		case calls <- attempt{b, c}:
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
		select {
		case a := <-answers:
			return a.result, a.err
		case <-ctx.Done():
			return Result{}, ctx.Err()
		}
	})
	defer stop()
	for _, step := range []struct {
		base  Build
		reply answer
	}{{current, answer{Result{Changed: true, Latest: first}, nil}}, {first, answer{err: errors.New("offline")}}, {first, answer{Result{Changed: true, Latest: second}, nil}}} {
		select {
		case call := <-calls:
			if call.base != step.base || call.channel != "dev" {
				t.Fatal(call)
			}
		case <-time.After(time.Second):
			t.Fatal("missing check")
		}
		answers <- step.reply
		if step.reply.result.Changed {
			select {
			case label := <-ready:
				if label != "dev abcdef012345" {
					t.Fatal(label)
				}
			case <-time.After(time.Second):
				t.Fatal("missing update notice")
			}
		}
	}
	<-calls
	stop()
	if _, open := <-ready; open {
		t.Fatal("update channel still open")
	}
}
