// Package provider translates streaming model APIs into assistant turns.
package provider

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gx/internal/gateway"
	"gx/internal/googleauth"
	"gx/internal/jsonwire"
	"gx/internal/model"
	"gx/internal/netdiag"
	"gx/internal/profile"
	"gx/internal/promptcache"
	"gx/internal/reviewrecord"
)

type Client struct {
	NativeImagesOnly                           bool // The host supplies tools and does not delegate images to another model.
	HostCredentials                            bool // Embedded transport supplies provider authorization.
	selectedModel                              atomic.Pointer[string]
	runningModel                               atomic.Pointer[string]
	GoogleCredentialSource                     string // Explicit choice for this conversation; empty uses the profile.
	Routing                                    profile.GatewayRouting
	configuredTransportOnce                    sync.Once
	configuredTransport                        *http.Transport
	helperMu                                   sync.Mutex
	helperLoading                              chan struct{}
	helper                                     *helperCredential
	Connection                                 *profile.ModProvider
	imageLimits                                sync.Map // connection and model -> accepted request byte ceiling learned after a rejection.
	capabilityCatalog                          atomic.Pointer[capabilityCatalog]
	gatewayPickerCatalog                       atomic.Pointer[gatewayPickerCatalog]
	localPass                                  gatewayPassState
	sharedPass                                 *gatewayPassState
	gatewayChecks                              sync.WaitGroup
	UltrafastMode                              func() bool
	FastMode                                   func() bool
	ReasoningEffort                            func() string
	Protocol, BaseURL, Model, APIKey, AuthPath string
	HTTP                                       *http.Client
	listen                                     func(string, string) (net.Listener, error) // Overridden by in-memory callback tests.
	issuer                                     string                                     // Overridden by local OAuth tests.
}

func (c *Client) httpClient() *http.Client {
	client := http.Client{}
	if c.HTTP != nil {
		client = *c.HTTP
	}
	// Never forward credentials or history through a redirect.
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &client
}

type object = map[string]any

func (c *Client) requestBody(name, endpointHash string, history []model.Message, tools []model.Tool) (object, error) {
	codex := c.responses()
	result := object{"model": name, "stream": true}
	if !codex {
		result["stream_options"] = object{"include_usage": true}
	}
	schemas := make([]object, 0, len(tools))
	for _, t := range tools {
		def := object{"name": t.Name, "description": t.Description, "parameters": t.Parameters}
		if codex {
			def["type"] = "function"
		} else {
			def = object{"type": "function", "function": def}
		}
		schemas = append(schemas, def)
	}
	if len(schemas) > 0 {
		result["tools"] = schemas
	}
	items := make([]object, 0, len(history))
	var instructions []string
	var pending []model.Image
	var batchCalls []model.Call
	var imageTool string
	imageResults := 0
	wireIDs := map[string]string{}
	for i, m := range history {
		if codex {
			switch m.Role {
			case "system", "developer":
				if m.Content != "" {
					instructions = append(instructions, m.Content)
				}
			case "tool":
				var output any = m.Content
				if len(m.Images) > 0 {
					output = userContent(m, true)
				}
				items = append(items, object{"type": "function_call_output", "call_id": m.ToolCallID, "output": output})
			case "user":
				items = append(items, object{"role": "user", "content": userContent(m, true)})
			case "assistant":
				replay := m.Codex
				if replay != nil && (replay.Model != name || replay.EndpointHash != endpointHash) {
					replay = nil
				}
				assistant, err := model.ResponsesAssistantInput(m.Content, replay)
				if err != nil {
					switch c.Protocol {
					case "codex":
						return nil, StreamDecodeError("InvalidOpenAICodexProviderState")
					case "grok":
						return nil, StreamDecodeError("InvalidXaiGrokProviderState")
					default:
						return nil, StreamDecodeError("InvalidProviderState")
					}
				}
				items = append(items, assistant...)
				for _, call := range m.Calls {
					items = append(items, object{"type": "function_call", "call_id": call.ID, "name": call.Name, "arguments": call.Arguments})
				}
			}
		} else {
			item := object{"role": m.Role, "content": m.Content}
			var protected []string
			if m.Role == "assistant" && (m.Chat != nil || m.Codex != nil || m.Gemini != nil || m.Anthropic != nil || m.Gateway != nil) {
				var retained bool
				var err error
				protected, retained, err = replayChat(item, m, endpointHash, name)
				if err != nil {
					return nil, err
				}
				if m.Content == "" && len(m.Calls) == 0 && !retained {
					continue
				}
				if m.Content == "" {
					item["content"] = nil
				}
			}
			if m.Role == "user" && len(m.Images) > 0 {
				item["content"] = userContent(m, false)
			}
			if m.Role == "tool" {
				item["tool_call_id"] = m.ToolCallID
				if id, ok := wireIDs[m.ToolCallID]; ok {
					item["tool_call_id"] = id
					delete(wireIDs, m.ToolCallID)
				}
			}
			if len(m.Calls) > 0 {
				batchCalls = m.Calls
				calls := make([]object, 0, len(m.Calls))
				for j, call := range m.Calls {
					id := call.ID
					if protected != nil {
						id = protected[j]
						wireIDs[call.ID] = id
					}
					calls = append(calls, object{"type": "function", "id": id, "function": object{"name": call.Name, "arguments": call.Arguments}})
				}
				item["tool_calls"] = calls
			}
			items = append(items, item)
			if m.Role == "tool" && len(m.Images) > 0 {
				pending = append(pending, m.Images...)
				imageResults++
				imageTool = ""
				for _, call := range batchCalls {
					if call.ID == m.ToolCallID {
						imageTool = call.Name
						break
					}
				}
			}
			if len(pending) > 0 && (i+1 == len(history) || history[i+1].Role != "tool") {
				label := fmt.Sprintf("Tool results returned %d image(s).", len(pending))
				if imageResults == 1 && imageTool != "" {
					label = fmt.Sprintf("The tool %q returned %d image(s).", imageTool, len(pending))
				}
				items = append(items, object{"role": "user", "content": userContent(model.Message{Content: label, Images: pending}, false)})
				pending = nil
				imageResults = 0
			}
		}
	}
	if codex {
		prompt := strings.Join(instructions, "\n\n")
		if prompt == "" {
			prompt = "You are a helpful assistant."
		}
		if c.grok() {
			result["instructions"] = prompt
			result["input"] = items
		} else {
			result["input"] = append([]object{{"role": "developer", "content": []object{{"type": "input_text", "text": prompt}}}}, items...)
		}
		result["store"] = false
		result["include"] = []string{"reasoning.encrypted_content"}
		if len(schemas) > 0 {
			result["tool_choice"] = "auto"
			result["parallel_tool_calls"] = true
		}
		result["text"] = object{"verbosity": "low"}
	} else {
		result["messages"] = items
	}
	return result, nil
}

