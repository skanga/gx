package provider

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

type googlePart struct{ Type, Text string }
type googleStep struct {
	Type, ID, Name, Signature string
	Summary, Content          []googlePart
	Arguments                 json.RawMessage
}
type googleEvent struct {
	Type  string `json:"event_type"`
	Index *int
	Step  googleStep
	Delta struct {
		Type                       string
		Text, Signature, Arguments *string
		Content                    googlePart
	}
	Interaction struct {
		ID, Model, Status string
		Usage             *googleUsage
	}
	Usage *googleUsage
	Error struct{ Code json.RawMessage }
}
type googleUsage struct {
	Input   *int64          `json:"total_input_tokens"`
	Output  *int64          `json:"total_output_tokens"`
	Cached  json.RawMessage `json:"total_cached_tokens"`
	Thought json.RawMessage `json:"total_thought_tokens"`
}

func (u *googleUsage) apply(msg *model.Message) error {
	if u == nil {
		return nil
	}
	if u.Input != nil && *u.Input < 0 || u.Output != nil && *u.Output < 0 {
		return errInvalid
	}
	if msg.Usage == nil {
		msg.Usage = &model.Usage{}
	}
	if u.Input != nil {
		msg.Usage.Input = u.Input
	}
	if u.Output != nil {
		msg.Usage.Output = u.Output
	}
	for _, v := range []struct {
		raw    json.RawMessage
		target **int64
	}{{u.Cached, &msg.Usage.CacheRead}, {u.Thought, &msg.Usage.Reasoning}} {
		if n, err := strconv.ParseInt(string(v.raw), 10, 64); err == nil && n >= 0 {
			*v.target = &n
		}
	}
	return nil
}

type googleStreamStep struct {
	googleStep
	args, signature, summary strings.Builder
	stopped                  bool
}

type googleStream struct {
	capture             *visionCapture
	name                string
	allowTools          bool
	emit                func(string)
	progress            streamProgress
	msg                 model.Message
	content             strings.Builder
	steps               []*googleStreamStep
	created             bool
	status              string
	calls, thoughtBytes int
}

func readGoogleReply(r io.Reader, emit func(string), name string, allowTools bool, report model.StreamProgress, prior *gatewayCallIDs, capture *visionCapture) (model.Message, error) {
	reader := newEventReader(r, "google")
	s := googleStream{capture: capture, name: name, allowTools: allowTools, emit: emit, progress: streamProgress{firstOutput: traceOutput(r), report: report}, msg: model.Message{Role: "assistant"}}
	for count := 0; count < 100000; count++ {
		raw, err := reader.next()
		if err == io.EOF || raw == "[DONE]" {
			return s.finish(prior)
		}
		if err != nil {
			return model.Message{}, streamReadFailure(err)
		}
		var e googleEvent
		if err := decodeStreamEvent(raw, &e); err != nil {
			return model.Message{}, err
		}
		if err := s.accept(e); err != nil {
			return model.Message{}, err
		}
	}
	return model.Message{}, StreamDecodeError("TooManyEvents")
}

