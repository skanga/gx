package provider

import (
	"context"
	"net/http"
	"regexp"

	"gx/internal/model"
)

var gatewayTraceID = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)

func setGatewaySessionHeaders(ctx context.Context, headers http.Header) {
	id := model.ConversationID(ctx)
	if id == "" {
		return
	}
	headers.Set("x-session-id", id)
	headers.Set("x-session-affinity", id)
	if gatewayTraceID.MatchString(id) {
		headers.Set("x-ai-trace-id", id)
	}
	kind := "main"
	if parent := model.ParentConversationID(ctx); parent != "" {
		kind = "subagent"
		if gatewayTraceID.MatchString(parent) {
			headers.Set("x-ai-parent-trace-id", parent)
		}
	}
	headers.Set("x-ai-trace-kind", kind)
}