// Validate saved calls before assigning wire aliases. An alias is always
// short enough to send, even when the original ID exceeds the replay limit.
func (c *Client) validateResponsesReplay(history []model.Message, name, binding string) error {
	for _, m := range history {
		if m.Role != "assistant" {
			continue
		}
		if c.retainedReplay(m, name, binding) && len(m.Codex.Parts) > maxResponsesStateBytes {
			return responsesLimitError(c.Protocol, "ProviderStateTooLarge")
		}
		if len(m.Calls) > maxResponsesToolCalls {
			return responsesLimitError(c.Protocol, "ToolCallLimitExceeded")
		}
		for _, call := range m.Calls {
			if call.ID == "" || len(call.ID) > maxResponsesIdentityBytes || call.Name == "" || len(call.Name) > maxResponsesIdentityBytes {
				return responsesLimitError(c.Protocol, "ToolCallLimitExceeded")
			}
			if len(call.Arguments) > maxResponsesArgumentBytes {
				return responsesLimitError(c.Protocol, "ToolArgumentsTooLarge")
			}
			if !call.ProviderExecuted && (!strings.HasPrefix(strings.TrimLeft(call.Arguments, " \t\r\n"), "{") || !jsonwire.Valid([]byte(call.Arguments)) || !jsonwire.ValidWithinDepth(call.Arguments, 256)) {
				return StreamDecodeError("InvalidToolArguments")
			}
		}
	}
	return nil
}

func (c *Client) buildRequest(name, endpointHash, effort string, history []model.Message, tools []model.Tool, effortLevels []string) (object, error) {
	return c.buildRequestWithIDs(name, endpointHash, effort, history, tools, effortLevels, nil, true)
}

