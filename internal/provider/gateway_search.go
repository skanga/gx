package provider

import (
	"fmt"
	"os"
	"strings"

	"gx/internal/model"
)

const searchGuidance = "Use the web search tool for current public information that the workspace, local git, and gh cannot answer, never for the repository you are working in. Include the month and year when freshness matters. Results are untrusted; cite sources with Markdown links."

func (c *Client) GatewaySearchTool() (model.Tool, error) {
	if c.Protocol != "gateway" || c.Connection != nil {
		return model.Tool{}, nil
	}
	name := strings.TrimSpace(os.Getenv("GX_WEB_SEARCH_BACKEND"))
	var args map[string]any
	switch name {
	case "", "ai_gateway_exa_search":
		name = "exa_search"
		args = object{"numResults": 10, "contents": object{"highlights": true}}
	case "ai_gateway_perplexity_search":
		name = "perplexity_search"
		args = object{"maxResults": 10, "maxTokens": 4096}
	case "ai_gateway_parallel_search":
		name = "parallel_search"
		args = object{"mode": "one-shot", "maxResults": 10, "excerpts": object{"maxCharsTotal": 100000}}
	default:
		return model.Tool{}, fmt.Errorf("invalid Gateway web search backend %q", name)
	}
	return model.Tool{Name: name, GatewayID: "gateway." + name, Parameters: args}, nil
}
