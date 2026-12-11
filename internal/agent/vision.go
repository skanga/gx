package agent

import (
	"context"
	"encoding/json"
	"slices"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/profile"
	"gx/internal/session"
	"gx/internal/workspace"
)

type visionProvider interface {
	VisionRoute(context.Context) (string, bool)
	InspectImages(context.Context, string, []model.Image, int) (model.VisionResult, error)
}

// A denial covers the request. A session grant can satisfy a configured ask for
// its target. With unmatched targets, fx requires a grant for every image.
func visionRuleDecision(rules profile.PermissionRules, action *workspace.Action, grants []permissions.Grant) string {
	targets := action.VisionPermissionTargets()
	if len(targets) == 0 {
		return ""
	}
	allMatched, allGranted := true, true
	var ask, usedGrant bool
	for _, target := range targets {
		granted := slices.ContainsFunc(grants, func(g permissions.Grant) bool { return g.AllowsVisionTarget(target.Path) })
		allGranted = allGranted && granted
		switch rules.Decision("vision", target.Path) {
		case "deny":
			return "deny"
		case "ask":
			ask = ask || !granted
			usedGrant = usedGrant || granted
		case "":
			allMatched = false
		}
	}
	switch {
	case ask:
		return "ask"
	case allMatched && !usedGrant:
		return "allow"
	case allMatched || allGranted:
		return "session"
	default:
		return ""
	}
}

func (a *Agent) visionNotice(result model.VisionResult) {
	if !result.ProviderUnavailable {
		return
	}
	const tip = "Tip: This model doesn’t support OCR, and Vision is unavailable right now. Try switching to a vision-capable model."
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
	images := session.AttachmentCatalogFor(messages)
	current := images[len(images)-count:]
	operations := map[string]session.Operation{}
	for _, op := range a.Session.Operations() {
		if op.Call.Name == "vision" {
			operations[op.Call.ID] = op
		}
	}
	settled := map[int]bool{}
	requests := map[string]workspace.VisionRequest{}
	positions := make(map[int]int, len(images))
	for i, im := range images {
		if im.DroppedDigest == "" {
			positions[im.ID] = i + 1
		}
	}
	visible := len(images) - count
	for _, m := range messages[start:] {
		if m.Role == "user" || m.Role == "steering" {
			visible += len(m.Images)
		}
		for _, call := range m.Calls {
			if call.Name != "vision" || call.ArgumentError != "" || call.HostedName != "" {
				continue
			}
			// PreToolUse can amend the image selection before approval.
			if op, ok := operations[call.ID]; ok {
				call = op.Call
			}
			req, err := workspace.ParseVisionRequest(call.Arguments)
			unavailable := func(id int) bool { return positions[id] == 0 || positions[id] > visible }
			if err == nil && len(req.IDs) > 0 && !slices.ContainsFunc(req.IDs, unavailable) {
				requests[call.ID] = req
			}
		}
		if m.Role != "tool" {
			continue
		}
		req, ok := requests[m.ToolCallID]
		if !ok {
			continue
		}
		delete(requests, m.ToolCallID)
		op := operations[m.ToolCallID]
		// StartAt records the "vision" target after attachment preflight and
		// approval. A finished attempt settles its IDs even on provider failure.
		if op.Status == "denied" || op.Target == "vision" && (op.Status == "completed" || op.Status == "error") {
			for _, id := range req.IDs {
				settled[id] = true
			}
			continue
		}
		if op.Status != "" && op.Status != "completed" && op.Status != "error" {
			continue
		}
		// Imported or older results may lack the resolved execution target.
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
		if im.DroppedDigest == "" && !settled[im.ID] {
			pending = append(pending, im.ID)
		}
	}
	return pending
}
