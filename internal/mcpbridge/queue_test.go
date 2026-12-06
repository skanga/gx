package mcpbridge

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDetachedRequests(t *testing.T) {
	for _, action := range []string{"follow", "close", "cancel"} {
		t.Run(action, func(t *testing.T) {
			b, err := New()
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if b != nil {
					b.Close()
				}
			}()
			cmd := &exec.Cmd{}
			b.Attach(cmd)
			endpoint := strings.TrimPrefix(cmd.Env[len(cmd.Env)-1], Env+"=")
			if len(cmd.ExtraFiles) > 0 {
				endpoint = strconv.FormatUint(uint64(cmd.ExtraFiles[0].Fd()), 10)
			}
			t.Setenv(Env, endpoint)
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			const count = 80
			results := make(chan Reply, count)
			for i := 0; i < count; i++ {
				go func(i int) {
					arg := strconv.Itoa(i)
					r := Call(ctx, "test", arg)
					if r.Code == 0 && r.Text != arg {
						r = Reply{Code: -1, Text: "reply reached wrong caller"}
					}
					results <- r
				}(i)
			}
			for len(b.Requests) != 64 {
				select {
				case r := <-results:
					t.Fatalf("caller returned before follow: %+v", r)
				case <-ctx.Done():
					t.Fatal("detached queue did not fill")
				case <-time.After(time.Millisecond):
				}
			}
			if action == "cancel" {
				cancel()
			}
			if action == "follow" {
				for i := 0; i < count; i++ {
					select {
					case req := <-b.Requests:
						req.Execute(ctx, func(_ context.Context, _, args string) Reply { return Reply{Text: args} })
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
			} else if action == "close" {
				b.Close()
				b = nil
			}
			finish := time.After(10 * time.Second)
			for i := 0; i < count; i++ {
				select {
				case r := <-results:
					if action == "follow" && r.Code != 0 || action != "follow" && r.Code != 3 {
						t.Fatalf("unexpected response: %+v", r)
					}
				case <-finish:
					t.Fatal("clients did not finish")
				}
			}
			if action == "cancel" {
				for len(b.Requests) > 0 {
					req := <-b.Requests
					req.Execute(context.Background(), func(context.Context, string, string) Reply {
						t.Fatal("a caller that left while detached reached execution")
						return Reply{}
					})
				}
			}
		})
	}
}
