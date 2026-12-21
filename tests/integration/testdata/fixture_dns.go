// Only the integration executable installs this resolver. Waiting on its dial
// context lets the test cancel a real net.Resolver lookup without external DNS.
package main

import (
	"context"
	"net"
	"os"
)

func init() {
	marker := os.Getenv("GX_FIXTURE_DNS_READY")
	if marker == "" {
		return
	}
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
			if err := os.WriteFile(marker, nil, 0600); err != nil {
				return nil, err
			}
			if os.Getenv("GX_FIXTURE_DNS_TIMEOUT") == "1" {
				return nil, context.DeadlineExceeded
			}
			<-ctx.Done()
			return nil, ctx.Err()
		},
	}
}