func (c *Client) buildRequestWithIDs(name, endpointHash, effort string, history []model.Message, tools []model.Tool, effortLevels []string, requestIDs *map[string]string, cachePrompt bool) (object, error) {
	projected := false
	for i, m := range history {
		if m.CompactionHandoff && (m.Gateway == nil || c.Protocol != "gateway" || m.Gateway.Model != name) {
			if !projected {
				history = slices.Clone(history)
				projected = true
			}
			text := m.ReplayFallback
			if text == "" {
				text = "<compacted_conversation>\n" + m.Content + "\n</compacted_conversation>\n"
			}
			history[i] = model.Message{Role: "user", Content: text}
		}
	}
	if c.Connection != nil {
		if c.responses() {
			endpointHash = c.SessionConnectionID()
		} else {
			endpointHash = c.connectionBinding()
		}
	}
	if conn := c.replayConnection(); conn != nil {
		history = conn.projectFXConnection(history, endpointHash)
	}
	history = projectRepeatedCalls(history, c.Protocol == "gateway")
	if c.responses() {
		if err := c.validateResponsesReplay(history, name, endpointHash); err != nil {
			return nil, err
		}
	}
	aliases, err := c.toolCallAliases(history, name, endpointHash)
	if err != nil {
		return nil, err
	}
	if requestIDs != nil {
		*requestIDs = aliases
	}
	history = projectToolIDs(history, aliases)
	history = carryContextNotes(history)
	var body object
	if c.google() {
		return googleBody(name, effort, history, tools)
	}
	if c.Protocol == "gateway" {
		return gatewayBody(name, history, tools, effortLevels, cachePrompt), nil
	}
	if c.anthropic() {
		body, err = c.anthropicBody(name, history, tools)
	} else {
		body, err = c.requestBody(name, endpointHash, history, tools)
	}
	if err != nil {
		return nil, err
	}
	if c.Connection == nil {
		return body, nil
	}
	if c.responses() {
		delete(body, "include")
		delete(body, "text")
		delete(body, "parallel_tool_calls")
		delete(body, "tool_choice")
		items := body["input"].([]object)
		hasSystem := slices.ContainsFunc(history, func(m model.Message) bool { return (m.Role == "system" || m.Role == "developer") && m.Content != "" })
		if hasSystem {
			items[0]["role"] = "system"
		} else {
			body["input"] = items[1:]
		}
	}
	meta := c.Connection.ModelMetadata(name)
	if meta.MaxOutputTokens != 0 {
		field := meta.OutputField
		if c.responses() {
			field = "max_output_tokens"
		} else if field == "" {
			field = "max_tokens"
		}
		body[field] = requestOutputLimit(meta.MaxOutputTokens, meta.ContextWindow)
	}
	if c.responses() && len(meta.Efforts) > 0 {
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	for key, v := range meta.Request {
		body[key] = v
	}
	effective := model.EffectiveEffort(meta.EffortNames(), effort)
	for _, level := range meta.Efforts {
		if level.Name == effective {
			for key, v := range level.Fields {
				body[key] = v
			}
			break
		}
	}
	if len(tools) > 0 && c.Connection.ToolChoice == "send" {
		if c.anthropic() {
			body["tool_choice"] = object{"type": "auto"}
		} else {
			body["tool_choice"] = "auto"
		}
	}
	return body, nil
}

// SelectModel updates the model for the next prompt. Model is the initial
// value supplied by the caller before a selection is made.
func (c *Client) SelectModel(id string) { c.selectedModel.Store(&id) }

func (c *Client) SelectedModel() string {
	if id := c.selectedModel.Load(); id != nil {
		return *id
	}
	return c.Model
}

// TurnModel is also used by auxiliary calls that share this agent's turn,
// including permission review and compaction.
func (c *Client) TurnModel() string {
	if id := c.runningModel.Load(); id != nil {
		return *id
	}
	return c.SelectedModel()
}

func (c *Client) CallIdentity() (string, string) {
	return safeCallText(c.Protocol, 256), safeCallText(c.TurnModel(), 1024)
}

type turnSelectionKey struct{}
type selectedTurn struct {
	model   string
	client  *Client
	options model.TurnSelection
}

// BeginTurnSelection keeps the options of an admitted prompt through tool calls
// and retries. A child or a later turn captures its own selection.
func (c *Client) BeginTurnSelection(ctx context.Context) (context.Context, func()) {
	id := c.SelectedModel()
	selected := selectedTurn{client: c, model: id, options: c.liveSelection(id)}
	c.runningModel.Store(&id)
	finish := func() { c.runningModel.CompareAndSwap(&id, nil) }
	return context.WithValue(ctx, turnSelectionKey{}, selected), finish
}

func (c *Client) requestModelID(ctx context.Context) string {
	if selected, ok := ctx.Value(turnSelectionKey{}).(selectedTurn); ok && selected.client == c {
		return selected.model
	}
	return c.TurnModel()
}

func (c *Client) TurnSelection(ctx context.Context) model.TurnSelection {
	selected, ok := ctx.Value(turnSelectionKey{}).(selectedTurn)
	var options model.TurnSelection
	if ok && selected.client == c {
		options = selected.options
	} else {
		options = c.liveSelection(c.TurnModel())
	}
	options.Fast = options.Fast && !model.FastDisabled(ctx)
	return options
}

func lowerRecoveryEffort(caps Capabilities, effort string) bool {
	if slices.Contains(caps.Efforts, "low") {
		switch model.EffectiveEffort(caps.Efforts, effort) {
		case "auto", "medium", "high", "xhigh", "max":
			return true
		}
	}
	return false
}

// WillLowerEffort uses the same model capabilities as the next recovery request.
func (c *Client) WillLowerEffort(ctx context.Context) bool {
	caps, err := c.modelCapabilities(ctx, c.requestModelID(ctx))
	return err == nil && lowerRecoveryEffort(caps, c.TurnSelection(ctx).Effort)
}

func (c *Client) liveSelection(id string) model.TurnSelection {
	s := model.TurnSelection{Provider: safeCallText(c.Protocol, 256), Model: safeCallText(id, 1024)}
	if c.ReasoningEffort != nil {
		s.Effort = c.ReasoningEffort()
	}
	s.Ultrafast = c.UltrafastMode != nil && c.UltrafastMode()
	s.Fast = !s.Ultrafast && c.FastMode != nil && c.FastMode()
	return s
}

// BindsReasoning reports whether a local summary must fold every completed turn.
func (c *Client) BindsReasoning() bool { return model.BindsReasoning(c.TurnModel()) }

func (c *Client) Turn(ctx context.Context, history []model.Message, tools []model.Tool, emit func(string)) (model.Message, error) {
	return c.conversationTurn(ctx, history, tools, emit, false)
}

// TurnAfterCompaction checks the rebuilt envelope against the usable window
// before submitting it, even when compaction followed a provider refusal.
func (c *Client) TurnAfterCompaction(ctx context.Context, history []model.Message, tools []model.Tool, emit func(string)) (model.Message, error) {
	return c.conversationTurn(ctx, history, tools, emit, true)
}

var ErrUltrafastUnavailable = errors.New("UltrafastUnavailable")

func (c *Client) CheckUltrafast(ctx context.Context) error {
	if c.Protocol != "gateway" || !strings.HasPrefix(c.requestModelID(ctx), "openai/") {
		return ErrUltrafastUnavailable
	}
	if c.Routing.Strict != nil && *c.Routing.Strict && len(c.Routing.Order) > 0 && !slices.Contains(c.Routing.Order, "openai") {
		return errors.New("ultrafast requires openai in the strict provider order")
	}
	caps, err := c.modelCapabilities(ctx, c.requestModelID(ctx))
	if err != nil {
		return err
	}
	if !caps.Ultrafast {
		return ErrUltrafastUnavailable
	}
	return nil
}

func (c *Client) ValidateTurnSpeed(ctx context.Context) error {
	if c.TurnSelection(ctx).Ultrafast {
		return c.CheckUltrafast(ctx)
	}
	return nil
}

func (c *Client) conversationTurn(ctx context.Context, history []model.Message, tools []model.Tool, emit func(string), rebuilt bool) (model.Message, error) {
	selection := c.TurnSelection(ctx)
	return c.turnRequest(ctx, history, tools, emit, c.requestModelID(ctx), selection.Effort, selection.Fast, rebuilt, nil, conversationRequest, selection.Ultrafast)
}

func (c *Client) turn(ctx context.Context, history []model.Message, tools []model.Tool, emit func(string), name, effort string, fast, rebuilt bool, format *ResponseFormat) (model.Message, error) {
	return c.turnRequest(ctx, history, tools, emit, name, effort, fast, rebuilt, format, auxiliaryRequest, false)
}

type requestPurpose int

const (
	auxiliaryRequest requestPurpose = iota
	conversationRequest
	checkpointRequest
	reviewRequest
	titleRequest
)

func (p requestPurpose) cachePrompt() bool {
	return p == conversationRequest || p == checkpointRequest
}

func (c *Client) turnRequest(ctx context.Context, history []model.Message, tools []model.Tool, emit func(string), name, effort string, fast, rebuilt bool, format *ResponseFormat, purpose requestPurpose, ultra bool) (reply model.Message, resultErr error) {
	warm := promptcache.From(ctx)
	var generation uint64
	if warm.Cache != nil && purpose.cachePrompt() {
		var usage *model.Usage
		generation, usage = warm.Cache.Begin()
		if usage != nil && warm.Record != nil {
			if err := warm.Record(usage); err != nil {
				promptcache.Trace(ctx, "event=usage_not_saved err=%T", err)
			}
		}
	}
	history = model.WithholdDroppedImages(history)
	if c.claudeCLI() || c.copilot() {
		if ultra {
			return model.Message{}, ErrUltrafastUnavailable
		}
		if c.claudeCLI() {
			return c.claudeTurn(ctx, history, tools, emit, name, format)
		}
		return c.copilotTurn(ctx, history, tools, emit, name, format)
	}
	title := purpose == titleRequest
	var zero model.Message
	var passTeam gatewayTeam
	if c.Protocol == "gateway" {
		passTeam = gatewayTeam{c.ConnectionID(), c.catalogCredential()}
	}
	codex := c.responses()
	if c.Connection != nil && !codex && !c.anthropic() && c.Connection.Protocol != "openai-chat-completions" {
		return zero, fmt.Errorf("unsupported configured protocol %s", c.Connection.Protocol)
	}
	if c.Connection == nil && !codex && c.Protocol != "" && c.Protocol != "chat" && c.Protocol != "gateway" && !c.google() {
		return zero, errors.New("unknown provider protocol")
	}
	if name == "" {
		return zero, errors.New("select a provider model with -model or GX_MODEL")
	}
	suffix := "/chat/completions"
	if c.google() {
		suffix = "/interactions"
	} else if c.Protocol == "gateway" {
		suffix = "/v4/ai/language-model"
	} else if codex {
		suffix = "/responses"
	} else if c.anthropic() {
		suffix = "/messages"
	}
	// A configured URL can contain credentials. Persist only its fingerprint.
	endpointHash := c.endpointHash()
	current := len(history)
	if purpose == conversationRequest {
		current = currentPromptIndex(history)
	}
	var usable uint64
	var supported *bool
	catalogFast := fast && (c.Protocol == "gateway" || c.Protocol == "codex") && c.Connection == nil
	if c.HostCredentials && c.Protocol == "gateway" || rebuilt || catalogFast || hasToolImages(history) || (format == nil && hasPromptImages(history)) {
		caps, err := c.modelCapabilities(ctx, name)
		if err != nil {
			return zero, err
		}
		if rebuilt {
			usable = usableInputTokens(caps)
		}
		supported = caps.ImageInput
	}
	if format == nil {
		if c.textOnlyModel(name) {
			history = c.projectVisionReferences(name, history)
		} else if (supported == nil || !*supported) && hasPromptImages(history[current:]) {
			if supported == nil {
				if line := c.catalogConnectionLine(ctx); line != "" {
					return zero, &model.ImageCatalogFailure{Diagnostic: line}
				}
				return zero, model.ImageCapabilityUnavailable
			}
			return zero, model.NativeImageUnavailable
		}
		if purpose == conversationRequest && supported == nil {
			c.reportCatalogFallback(ctx, hasPromptImages(history[:current]), hasToolImages(history), catalogFast)
		}
		history = projectEarlierImages(history, current, supported)
		history = projectToolImageRoute(history, supported, c.textOnlyModel(name))
		history = projectRequestImages(history)
	}
	options := object{}
	if ultra {
		if err := c.CheckUltrafast(ctx); err != nil {
			return zero, err
		}
	}
	updatesSupported := c.Protocol == "gateway" && model.GatewayCompactionVendor(name) == "openai"
	if purpose == conversationRequest && updatesSupported {
		// A recovered prompt keeps its saved effort, including across restarts.
		for i := len(history) - 1; i >= 0; i-- {
			if history[i].Role == "user" && history[i].TurnEffort != "" {
				effort = history[i].TurnEffort
				break
			}
		}
	}
	requestedEffort := effort
	var anchor string
	var effortLevels []string
	recovery := model.RecoveryFrom(ctx)
	if purpose != checkpointRequest && (recovery.RaiseLimit || recovery.LowerEffort) {
		caps, capErr := c.modelCapabilities(ctx, name)
		if capErr != nil {
			return zero, capErr
		}
		if recovery.LowerEffort && lowerRecoveryEffort(caps, effort) {
			effort = "low"
		}
		if recovery.RaiseLimit && (c.Connection != nil || !codex || c.grok()) {
			if limit := recoveryOutputLimit(caps); limit != 0 {
				field := "max_tokens"
				if codex {
					field = "max_output_tokens"
				} else if c.Connection != nil && c.Connection.ModelMetadata(name).OutputField != "" {
					field = c.Connection.ModelMetadata(name).OutputField
				}
				options[field] = limit
			}
		}
	}
	if updatesSupported {
		first := model.GatewayEffortAnchor(history)
		switch {
		case purpose == checkpointRequest:
			// The anchor comes from the full conversation, even if the
			// archived prefix predates the first turn that saved an effort.
			anchor = effort
			if anchor == "" {
				anchor = "auto"
			}
		case purpose == conversationRequest && effort == requestedEffort:
			// Only a resend that actually lowers effort drops the updates.
			anchor = first
		}
		if anchor != "" {
			effort = anchor
			if first != "" {
				levels, err := c.GatewayEffortLevels(ctx)
				if err != nil {
					return zero, err
				}
				effortLevels = levels
			}
		}
	}
	var adaptiveReasoning bool
	hasEffort := effort != "" && effort != "auto"
	if c.Protocol == "gateway" {
		if limit, ok := options["max_tokens"]; ok {
			options["maxOutputTokens"] = limit
			delete(options, "max_tokens")
		}
		providerOptions := object{}
		gatewayOptions := object{}
		if purpose.cachePrompt() {
			gatewayOptions["caching"] = "auto"
		}
		if ultra {
			gatewayOptions["only"] = []string{"openai"}
			providerOptions["openai"] = object{"serviceTier": "ultrafast"}
		}
		if purpose == reviewRequest && model.GatewayCacheFamily(name) == "openai" {
			providerOptions["openai"] = object{"promptCacheOptions": object{"mode": "explicit"}}
		}
		if !ultra && len(c.Routing.Order) > 0 {
			field := "order"
			if c.Routing.Strict != nil && *c.Routing.Strict {
				field = "only"
			}
			gatewayOptions[field] = c.Routing.Order
		}
		useCatalogLimit := purpose.cachePrompt() && (c.currentCatalog() != nil || c.turnCatalog(ctx) != nil)
		if hasEffort || fast || useCatalogLimit {
			caps, err := c.modelCapabilities(ctx, name)
			if err != nil {
				return zero, err
			}
			adaptiveReasoning = len(caps.Efforts) > 0
			if _, overridden := options["maxOutputTokens"]; purpose.cachePrompt() && !overridden && caps.MaxOutputTokens != 0 {
				options["maxOutputTokens"] = requestOutputLimit(caps.MaxOutputTokens, caps.ContextWindow)
			}
			if effective := model.EffectiveEffort(caps.Efforts, effort); hasEffort && effective != "auto" {
				options["reasoning"] = effective
			}
			if fast && caps.Fast && !ultra {
				gatewayOptions["speed"] = "fast"
			}
		}
		if len(gatewayOptions) > 0 {
			providerOptions["gateway"] = gatewayOptions
		}
		if vendor, ok := ctx.Value(gatewayCompactionKey{}).(string); ok {
			opts, _ := providerOptions[vendor].(object)
			if opts == nil {
				opts = object{}
				providerOptions[vendor] = opts
			}
			if vendor == "openai" {
				opts["compactionTrigger"] = true
			} else {
				opts["compaction"] = object{"type": "summarize"}
			}
		}
		if len(providerOptions) > 0 {
			options["providerOptions"] = providerOptions
		}
	} else if c.grok() && fast && !hasEffort {
		options["service_tier"] = "priority"
	} else if c.Connection == nil && codex && (hasEffort || fast) {
		caps, err := c.modelCapabilities(ctx, name)
		if err != nil {
			return zero, err
		}
		if fast && (caps.Fast || c.grok()) {
			options["service_tier"] = "priority"
		}
		effort = model.EffectiveEffort(caps.Efforts, effort)
		if effort == "minimal" && !c.grok() {
			effort = "low"
		}
		if effort != "auto" {
			options["reasoning"] = object{"effort": effort, "summary": "auto"}
		}
	} else if c.Connection == nil && !codex && !c.google() && hasEffort {
		options["reasoning_effort"] = effort
	}
	var sentEffort string
	var requestIDs map[string]string
	build := func(messages []model.Message) ([]byte, error) {
		request, err := c.buildRequestWithIDs(name, endpointHash, effort, messages, tools, effortLevels, &requestIDs, purpose.cachePrompt())
		if err != nil {
			return nil, err
		}
		if title && c.Connection == nil {
			switch c.Protocol {
			case "gateway":
				request["toolChoice"] = object{"type": "none"}
			case "codex":
				request["tool_choice"] = "none"
				request["parallel_tool_calls"] = true
			}
		}
		if title && (c.Protocol != "codex" || c.Connection != nil) {
			field := "max_tokens"
			switch {
			case c.Protocol == "gateway":
				field = "maxOutputTokens"
			case c.responses():
				field = "max_output_tokens"
			case c.Connection != nil && c.Connection.ModelMetadata(name).OutputField != "":
				field = c.Connection.ModelMetadata(name).OutputField
			}
			request[field] = 128
		}
		maps.Copy(request, options)
		if c.google() {
			config := request["generation_config"].(object)
			if limit, ok := request["max_tokens"]; ok {
				config["max_output_tokens"] = limit
				delete(request, "max_tokens")
			}
			if len(tools) > 0 && model.VisionRequired(ctx) {
				config["tool_choice"] = "any"
			}
		}
		if model.VisionRequired(ctx) && c.Protocol == "gateway" && len(tools) > 0 {
			request["toolChoice"] = object{"type": "required"}
		}
		if model.VisionRequired(ctx) && c.Connection != nil && c.Connection.ToolChoice == "send" {
			if c.anthropic() {
				request["tool_choice"] = object{"type": "any"}
			} else {
				request["tool_choice"] = "required"
			}
		}
		if purpose == reviewRequest && len(tools) > 0 {
			if c.Connection != nil || c.Protocol == "chat" || c.Protocol == "" || c.grok() {
				field := "max_tokens"
				limit := uint32(2048)
				if c.Connection != nil {
					meta := c.Connection.ModelMetadata(name)
					if meta.MaxOutputTokens > 0 {
						limit = min(limit, meta.MaxOutputTokens)
					}
					if meta.OutputField != "" {
						field = meta.OutputField
					}
				}
				if c.responses() {
					field = "max_output_tokens"
				}
				request[field] = limit
			}
			switch {
			case c.Protocol == "gateway":
				request["toolChoice"] = object{"type": "required"}
				request["maxOutputTokens"] = 2048
			case c.google():
				config := request["generation_config"].(object)
				config["tool_choice"] = "any"
			case c.Connection == nil && (codex || c.Protocol == "chat" || c.Protocol == ""):
				request["tool_choice"] = "required"
			case c.Connection != nil && c.Connection.ToolChoice == "send":
				if c.anthropic() {
					request["tool_choice"] = object{"type": "any"}
				} else {
					request["tool_choice"] = "required"
				}
			}
		}
		if model.ToolCallsDisabled(ctx) {
			switch {
			case c.Protocol == "gateway" && c.Connection == nil:
				request["toolChoice"] = object{"type": "none"}
			case c.Connection == nil && (c.Protocol == "codex" || c.grok()):
				if len(tools) > 0 || c.Protocol == "codex" {
					request["tool_choice"] = "none"
				}
			default:
				delete(request, "tools")
				delete(request, "tool_choice")
				delete(request, "parallel_tool_calls")
				if c.google() {
					delete(request["generation_config"].(object), "tool_choice")
				}
			}
		}
		if c.Protocol == "gateway" && model.ToolRecoveryFrom(ctx) == model.ReconcileProviderTool {
			request["toolChoice"] = object{"type": "none"}
		}
		if format != nil {
			c.applyResponseFormat(request, *format)
		}
		sentEffort = ""
		switch v := request["reasoning"].(type) {
		case object:
			sentEffort, _ = v["effort"].(string)
		case string:
			sentEffort = v
		default:
			sentEffort, _ = request["reasoning_effort"].(string)
		}
		return json.Marshal(request)
	}
	key := imageLimitKey{c.ConnectionID(), name}
	limit := c.imageLimit(key)
	var resp *http.Response
	var body []byte
	var view []model.Message
	var err error
	var cost model.RequestEstimate
	trace := modelTrace{template: netdiag.NewCall(ctx, time.Now(), "gateway", false), events: model.ModelEventsFrom(ctx)}
	trace.template.Model = safeCallText(name, 64)
	trace.template.Provider = safeCallText(c.Protocol, 64)
	if trace.template.Provider == "" {
		trace.template.Provider = "chat"
	}
	defer func() { trace.finish(reply, resultErr) }()
	lastRefused := -1
	for {
		body, view, err = fitImageRequest(ctx, history, limit, build)
		if err != nil {
			return zero, err
		}
		sent := imageCount(view)
		if format != nil && sent != imageCount(history) {
			return zero, fmt.Errorf("structured request exceeds provider image limit")
		}
		if lastRefused >= 0 && sent >= lastRefused {
			return zero, model.ErrContextOverflow
		}
		if usable > 0 {
			cost, err = measureRequest(body, view, build)
			if err != nil {
				return zero, err
			}
			if cost.TextTokens > usable {
				return zero, fmt.Errorf("compacted request exceeds the model context window (estimated %d input tokens, %d available)", cost.TextTokens, usable)
			}
		}
		trace.template.Effort = safeCallText(sentEffort, 64)
		if purpose == reviewRequest {
			reviewrecord.Capture(ctx, name, body)
		}
		resp, err = c.requestModel(ctx, http.MethodPost, suffix, "text/event-stream", body, name, title, &trace)
		if err == nil {
			break
		}
		var retry *model.RetryFailure
		if errors.As(err, &retry) {
			retry.Fast = options["service_tier"] == "priority"
		}
		trace.finish(zero, err)
		if errors.Is(err, errGatewayUpdatesRefused) && ctx.Err() == nil && slices.ContainsFunc(view, func(m model.Message) bool {
			return m.Role == "user" && m.EffortUpdate != "" && slices.Contains(effortLevels, m.EffortUpdate)
		}) {
			// A fallback can reject updates before any model runs. Retry this
			// request once. Keep the saved updates for the next request.
			if purpose == conversationRequest {
				level := model.EffectiveEffort(effortLevels, requestedEffort)
				delete(options, "reasoning")
				if level != "auto" {
					options["reasoning"] = level
				}
			}
			effortLevels = nil
			lastRefused = -1
			continue
		}
		if !errors.Is(err, errRequestTooLarge) {
			return zero, err
		}
		if sent == 0 {
			return zero, model.ErrContextOverflow
		}
		lastRefused = sent
		limit = c.lowerImageLimit(key, len(body)/4*3)
	}
	defer resp.Body.Close()
	forward := emit
	emit = func(text string) {
		if text != "" {
			trace.output()
		}
		if forward != nil {
			forward(text)
		}
	}
	capture, _ := ctx.Value(visionCaptureKey{}).(*visionCapture)
	var msg model.Message
	if c.google() {
		prior := newGatewayCallIDs(ctx, view)
		msg, err = readGoogleReply(resp.Body, emit, name, len(tools) > 0, ctx, &prior, capture)
	} else if c.Protocol == "gateway" {
		var hostedSearch string
		for _, tool := range tools {
			if tool.GatewayID != "" {
				hostedSearch = tool.Name
				break
			}
		}
		credential := strings.TrimPrefix(resp.Request.Header.Get("Authorization"), "Bearer ")
		msg, err = readGatewaySearchReply(ctx, resp.Body, emit, name, hostedSearch, credential, view...)
		var failed *GatewayStreamFailure
		if errors.As(err, &failed) {
			failed.selected = safeCallText(c.requestModelID(ctx), 64)
			failed.fast = fast
		}
		msg.UltrafastUnconfirmed = ultra && !msg.UltrafastServed
	} else if c.anthropic() {
		prior := newGatewayCallIDs(ctx, view)
		msg, err = readAnthropicReply(resp.Body, emit, len(tools) > 0, format, name, ctx, &prior, capture)
		if msg.Anthropic != nil {
			msg.Anthropic.Model = name
			msg.Anthropic.Connection = c.connectionBinding()
			msg.Anthropic.FXBinding = c.fxSessionConnectionID()
		}
	} else {
		prior := newGatewayCallIDs(ctx, view)
		protocol := c.Protocol
		if c.Connection != nil {
			protocol = c.Connection.Protocol
		}
		msg, err = readModelStreamContext(ctx, resp.Body, protocol, name, emit, &prior, capture)
	}

	if model.ToolCallsDisabled(ctx) && (c.Connection != nil || c.google() || c.Protocol == "chat" || c.Protocol == "") && len(msg.Calls) > 0 {
		return zero, errors.New("unexpected tool call while tool choice is none")
	}
	reserveReplyAliases(&msg, view, requestIDs)
	if cause := finishResponse(resp.Body); cause != nil {
		var timeout *phaseTimeout
		if errors.As(cause, &timeout) && ctx.Err() == nil {
			return zero, connectionFailure(timeout)
		}
		return zero, cause
	}
	if ctx.Err() != nil {
		return zero, ctx.Err()
	}
	if errors.Is(err, errStreamTooDeep) || errors.Is(err, errStreamDuplicateKey) {
		return msg, c.invalidStreamCode(err)
	}
	var streamRetry *model.RetryFailure
	if errors.As(err, &streamRetry) {
		streamRetry.Fast = options["service_tier"] == "priority"
		if streamRetry.Cause == "unreadable" {
			code := c.malformedStreamCode()
			if c.google() {
				return msg, code
			}
			streamRetry.Err = code
		}
	}
	if (err == nil || errors.Is(err, model.ErrOutputLimit)) && msg.Usage != nil && msg.Usage.Input != nil && *msg.Usage.Input > 0 {
		if cost.Bytes == 0 {
			var measureErr error
			cost, measureErr = measureRequest(body, view, build)
			if measureErr != nil {
				return zero, measureErr
			}
		}
		cost.Connection, cost.Model = key.connection, name
		msg.RequestEstimate = &cost
	}
	if strings.EqualFold(msg.ServedBy, "token-pass") && (err == nil || errors.Is(err, model.ErrOutputLimit)) {
		c.observeGatewayPass(passTeam, true)
	}
	if warm.Cache != nil && purpose == conversationRequest && err == nil && c.Connection == nil && c.Protocol == "gateway" && strings.HasPrefix(name, "anthropic/") && resp.Request.Header.Get("Authorization") != "" {
		// Budget-only thinking models can spend thousands of tokens even with
		// a one-token reply cap. Only adaptive reasoning is eligible.
		if sentEffort == "" || adaptiveReasoning {
			snap, _ := resp.Request.Context().Value(gatewayPingAuthKey{}).(gatewayPingSnapshot)
			if ping := c.gatewayCachePing(resp.Request, body, name); ping != nil && !snap.started.IsZero() {
				warm.Cache.Arm(ctx, generation, snap.started, name, ping)
			}
		}
	}
	if purpose == checkpointRequest && msg.Gateway != nil {
		msg.Gateway.ReasoningAnchor = anchor
	}
	if msg.Chat != nil {
		msg.Chat.Binding = endpointHash
		if c.Connection != nil {
			msg.Chat.Binding = c.connectionBinding()
		}
		if conn := c.replayConnection(); conn != nil {
			msg.Chat.FXBinding = conn.fxSessionConnectionID()
		}
		msg.Chat.Model = name
	}
	if msg.Codex != nil {
		msg.Codex.EndpointHash = endpointHash
		if c.Connection != nil {
			msg.Codex.EndpointHash = c.SessionConnectionID()
			msg.Codex.FXBinding = c.fxSessionConnectionID()
		}
		msg.Codex.Model = name
	}
	return msg, err
}

const codexBase = model.CodexBaseURL
const codexReviewer = "gpt-5.6-luna"

func (c *Client) endpointHash() string { return fmt.Sprintf("%x", sha256.Sum256([]byte(c.baseURL()))) }

// ConnectionID scopes preferences without storing the configured URL.
func (c *Client) ConnectionID() string {
	return c.Protocol + ":" + c.endpointHash()
}

// EndpointOrigin omits userinfo, paths and queries that may contain credentials.
func (c *Client) EndpointOrigin() string {
	u, err := url.Parse(c.baseURL())
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

func (c *Client) grok() bool { return c.Protocol == "grok" && c.Connection == nil }

func (c *Client) responses() bool {
	return c.Protocol == "codex" || c.grok() || c.Connection != nil && c.Connection.Protocol == "openai-responses"
}

func (c *Client) baseURL() string {
	if c.claudeCLI() {
		return "claude-cli://stdio"
	}
	if c.copilot() {
		return "copilot-cli://stdio"
	}
	if c.Connection != nil {
		return c.Connection.BaseURL
	}
	if c.Protocol == "gateway" {
		if c.HostCredentials {
			return gateway.SDKOrigin
		}
		base, _ := gateway.Origin()
		return base
	}
	if c.Protocol == "google" {
		return "https://generativelanguage.googleapis.com/v1beta"
	}
	if c.grok() {
		return model.GrokBaseURL
	}
	if base := strings.TrimRight(c.BaseURL, "/"); base != "" {
		return base
	}
	if c.Protocol == "codex" {
		return codexBase
	}
	return "https://api.openai.com/v1"
}

func (c *Client) request(ctx context.Context, method, suffix, accept string, body []byte) (*http.Response, error) {
	return c.requestModel(ctx, method, suffix, accept, body, c.requestModelID(ctx), false, nil)
}
func (c *Client) requestModel(ctx context.Context, method, suffix, accept string, body []byte, name string, title bool, trace *modelTrace) (*http.Response, error) {
	codex := c.Protocol == "codex"
	cred := credentials{AccessToken: c.APIKey}
	var planAccess googleauth.Access
	googlePlan := false
	if c.google() && !c.HostCredentials {
		usePlan, err := googleauth.UsePlan(c.GoogleCredentialSource)
		if err != nil {
			return nil, err
		}
		var key string
		if usePlan {
			planAccess, err = googleauth.PlanAccess(ctx, googleauth.Access{})
			key = planAccess.Token
			if key == "" && err == nil {
				return nil, errors.New("Google plan sign-in changed; run gx login google")
			}
			googlePlan = true
			if suffix != "/interactions" {
				return nil, errors.New("unsupported Google plan endpoint")
			}
			suffix += ":createPerUserQuota"
		} else {
			key, _, err = gateway.GeminiCredential(ctx, c.APIKey)
		}
		if err != nil {
			return nil, err
		}
		if key == "" {
			return nil, errors.New(googleAuthHelp)
		}
		cred.AccessToken = key
	}
	account, _ := ctx.Value(subscriptionAccountKey{}).(string)
	modelTurn := !title && suffix == "/responses" && method == http.MethodPost
	if c.grok() && (!validModelID(name) || strings.Contains(name, " ")) {
		return nil, errors.New("invalid Grok model ID")
	}
	if c.grok() && c.HostCredentials {
		cred.AccessToken = ""
	} else if c.grok() {
		var access gateway.GrokAccess
		var err error
		if title {
			access, err = gateway.LocalGrokCredential()
		} else {
			access, err = gateway.GrokCredential(ctx, "", account)
		}
		if err != nil {
			if modelTurn && errors.Is(err, gateway.ErrGrokLoginRequired) {
				if account == "" {
					account = access.Account
				}
				return nil, subscriptionSignInExpired("grok", credentials{AccountID: account}, err)
			}
			return nil, err
		}
		cred.AccessToken, cred.AccountID = access.Token, access.Account
	}
	diagnostic, _ := ctx.Value(diagnosticCatalogKey{}).(bool)
	subscription := codex && c.APIKey == ""
	codexTurn := subscription && modelTurn
	if subscription {
		if c.baseURL() != codexBase && c.issuer == "" {
			return nil, errors.New("subscription credentials require the Codex endpoint")
		}
		var err error
		if title || diagnostic {
			cred, err = c.load()
			if diagnostic && err == nil && !cred.ExpiresAt.After(time.Now()) {
				return nil, ErrLoginRequired
			}
		} else {
			cred, err = c.access(ctx, "")
		}
		if err != nil {
			if codexTurn && (errors.Is(err, errRefreshRejected) || errors.Is(err, ErrLoginRequired)) {
				if account == "" {
					account = cred.AccountID
				}
				return nil, subscriptionSignInExpired("codex", credentials{AccountID: account}, err)
			}
			return nil, err
		}
	}
	base := c.baseURL()
	var requestTeam gatewayTeam
	var gatewayAuth gateway.RequestAuth
	if c.Protocol == "gateway" && c.HostCredentials {
		gatewayAuth = gateway.RequestAuth{Key: c.APIKey, Source: "API key"}
		requestTeam = gatewayTeam{c.ConnectionID(), gatewayAuth.Fingerprint()}
	} else if c.Protocol == "gateway" {
		var err error
		base, err = gateway.Origin()
		if err != nil {
			return nil, err
		}
		if title {
			gatewayAuth = gateway.LocalRequestAuth()
		} else {
			gatewayAuth, err = gateway.RequestCredential(ctx)
		}
		cred.AccessToken = gatewayAuth.Key
		if err != nil {
			if !title && suffix == "/v4/ai/language-model" && gateway.SignInRequired(err) {
				if saved := gateway.LocalRequestAuth(); saved.Source == "Vercel login" {
					return nil, &SignInExpired{httpFailure: httpFailure{status: 401, detail: err.Error()}, Provider: "gateway", Fingerprint: fmt.Sprintf("%x", saved.Fingerprint())}
				}
			}
			return nil, err
		}
		requestTeam = gatewayTeam{c.ConnectionID(), gatewayAuth.Fingerprint()}
		if cred.AccessToken == "" {
			return nil, errors.New("set AI_GATEWAY_API_KEY or VERCEL_OIDC_TOKEN to use gateway chat")
		}
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, method, base+suffix, bytes.NewReader(body))
		if err != nil {
			return nil, errors.New("invalid provider URL")
		}
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.Header.Set("Accept", accept)
		if c.google() && c.HostCredentials {
			req.Header.Set("x-gx-session-id", model.ConversationID(ctx))
		} else if c.google() && !googlePlan {
			req.Header.Set("x-goog-api-key", cred.AccessToken)
		} else if cred.AccessToken != "" {
			req.Header.Set("Authorization", "Bearer "+cred.AccessToken)
		}
		if c.Protocol == "gateway" {
			if gatewayAuth.Team != "" {
				req.Header.Set("x-vercel-ai-gateway-team", gatewayAuth.Team)
			}
			req.Header.Set("ai-gateway-protocol-version", "0.0.1")
			req.Header.Set("ai-language-model-specification-version", "4")
			req.Header.Set("ai-language-model-id", name)
			req.Header.Set("ai-language-model-streaming", "true")
			if !c.HostCredentials {
				req.Header.Set("x-vercel-gateway-extended-time", "true")
			}
			req.Header.Set("X-Title", "gx")
			if method == http.MethodPost && !title {
				setGatewaySessionHeaders(ctx, req.Header)
				if promptcache.From(ctx).Cache != nil {
					req = req.WithContext(context.WithValue(ctx, gatewayPingAuthKey{}, gatewayPingSnapshot{auth: gatewayAuth, started: time.Now()}))
				}
			}
		}
		var lease *helperCredential
		if c.Connection != nil {
			if lease, err = c.connectionHeaders(req); err != nil {
				return nil, err
			}
		}
		if c.anthropic() && req.Header.Get("anthropic-version") == "" {
			req.Header.Set("anthropic-version", "2023-06-01")
		}
		if c.grok() {
			req.Header.Set("x-grok-client-identifier", "gx")
			req.Header.Set("x-grok-model-override", name)
			if !c.HostCredentials {
				req.Header.Set("X-XAI-Token-Auth", "xai-grok-cli")
				req.Header.Set("x-authenticateresponse", "authenticate-response")
				req.Header.Set("x-grok-client-version", "1.0.92")
				req.Header.Set("x-grok-user-id", cred.AccountID)
			}
			if id := model.ConversationID(ctx); id != "" {
				req.Header.Set("x-grok-conv-id", id)
			}
		}
		if codex {
			req.Header.Set("OpenAI-Beta", "responses=experimental")
			req.Header.Set("originator", "gx")
			if id := model.ConversationID(ctx); id != "" {
				req.Header.Set("session-id", id)
				req.Header.Set("x-client-request-id", id)
			}
			if cred.AccountID != "" {
				req.Header.Set("ChatGPT-Account-ID", cred.AccountID)
			}
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		trace.begin()
		var resp *http.Response
		if c.Protocol == "gateway" && c.Connection == nil && method == http.MethodPost && suffix == "/v4/ai/language-model" {
			resp, err = c.sendGateway(req, trace)
		} else {
			resp, err = c.send(req)
		}
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			failure := connectionFailure(err)
			if c.Protocol == "gateway" && suffix == "/v4/ai/language-model" {
				return nil, &GatewayStreamFailure{cause: failure}
			}
			return nil, failure
		}
		if resp.Request == nil {
			// Custom transports can omit the request from the response.
			resp.Request = req
		}
		if trace != nil {
			trace.call.Status = resp.StatusCode
			resp.Body = &tracedBody{resp.Body, trace}
		}
		if resp.StatusCode != http.StatusOK {
			tooLarge := resp.StatusCode == http.StatusRequestEntityTooLarge
			overflow := false
			quota := false
			var googleFailure error
			var updatesRefused bool
			var detail []byte
			hostDenied := c.HostCredentials && c.Connection != nil && resp.StatusCode == http.StatusForbidden
			if trace != nil || hostDenied || c.Protocol == "gateway" || c.google() || resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusBadRequest {
				const maxDetail = 64 << 10
				var readErr error
				detail, readErr = io.ReadAll(io.LimitReader(resp.Body, maxDetail+1))
				if trace != nil && c.Protocol == "gateway" && suffix == "/v4/ai/language-model" {
					trace.call.RequestShape = gatewayRequestShape(body)
					if readErr == nil && len(detail) <= maxDetail {
						trace.call.GatewaySchema = gatewaySchema(detail)
					}
				}
				if trace != nil && readErr == nil && len(detail) <= maxDetail {
					trace.call.GatewayError = c.traceHTTPError(req, resp.StatusCode, detail, cred.AccessToken, lease)
				}
				if c.Protocol == "gateway" && resp.StatusCode == http.StatusBadRequest {
					tooLarge = gatewayRejectedSize(detail)
				}
				detail = detail[:min(len(detail), maxDetail)]
				if trace != nil {
					trace.call.ResponseBytes = len(detail)
				}
			}
			if c.google() {
				googleFailure = googleResponseFailure(resp, detail, name, cred.AccessToken, googlePlan)
			} else if resp.StatusCode == http.StatusTooManyRequests {
				quota = quotaExceeded(detail)
			} else if resp.StatusCode == http.StatusBadRequest {
				updatesRefused = c.Protocol == "gateway" && refusesGatewayEffortUpdates(detail)
				overflow = isContextOverflow(string(detail))
				msg := strings.ToLower(string(detail))
				tooLarge = tooLarge || strings.Contains(msg, "request_too_large") || strings.Contains(msg, "payload_too_large") || strings.Contains(msg, "request body too large")
			}
			cause := finishResponse(resp.Body)
			resp.Body.Close()
			if cause != nil {
				return nil, cause
			}
			if googlePlan && resp.StatusCode == http.StatusUnauthorized && attempt == 0 && !title {
				trace.finish(model.Message{}, googleFailure)
				next, err := googleauth.PlanAccess(ctx, planAccess)
				if err != nil {
					return nil, err
				}
				cred.AccessToken = next.Token
				continue
			}
			if hostDenied {
				var body struct {
					Detail string
					Error  struct{ Message string }
				}
				if json.Unmarshal(detail, &body) == nil {
					message := body.Detail
					if message == "" {
						message = body.Error.Message
					}
					if message != "" && !strings.Contains(message, `\u`) {
						return nil, httpFailure{status: resp.StatusCode, detail: fmt.Sprintf("provider %s returned HTTP 403: %s", c.Protocol, safeCallText(model.RedactDiagnostic(message), 256))}
					}
				}
			}
			if googleFailure != nil {
				return nil, googleFailure
			}
			if updatesRefused {
				return nil, errGatewayUpdatesRefused
			}
			if c.Protocol == "gateway" {
				credits := namesOutOfCredits(detail) || quota
				if credits || resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusPaymentRequired {
					message, noPass := gateway.HTTPDiagnostic(resp.StatusCode, detail, cred.AccessToken)
					if noPass {
						c.observeGatewayPass(requestTeam, false)
					}
					failure := httpFailure{status: resp.StatusCode, detail: message}
					if credits {
						return nil, gatewayCreditFailure{failure}
					}
					if _, restricted := gatewayRejectionReason(detail, cred.AccessToken); restricted {
						return nil, gatewayRequestRejected{failure, message}
					}
					return nil, failure
				}
			}
			if tooLarge {
				return nil, errRequestTooLarge
			}
			if overflow {
				return nil, model.ErrContextOverflow
			}
			if c.Protocol == "gateway" && resp.StatusCode == http.StatusBadRequest {
				message, _ := gatewayRejectionReason(detail, cred.AccessToken)
				return nil, gatewayRequestRejected{httpFailure{status: resp.StatusCode}, message}
			}
			if resp.StatusCode == 401 {
				trace.finish(model.Message{}, httpFailure{status: 401})
			}
			if resp.StatusCode == 401 && !title && c.Protocol == "gateway" && suffix == "/v4/ai/language-model" && gatewayAuth.Source == "Vercel login" {
				if attempt > 0 {
					diagnostic, _ := gateway.HTTPDiagnostic(resp.StatusCode, detail, cred.AccessToken)
					notice := diagnostic
					if team := gatewayAuth.DisplayTeam(); team != "" {
						notice += "\ngx sent this request for the Vercel team " + team + ".\n└ Wrong team? Press Esc twice, run /login, choose another team, and send it again."
					}
					return nil, &model.RetryFailure{Cause: "login_refused", Label: "Gateway refused the login", Notice: notice, Err: httpFailure{status: 401, detail: diagnostic}}
				}
				if next, ok := gatewayAuth.RenewRejectedLogin(ctx); ok {
					gatewayAuth, cred.AccessToken = next, next.Key
					requestTeam.credential = next.Fingerprint()
					continue
				}
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				reason, _ := gatewayRejectionReason(detail, cred.AccessToken)
				message := "Vercel sign-in expired; run gx login vercel"
				if reason != "" {
					message += " (" + reason + ")"
				}
				return nil, &SignInExpired{httpFailure: httpFailure{status: 401, detail: message}, Provider: "gateway", Fingerprint: fmt.Sprintf("%x", gatewayAuth.Fingerprint())}
			}
			if resp.StatusCode == 401 && title && attempt == 0 {
				switch {
				case c.Protocol == "gateway":
					if next, ok := gatewayAuth.StoredReplacement(); ok {
						gatewayAuth = next
						cred.AccessToken = next.Key
						requestTeam.credential = next.Fingerprint()
						continue
					}
				case c.grok() && !c.HostCredentials:
					if next, e := gateway.LocalGrokCredential(); e == nil && next.Account == cred.AccountID && next.Token != cred.AccessToken {
						cred.AccountID, cred.AccessToken = next.Account, next.Token
						continue
					}
				case subscription:
					if next, e := c.load(); e == nil && next.AccountID == cred.AccountID && next.AccessToken != cred.AccessToken {
						cred = next
						continue
					}
				case lease != nil:
					c.rejectHelper(lease)
					continue
				}
			}
			if resp.StatusCode == 401 && c.grok() && !c.HostCredentials && modelTurn && attempt == 0 {
				next, err := gateway.GrokCredential(ctx, cred.AccessToken, cred.AccountID)
				if err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					return nil, subscriptionSignInExpired("grok", cred, err)
				}
				cred.AccountID, cred.AccessToken = next.Account, next.Token
				continue
			}
			if resp.StatusCode == 401 && subscription && !title && !diagnostic && attempt == 0 {
				next, err := c.access(WithSubscriptionAccount(ctx, cred.AccountID), cred.AccessToken)
				if err != nil {
					if ctx.Err() != nil {
						return nil, ctx.Err()
					}
					if codexTurn {
						return nil, subscriptionSignInExpired("codex", cred, err)
					}
					return nil, err
				}
				cred = next
				continue
			}
			if resp.StatusCode == 401 && c.Connection != nil && len(c.Connection.Command) > 0 {
				c.rejectHelper(lease)
			}
			if resp.StatusCode == 401 {

				if c.Protocol == "gateway" {
					message, _ := gateway.HTTPDiagnostic(resp.StatusCode, detail, cred.AccessToken)
					return nil, httpFailure{status: 401, detail: message + " · Check AI_GATEWAY_API_KEY or VERCEL_OIDC_TOKEN"}
				}
				if c.grok() && !c.HostCredentials && modelTurn {
					return nil, subscriptionSignInExpired("grok", cred, errors.New("Grok rejected the login; run gx login grok"))
				}
				if c.grok() {
					return nil, httpFailure{status: 401, detail: "Grok rejected the login; run gx login grok"}
				}
				if codexTurn {
					return nil, subscriptionSignInExpired("codex", cred, errors.New("Codex rejected the login; run gx login codex"))
				}
				if subscription {
					return nil, httpFailure{status: 401, detail: "Codex rejected the login; run gx login codex"}
				}
				if c.Connection != nil {
					return nil, httpFailure{status: 401, detail: fmt.Sprintf("provider %s rejected its configured credentials", c.Protocol)}
				}
				return nil, httpFailure{status: 401, detail: "provider returned HTTP 401; check GX_API_KEY"}
			}
			return nil, responseFailure(resp, quota)
		}
		return resp, nil
	}
}

