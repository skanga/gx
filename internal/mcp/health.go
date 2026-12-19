package mcp

import (
	"context"
	"errors"
	"fmt"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"gx/internal/debugtrace"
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
	return CheckHealthWithProgress(ctx, storage, cwd, 0, nil)
}

// CheckHealthWithProgress reports the number of admitted servers before
// probing. The deadline is shared with doctor's other network checks.
func CheckHealthWithProgress(ctx context.Context, storage, cwd string, limit time.Duration, ready func(int)) (Health, []Probe) {
	mods, release := profile.PinMCPMods(storage)
	defer release()
	var clashes []Probe
	servers, issues, err := scopedInventory(storage, cwd, mods, false, func(detail string) {
		clashes = append(clashes, Probe{Status: "warn", Detail: detail, Fix: "disable or remove one of those mods, or define the server in $GX_HOME/mcp.json"})
	})
	health := healthSnapshot(servers, issues, err)
	reports := make([]Probe, len(health.Servers))
	var pending []int
	for i := range reports {
		if servers[i].Status == "disabled" || servers[i].Status == "rejected" {
			continue
		}
		reports[i] = localProbe(servers[i])
		if reports[i].Detail == "" {
			pending = append(pending, i)
		}
	}
	if ready != nil {
		ready(len(pending))
	}
	findings := func() []Probe {
		return append(clashes, slices.DeleteFunc(reports, func(p Probe) bool { return p.Detail == "" })...)
	}
	if len(pending) == 0 {
		return health, findings()
	}
	indices := make(chan int)
	var workers sync.WaitGroup
	for range min(16, max(4, runtime.NumCPU()), len(pending)) {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for i := range indices {
				reports[i] = probe(ctx, storage, cwd, servers[i], &health.Servers[i], limit)
			}
		}()
	}
	for _, i := range pending {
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
	return health, findings()
}

func localProbe(s Server) Probe {
	result := Probe{Status: "warn", Fix: "gx mcp show " + commandWord(s.Name)}
	switch s.Status {
	case "invalid_env":
		result.Status = "fail"
		result.Detail = s.Name + " cannot use " + s.missing + " as an HTTP header value"
		result.Fix = "correct " + commandWord(s.missing) + ", then run gx doctor again"
	case "missing_env":
		result.Status = "fail"
		result.Detail = s.Name + " needs " + s.missing
		result.Fix = "set " + commandWord(s.missing) + ", then run gx doctor again"
	case "waiting_for_approval":
		result.Detail = s.Name + " is waiting for approval"
		result.Fix = "gx mcp approve " + commandWord(s.Name)
	case "not_supported":
		result.Detail = s.Name + " uses a transport gx does not support"
		result.Fix = "use stdio or HTTP in " + s.label
	}
	if strings.HasPrefix(s.Name, "-") {
		if result.Detail == "" {
			result.Detail = s.Name + " was not checked: gx mcp show reads a name that starts with \"-\" as an option"
		}
		result.Fix = "rename the server in " + s.label + " so its name does not start with \"-\""
	}
	return result
}

func probe(ctx context.Context, storage, cwd string, s Server, row *HealthServer, limit time.Duration) Probe {
	result := Probe{Status: "fail", Fix: "gx mcp show " + commandWord(s.Name)}
	started := time.Now()
	deadline, bounded := ctx.Deadline()
	if bounded && limit <= 0 {
		limit = max(0, deadline.Sub(started))
	}
	seconds := max(1, (limit+time.Second-1)/time.Second)
	late := bounded && deadline.Sub(started) <= min(time.Second, limit/4)
	if ctx.Err() != nil || late {
		row.Connection = "timed_out"
		why := "doctor's limit came while it waited for a slot"
		result.Detail = fmt.Sprintf("%s was not checked: doctor reached its %d s limit before it could start the check", s.Name, seconds)
		if late && started.Before(deadline) && ctx.Err() == nil {
			why = "too little of doctor's limit was left to start it"
			result.Detail = fmt.Sprintf("%s was not checked: too little of doctor's %d s limit was left to start it", s.Name, seconds)
		}
		trace := debugtrace.OpenContext(ctx, storage)
		trace.Line("doctor", "check %s was never started, since %s; dropping it", s.Name, why)
		trace.Close()
		return result
	}
	// A diagnostic owns its stdio child through cancellation and shutdown.
	s.shared = false
	r := Runtime{ctx: ctx, storage: storage, cwd: cwd, connections: map[string]*connection{}, failures: map[string]error{}, aliases: map[string]Match{}, reserved: map[string]toolIdentity{}}
	defer r.Close()
	err := r.load(&s)
	if connectedWithoutCatalog(r.connections[s.Name], err) {
		err = nil
	}
	switch {
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		row.Connection = "timed_out"
		elapsed := time.Since(started)
		if bounded {
			elapsed = min(elapsed, deadline.Sub(started))
		}
		result.Detail = fmt.Sprintf("%s did not answer in %.1f s", s.Name, elapsed.Seconds())
		if ctx.Err() == context.DeadlineExceeded {
			result.Detail += fmt.Sprintf(", when doctor's %d s limit ended", seconds)
		}
	case needsHTTPLogin(err):
		row.Connection, row.Authentication = "failed", "needs_login"
		result.Detail = s.Name + " needs sign-in"
		result.Fix = "gx mcp login " + commandWord(s.Name)
	case err != nil:
		row.Connection = "failed"
		if retry, ok := r.startupRetries[s.Name]; ok && retry.status() == "retrying" {
			result.Detail = s.Name + " did not start"
		} else {
			result.Detail = s.Name + " failed: " + probeFailure(err)
		}
	default:
		row.Connection, row.Authentication = "ready", "ok"
		result = Probe{Status: "ok", Detail: s.Name + " ready, " + toolCount(len(r.connections[s.Name].catalog.Tools))}
	}
	return result
}

// Never print a raw launch or transport error. It may include expanded
// environment variables, command paths or a private endpoint.
func probeFailure(err error) string {
	var status httpStatusError
	switch {
	case errors.As(err, &status):
		return status.Error()
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "server closed the connection during startup"
	case storeUnreadable(err):
		return "could not read saved credentials"
	case errors.Is(err, errRefreshUnavailable):
		return "could not refresh saved credentials"
	default:
		return "the server did not complete startup or tool discovery"
	}
}
