package model

import "context"

type conversationKey struct{}

// WithConversationID associates provider requests with the active agent session.
func WithConversationID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, conversationKey{}, id)
}

func ConversationID(ctx context.Context) string {
	id, _ := ctx.Value(conversationKey{}).(string)
	return id
}

type parentConversationKey struct{}

// WithParentConversationID identifies the agent that launched a child session.
func WithParentConversationID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, parentConversationKey{}, id)
}

func ParentConversationID(ctx context.Context) string {
	id, _ := ctx.Value(parentConversationKey{}).(string)
	return id
}
