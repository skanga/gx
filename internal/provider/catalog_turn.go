package provider

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"gx/internal/gateway"
)

type catalogTurnKey struct{}

type catalogTurn struct {
	mu                           sync.Mutex
	client                       *Client
	team                         gatewayTeam
	failure                      error
	retryAt                      time.Time
	delay                        time.Duration
	imagesReported, fastReported bool
	notice                       func(string)
}

// WithTurnCatalog shares a failed catalog lookup between the routing, title,
// and request decisions of one turn. Later turns can load the catalog again.
func (c *Client) WithTurnCatalog(ctx context.Context, notice func(string)) context.Context {
	return context.WithValue(ctx, catalogTurnKey{}, &catalogTurn{client: c, team: gatewayTeam{c.ConnectionID(), c.catalogCredential()}, notice: notice})
}

func (c *Client) turnCatalog(ctx context.Context) *catalogTurn {
	state, _ := ctx.Value(catalogTurnKey{}).(*catalogTurn)
	if state == nil || state.client != c || state.team != (gatewayTeam{c.ConnectionID(), c.catalogCredential()}) {
		return nil
	}
	return state
}

func (c *Client) catalogConnectionLine(ctx context.Context) string {
	s := c.turnCatalog(ctx)
	if s == nil {
		return ""
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !catalogTransportFailed(s.failure) {
		return ""
	}
	return "gx couldn't connect to " + c.catalogService() + " to load the model catalog, so it couldn't confirm that this model accepts images. Check your network connection or firewall."
}

func catalogTransportFailed(err error) bool {
	return errors.Is(err, gateway.CatalogError("TransportFailure")) || errors.Is(err, errProviderConnection)
}

func (c *Client) catalogService() string {
	if c.Protocol == "gateway" {
		return "AI Gateway"
	}
	return "the model provider"
}

func (c *Client) reportCatalogFallback(ctx context.Context, earlier, tools, fast bool) {
	s := c.turnCatalog(ctx)
	if s == nil || s.notice == nil {
		return
	}
	s.mu.Lock()
	if s.failure == nil || c.currentCatalog() != nil {
		s.mu.Unlock()
		return
	}
	transport := catalogTransportFailed(s.failure)
	var subject string
	if !s.imagesReported {
		switch {
		case earlier && tools:
			subject = "earlier images and images from tools"
		case earlier:
			subject = "earlier images"
		case tools:
			subject = "images from tools"
		}
		s.imagesReported = subject != ""
	}
	fast = fast && !s.fastReported
	s.fastReported = s.fastReported || fast
	s.mu.Unlock()
	if subject == "" && !fast {
		return
	}
	if transport {
		var effects []string
		if subject != "" {
			effects = append(effects, subject+" aren't reaching the model")
		}
		if fast {
			effects = append(effects, "fast mode is off")
		}
		s.notice("gx couldn't connect to " + c.catalogService() + " to load the model catalog, so " + strings.Join(effects, " and ") + " until it loads. Check your network connection or firewall.")
		return
	}
	if subject != "" {
		s.notice(strings.ToUpper(subject[:1]) + subject[1:] + " aren't reaching the model right now because image support couldn't be confirmed (model catalog unavailable). gx will retry automatically as the catalog recovers.")
	}
	if fast {
		s.notice("Fast mode is unavailable for this model right now; continuing at standard speed.")
	}
}
