package agent

import (
	"context"
	"encoding/json"
	"slices"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/profile"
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
	denied := map[string]bool{}
	for _, op := range a.Session.Operations() {
		if op.Call.Name == "vision" && op.Status == "denied" {
			denied[op.Call.ID] = true
		}
	}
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
		if denied[m.ToolCallID] {
			for _, id := range req.IDs {
				settled[id] = true
			}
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
		if im.DroppedDigest == "" && !settled[im.ID] {
			pending = append(pending, im.ID)
		}
	}
	return pending
}
