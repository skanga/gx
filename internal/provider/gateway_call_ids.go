package provider

import (
	"cmp"
	"context"
	"encoding/json"
	"reflect"
	"strconv"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

// Gateway input frames identify a stream by its source ID. A later call can
// reuse that source ID and must receive a separate replay part and result.
type gatewayCallIDs struct {
	taken   map[string]bool
	stream  map[string]string
	open    map[string]bool
	next    int
	earlier map[string][]model.Call
}

type gatewayCompactedCallsKey struct{}

// WithCompactedCalls reserves IDs from the current turn that were
// folded into its checkpoint. These calls never enter the outgoing prompt.
func WithCompactedCalls(ctx context.Context, calls []model.Call) context.Context {
	if len(calls) == 0 {
		return ctx
	}
	return context.WithValue(ctx, gatewayCompactedCallsKey{}, calls)
}

func newGatewayCallIDs(ctx context.Context, history []model.Message) gatewayCallIDs {
	ids := gatewayCallIDs{taken: map[string]bool{}, stream: map[string]string{}, open: map[string]bool{}, earlier: map[string][]model.Call{}}
	remember := func(call model.Call) {
		id := cmp.Or(call.GatewayRepeatOf, call.ID)
		ids.taken[id], ids.taken[call.ID] = true, true
		ids.earlier[id] = append(ids.earlier[id], call)
	}
	compacted, _ := ctx.Value(gatewayCompactedCallsKey{}).([]model.Call)
	for _, call := range compacted {
		remember(call)
	}
	for _, m := range history {
		if m.Role == "tool" {
			ids.taken[m.ToolCallID] = true
		}
		if m.Role == "assistant" {
			for _, call := range m.Calls {
				remember(call)
			}
		}
	}
	return ids
}

func gatewayRequestArguments(raw string) string {
	var wrapper map[string]json.RawMessage
	if !jsonwire.ValidWithinDepth(raw, 64) || json.Unmarshal([]byte(raw), &wrapper) != nil || len(wrapper) != 1 {
		return raw
	}
	nested := wrapper["request"]
	if len(nested) > 0 && nested[0] == '"' {
		var encoded string
		if json.Unmarshal(nested, &encoded) == nil && jsonwire.ValidWithinDepth(encoded, 64) {
			nested = json.RawMessage(strings.TrimSpace(encoded))
		}
	}
	if len(nested) > 0 && nested[0] == '{' {
		return string(nested)
	}
	return raw
}

func sameRepeatArguments(left, right string) bool {
	// encoding/json accepts at most 10,000 nested containers. The smaller
	// tool request limit applies only when taking off a request wrapper.
	const maxJSONDepth = 10000
	if left == right || gatewayArgumentsEqualWithinDepth(left, right, maxJSONDepth) {
		return true
	}
	l, r := gatewayRequestArguments(left), gatewayRequestArguments(right)
	return (l != left || r != right) && gatewayArgumentsEqualWithinDepth(l, r, maxJSONDepth)
}

func (ids *gatewayCallIDs) restoreRepeat(source string, call *model.Call) {
	if call.ArgumentError != "" {
		return
	}
	for _, prior := range ids.earlier[source] {
		if prior.Name == call.Name && prior.ArgumentError == "" && sameRepeatArguments(prior.Arguments, call.Arguments) {
			call.GatewayRepeatOf = source
			delete(ids.earlier, source)
			return
		}
	}
}

func (ids *gatewayCallIDs) assign(source string, hosted bool) string {
	id := source
	if !hosted && (ids.taken[id] || strings.Trim(id, " \t\r\n") == "" || len(id) > maxToolIDBytes) {
		for {
			ids.next++
			id = "gx_call_" + strconv.Itoa(ids.next)
			if !ids.taken[id] {
				break
			}
		}
	}
	ids.taken[id] = true
	return id
}

func (ids *gatewayCallIDs) start(source string, hosted bool) string {
	if !ids.open[source] {
		ids.stream[source] = ids.assign(source, hosted)
		ids.open[source] = true
	}
	return ids.stream[source]
}

func (ids *gatewayCallIDs) call(source string, hosted bool) string {
	if ids.open[source] {
		delete(ids.open, source)
		if !hosted {
			return ids.stream[source]
		}
	}
	return ids.assign(source, hosted)
}

// Gateway can announce a provisional ID, then finish the same call under
// another ID. Compare decoded values without rounding integer arguments.
func gatewayArgumentsEqual(left, right string) bool {
	return gatewayArgumentsEqualWithinDepth(left, right, 256)
}

func gatewayArgumentsEqualWithinDepth(left, right string, depth int) bool {
	if !jsonwire.ValidWithinDepth(left, depth) || !jsonwire.ValidWithinDepth(right, depth) {
		return false
	}
	if left == right {
		return true
	}
	decode := func(raw string) any {
		var value any
		d := json.NewDecoder(strings.NewReader(raw))
		d.UseNumber()
		_ = d.Decode(&value)
		return gatewayTypedNumbers(value)
	}
	return reflect.DeepEqual(decode(left), decode(right))
}

func gatewayTypedNumbers(value any) any {
	switch v := value.(type) {
	case json.Number:
		if i, err := v.Int64(); err == nil {
			return i
		}
		if strings.ContainsAny(v.String(), ".eE") {
			if f, err := v.Float64(); err == nil {
				return f
			}
		}
	case []any:
		for i := range v {
			v[i] = gatewayTypedNumbers(v[i])
		}
	case map[string]any:
		for key, item := range v {
			v[key] = gatewayTypedNumbers(item)
		}
	}
	return value
}
