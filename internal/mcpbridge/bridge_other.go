//go:build !linux && !darwin

package mcpbridge

import "context"

func New() (*Bridge, error)                                  { return listenLocal("tcp4", "127.0.0.1:0") }
func dial(ctx context.Context, req Request) (channel, error) { return dialLocal(ctx, req) }
