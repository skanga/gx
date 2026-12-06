package agent

import (
	"context"
	"encoding/json"
	"slices"

	"gx/internal/model"
	"gx/internal/workspace"
)

type visionProvider interface {
	VisionRoute() (string, bool)
	InspectImages(context.Context, string, []model.Image, int) (model.VisionResult, error)
}

func (a *Agent) inspectImages(ctx context.Context, call model.Call, args workspace.VisionRequest) error {
	p, ok := a.Provider.(visionProvider)
	if !ok {
		return a.recordSkipped(call, "invalid", "Unsupported tool: vision")
	}
	if name, fallback := p.VisionRoute(); name == "" || !fallback {
		return a.recordSkipped(call, "invalid", "Unsupported tool: vision")
	}
	catalog := map[int]model.Image{}
	for _, im := range a.Session.AttachmentCatalog() {
		catalog[im.ID] = im
	}
	selected := make([]model.Image, 0, len(args.IDs))
	for _, id := range args.IDs {
		im, ok := catalog[id]
		if !ok {
			return a.recordSkipped(call, "invalid", "Each image ID must identify a distinct authorized attachment.")
		}
		selected = append(selected, im)
		delete(catalog, id)
	}
	if err := a.Session.Start(call, "User-attached image snapshots"); err != nil {
		return err
	}
	result, err := p.InspectImages(ctx, args.Focus, selected, a.Workspace.ContextLimits.VisionOutputBytes())
	out := result.Content
	status := "completed"
	if !result.Success || err != nil {
		status = "error"
	}
	if err != nil {
		out = err.Error()
	}
	if ctx.Err() != nil {
		status = "cancelled"
	}
	if err != nil || ctx.Err() != nil {
		result = model.VisionResult{Content: out, Usage: result.Usage}
	}
	if err := a.Session.FinishVision(call.ID, status, result); err != nil {
		return err
	}
	display := result.Content
	if result.FailureDetail != "" {
		display = result.FailureDetail
	}
	if a.ToolEvent != nil {
		a.ToolEvent(call, "", status, display, nil)
	}
	if !a.groupsTool(call) {
		a.printToolResult(display+"\n", status != "completed")
	}
	a.visionNotice(result)
	return ctx.Err()
}

func (a *Agent) visionNotice(result model.VisionResult) {
	if !result.ProviderUnavailable {
		return
	}
	const tip = "Vision is unavailable right now. Try switching to a vision-capable model."
	if a.Notice != nil {
		a.Notice(tip)
	} else if a.Print != nil {
		a.Print("[notice] " + tip + "\n")
	}
}

// Reconstruct the current turn's attachment gate from durable tool results, so a
// resumed call or compacted prompt cannot settle a different image by accident.
func (a *Agent) pendingVisionIDs() []int {
	messages := a.Session.Messages()
	start := len(messages) - 1
	for start >= 0 && messages[start].Role != "user" {
		start--
	}
	if start < 0 {
		return nil
	}
	count := len(messages[start].Images)
	for _, m := range messages[start+1:] {
		if m.Role == "steering" {
			count += len(m.Images)
		}
	}
	if count == 0 {
		return nil
	}
	images := a.Session.AttachmentCatalog()
	current := images[len(images)-count:]
	settled := map[int]bool{}
	calls := map[string]workspace.VisionRequest{}
	for _, m := range messages[start+1:] {
		for _, call := range m.Calls {
			call = workspace.CarriedTool(call)
			if call.Name == "vision" {
				if req, err := workspace.ParseVisionRequest(call.Arguments); err == nil {
					calls[call.ID] = req
				}
			}
		}
		if m.Role != "tool" {
			continue
		}
		req, ok := calls[m.ToolCallID]
		if !ok || len(req.IDs) == 0 {
			continue
		}
		var r struct {
			Images []struct {
				ID     int `json:"image_id"`
				Status string
			}
		}
		if json.Unmarshal([]byte(m.Content), &r) != nil {
			continue
		}
		for _, v := range r.Images {
			if (v.Status == "ok" || v.Status == "failed") && slices.Contains(req.IDs, v.ID) {
				settled[v.ID] = true
			}
		}
	}
	var pending []int
	for _, im := range current {
		if !settled[im.ID] {
			pending = append(pending, im.ID)
		}
	}
	return pending
}
