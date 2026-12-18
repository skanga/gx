package mcp

import (
	"context"
	"errors"
	"strings"
	"sync"

	"gx/internal/profile"
)

type HealthServer struct {
	Name           string  `json:"name"`
	Source         string  `json:"source"`
	Scope          string  `json:"scope"`
	Admission      *string `json:"admission"`
	Required       bool    `json:"required"`
	Transport      string  `json:"transport"`
	Connection     string  `json:"connection"`
	Authentication string  `json:"authentication"`
}

type Health struct {
	ConnectionCheck string         `json:"connection_check"`
	Servers         []HealthServer `json:"servers"`
	Issues          []string       `json:"configuration_issues"`
	InspectionError *string        `json:"inspection_error"`
}

// LocalHealth reads the inventory without connecting to any configured server.
func LocalHealth(storage, cwd string) Health {
	return healthSnapshot(Inventory(storage, cwd))
}

func healthSnapshot(servers []Server, issues []string, err error) Health {
	h := Health{ConnectionCheck: "not_checked", Servers: []HealthServer{}, Issues: []string{}}
	if err != nil {
		message := err.Error()
		h.InspectionError = &message
		return h
	}
	h.Issues = append(h.Issues, issues...)
	for _, server := range servers {
		source := server.Source
		if source == "project" {
			source = "workspace"
		}
		scope := source
		if source == "mod" {
			scope = "profile"
		}
		h.Servers = append(h.Servers, HealthServer{Name: server.Name, Source: source, Scope: scope, Admission: server.admission,
			Required: server.required, Transport: server.Transport, Connection: "not_checked", Authentication: "not_checked"})
	}
	return h
}

type Probe struct{ Status, Detail, Fix string }

// CheckHealth probes admitted servers with the same handshake and tool
// discovery as mcp show. Keep report order stable as workers finish.
func CheckHealth(ctx context.Context, storage, cwd string) (Health, []Probe) {
	mods, release := profile.PinMCPMods(storage)
	defer release()
	var clashes []Probe
	servers, issues, err := scopedInventory(storage, cwd, mods, false, func(detail string) {
		clashes = append(clashes, Probe{Status: "warn", Detail: detail, Fix: "disable or remove one of those mods, or define the server in $GX_HOME/mcp.json"})
	})
	health := healthSnapshot(servers, issues, err)
	reports := make([]Probe, len(health.Servers))
	if len(reports) == 0 {
		return health, append(clashes, reports...)
	}
	indices := make(chan int)
	var workers sync.WaitGroup
	for range min(16, len(reports)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range indices {
				reports[i] = probe(ctx, storage, cwd, servers[i], &health.Servers[i])
			}
		}()
	}
	for i := range reports {
		indices <- i
	}
	close(indices)
	workers.Wait()
	for _, s := range health.Servers {
		if s.Connection != "not_checked" {
			health.ConnectionCheck = "checked"
			break
		}
	}
	return health, append(clashes, reports...)
}

func probe(ctx context.Context, storage, cwd string, s Server, row *HealthServer) Probe {
	result := Probe{Status: "warn", Fix: "gx mcp show " + s.Name}
	switch s.Status {
	case "invalid_env":
		result.Status = "fail"
		result.Detail = s.Name + " cannot use " + s.missing + " as an HTTP header value"
		result.Fix = "correct " + s.missing + ", then run gx doctor again"
	case "missing_env":
		result.Status = "fail"
		result.Detail = s.Name + " needs " + s.missing
		result.Fix = "set " + s.missing + ", then run gx doctor again"
	case "waiting_for_approval":
		result.Detail = s.Name + " is waiting for approval"
		result.Fix = "gx mcp approve " + s.Name
	case "rejected", "disabled":
		result.Detail = s.Name + " is " + s.Status
		result.Fix = "review " + s.label
	case "not_supported":
		result.Detail = s.Name + " uses a transport gx does not support"
		result.Fix = "use stdio or HTTP in " + s.label
	}
	if strings.HasPrefix(s.Name, "-") {
		if result.Detail == "" {
			result.Detail = s.Name + " was not checked: its name starts with a dash"
		}
		result.Fix = "rename the server in " + s.label + " so its name does not start with a dash"
	}
	if result.Detail != "" {
		return result
	}
	result.Status = "fail"
	if ctx.Err() != nil {
		row.Connection = "timed_out"
		result.Detail = s.Name + " was not checked before the deadline"
		return result
	}
	// A diagnostic owns its stdio child through cancellation and shutdown.
	s.shared = false
	r := Runtime{ctx: ctx, storage: storage, cwd: cwd, connections: map[string]*connection{}, failures: map[string]error{}, aliases: map[string]Match{}, reserved: map[string]toolIdentity{}}
	defer r.Close()
	err := r.load(&s)
	var refusal catalogRefusal
	switch {
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		row.Connection = "timed_out"
		result.Detail = s.Name + " did not answer before the deadline"
	case needsHTTPLogin(err):
		row.Connection, row.Authentication = "failed", "needs_login"
		result.Detail = s.Name + " needs sign-in"
		result.Fix = "check credentials in " + s.label
	case err != nil && !errors.As(err, &refusal):
		row.Connection = "failed"
		result.Detail = s.Name + " failed to connect"
	case err != nil:
		row.Connection = "ready"
		result.Detail = s.Name + " refused the tool list"
	default:
		row.Connection, row.Authentication = "ready", "ok"
		result = Probe{Status: "ok", Detail: s.Name + " ready, " + toolCount(len(r.connections[s.Name].catalog.Tools))}
	}
	return result
}