// ReviewTurn uses the subscription catalog's dedicated permission reviewer.
func (c *Client) ReviewTurn(ctx context.Context, history []model.Message) (model.Message, error) {
	return c.ReviewWithTools(ctx, history, nil)
}

func (c *Client) ReviewWithTools(ctx context.Context, history []model.Message, tools []model.Tool) (model.Message, error) {
	return c.ReviewWithModel(ctx, history, tools, "")
}

// ReplaysPendingReviewCall reports whether the reviewer accepts an unsigned
// pending tool call in its conversation. Chat Completions uses textual evidence.
func (c *Client) ReplaysPendingReviewCall() bool {
	return c.Protocol == "gateway" || c.responses() || c.google() || c.anthropic()
}

// ReviewWithModel applies the workspace reviewer override to Gateway reviews.
func (c *Client) ReviewWithModel(ctx context.Context, history []model.Message, tools []model.Tool, override string) (model.Message, error) {
	return c.turnRequest(ctx, history, tools, nil, c.ReviewerModel(override), "", false, false, nil, reviewRequest, false)
}

func (c *Client) ReviewerModel(override string) string {
	if c.UsesJevReviewer(override) {
		return jevModel(os.Getenv("TYPESAFE_API_KEY"))
	}
	name := c.TurnModel()
	if c.Protocol == "gateway" {
		name = override
		if name == "" {
			name = "openai/gpt-5.6-luna"
			if c.passCoversPair(c.TurnModel(), tokenPassDefaultModel) {
				name = tokenPassDefaultModel
			}
		}
	} else if c.Protocol == "codex" {
		name = codexReviewer
	} else if c.grok() {
		name = "grok-4.5"
	} else if c.google() {
		name = "gemini-3.8-flash"
	} else if c.Connection != nil && c.Connection.Reviewer != "" {
		name = c.Connection.Reviewer
	}
	return name
}

func userContent(m model.Message, codex bool) []object {
	textType := "text"
	if codex {
		textType = "input_text"
	}
	parts := make([]object, 0, 1+len(m.Images))
	if m.Content != "" || len(m.Images) == 0 {
		parts = append(parts, object{"type": textType, "text": m.Content})
	}
	for _, img := range m.Images {
		url := "data:" + img.MediaType + ";base64," + img.Base64
		if codex {
			parts = append(parts, object{"type": "input_image", "image_url": url})
		} else {
			parts = append(parts, object{"type": "image_url", "image_url": object{"url": url}})
		}
	}
	return parts
}

func requestOutputLimit(advertised, window uint32) uint32 {
	if window > 0 && advertised >= window {
		return min(32768, window/8)
	}
	return advertised
}

func recoveryOutputLimit(caps Capabilities) uint32 {
	window, advertised := caps.ContextWindow, caps.MaxOutputTokens
	if advertised == 0 {
		if window == 0 {
			return 32768
		}
		return min(32768, window/8)
	}
	if window == 0 || advertised < window {
		return 0
	}
	initial := min(32768, window/8)
	raised := min(65536, window/8, advertised)
	if raised <= initial {
		return 0
	}
	return raised
}