func (s *googleStream) accept(e googleEvent) error {
	switch e.Type {
	case "":
		return errInvalid
	case "error", "interaction.failed":
		return googleStreamFailure(e.Error.Code)
	case "interaction.created", "interaction.completed":
		if s.status != "" || e.Type == "interaction.created" && s.created || e.Type == "interaction.completed" && !s.created {
			return errInvalid
		}
		if id := e.Interaction.ID; id != "" {
			if len(id) > 256 || (s.msg.GenerationID != "" && s.msg.GenerationID != id) {
				return errInvalid
			}
			s.msg.GenerationID = id
		}
		if e.Type == "interaction.created" {
			s.created = true
			s.msg.ServedModel = e.Interaction.Model
			return nil
		}
		switch e.Interaction.Status {
		case "completed", "requires_action", "incomplete":
			s.status = e.Interaction.Status
		case "failed", "cancelled":
			return errors.New("Gemini interaction did not complete")
		default:
			return errInvalid
		}
		return e.Interaction.Usage.apply(&s.msg)
	case "step.start", "step.stop", "step.delta":
		if !s.created || s.status != "" || e.Index == nil {
			return errInvalid
		}
		index := *e.Index
		if e.Type == "step.start" {
			if index != len(s.steps) || index >= 1024 || e.Step.Type == "" {
				return errInvalid
			}
			return s.startStep(e.Step)
		}
		if index < 0 || index >= len(s.steps) || s.steps[index].stopped {
			return errInvalid
		}
		step := s.steps[index]
		if e.Type == "step.stop" {
			step.stopped = true
			return e.Usage.apply(&s.msg)
		}
		switch step.Type {
		case "model_output", "thought", "function_call":
		default:
			return nil
		}
		switch e.Delta.Type {
		case "text":
			if step.Type != "model_output" || e.Delta.Text == nil {
				return errInvalid
			}
			return s.appendText(*e.Delta.Text)
		case "thought_signature":
			if step.Type != "thought" || e.Delta.Signature == nil {
				return errInvalid
			}
			return s.appendThought(&step.signature, *e.Delta.Signature, false)
		case "thought_summary":
			if step.Type != "thought" {
				return errInvalid
			}
			if e.Delta.Content.Type == "text" {
				return s.appendThought(&step.summary, e.Delta.Content.Text, true)
			}
		case "arguments_delta":
			if step.Type != "function_call" || e.Delta.Arguments == nil || step.args.Len()+len(*e.Delta.Arguments) > 1<<20 {
				return errInvalid
			}
			step.args.WriteString(*e.Delta.Arguments)
			s.progress.add(&s.progress.arguments, *e.Delta.Arguments)
		}
	}
	return nil
}
func (s *googleStream) appendText(text string) error {
	if s.capture == nil && s.content.Len()+len(text) > 8<<20 {
		return errInvalid
	}
	s.content.WriteString(s.capture.prefix(text))
	if text != "" && s.emit != nil {
		s.emit(text)
	}
	return nil
}
func (s *googleStream) appendThought(dst *strings.Builder, text string, summary bool) error {
	if s.thoughtBytes+len(text) > 4<<20 {
		return errInvalid
	}
	s.thoughtBytes += len(text)
	dst.WriteString(text)
	if summary {
		s.progress.add(&s.progress.reasoning, text)
	}
	return nil
}
func (s *googleStream) startStep(step googleStep) error {
	part := &googleStreamStep{googleStep: step}
	s.steps = append(s.steps, part)
	switch step.Type {
	case "function_call":
		if !s.allowTools || s.calls >= 128 || !functionToolName.MatchString(step.Name) {
			return errInvalid
		}
		if len(step.Arguments) > 0 && string(step.Arguments) != "null" && !googleArguments(string(step.Arguments)) {
			return errInvalid
		}
		s.calls++
		s.progress.started()
	case "model_output":
		part.Content = nil
		for _, p := range step.Content {
			if p.Type == "text" {
				if err := s.appendText(p.Text); err != nil {
					return err
				}
			}
		}
	case "thought":
		if err := s.appendThought(&part.signature, step.Signature, false); err != nil {
			return err
		}
		for _, p := range step.Summary {
			if p.Type == "text" {
				if err := s.appendThought(&part.summary, p.Text, true); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
func (s *googleStream) finish(prior *gatewayCallIDs) (model.Message, error) {
	if s.status == "" {
		return model.Message{}, incompleteStream()
	}
	if s.status != "incomplete" && (s.status == "requires_action") != (s.calls != 0) {
		return model.Message{}, errInvalid
	}
	if s.status == "incomplete" {
		s.msg.OutputCut = &model.OutputCut{}
	}
	s.msg.Content = s.content.String()
	confirmed := confirmedBeforeCut(s.calls)
	for _, step := range s.steps {
		switch step.Type {
		case "thought":
			if s.msg.Gemini == nil {
				s.msg.Gemini = &model.GeminiReplay{Model: s.name}
			}
			s.msg.Gemini.Thoughts = append(s.msg.Gemini.Thoughts, model.GeminiThought{Signature: step.signature.String(), Summary: step.summary.String()})
		case "function_call":
			args := step.args.String()
			if args == "" {
				args = string(step.Arguments)
				if args == "" || args == "null" {
					args = "{}"
				}
			}
			if jsonwire.ExceedsDepth(args, 64) {
				return model.Message{}, errInvalid
			}
			call := functionCall(step.ID, step.Name, args, 64)
			if cut := s.msg.OutputCut; cut != nil && (len(s.msg.Calls)+cut.Skipped >= confirmed || !step.stopped || call.ArgumentError != "") {
				cut.Skipped++
				if cut.FirstTool == "" {
					cut.FirstTool = step.Name
				}
				continue
			}
			s.msg.Calls = append(s.msg.Calls, call)
		}
	}
	assignReplyCallIDs(s.msg.Calls, prior)
	if s.msg.OutputCut != nil {
		if s.msg.OutputCut.Skipped > 0 {
			s.msg.Gemini = nil
		}
		return s.msg, model.ErrOutputLimit
	}
	return s.msg, nil
}

func googleStreamFailure(raw json.RawMessage) error {
	var code string
	_ = json.Unmarshal(raw, &code)
	status := 0
	switch code {
	case "invalid_request", "invalid_argument":
		status = 400
	case "unauthenticated", "unauthorized":
		status = 401
	case "permission_denied", "forbidden":
		status = 403
	case "request_too_large", "payload_too_large":
		return httpFailure{status: http.StatusRequestEntityTooLarge}
	case "rate_limit_exceeded", "resource_exhausted", "too_many_requests":
		status = 429
	case "internal_error", "internal", "server_error":
		status = 500
	case "bad_gateway":
		status = 502
	case "service_unavailable", "unavailable", "overloaded":
		status = 503
	case "gateway_timeout", "deadline_exceeded":
		status = 504
	default:
		return errors.New("Gemini interaction failed")
	}
	return responseFailure(&http.Response{StatusCode: status}, false)
}
