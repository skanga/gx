package mcp

import "context"

// Observer follows one tool call across the input rounds needed to finish it.
type Observer interface {
	BeginMCP(callID, server, tool, transport string) uint64
	MCPRequest(operation, request uint64)
	EndMCP(operation uint64, status, errorName string)
}

type observerKey struct{}

func WithObserver(ctx context.Context, observer Observer) context.Context {
	return context.WithValue(ctx, observerKey{}, observer)
}

func ObserverFrom(ctx context.Context) Observer {
	observer, _ := ctx.Value(observerKey{}).(Observer)
	return observer
}
