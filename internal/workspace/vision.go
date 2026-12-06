package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"gx/internal/attachment"
	"gx/internal/model"
)

type VisionRequest struct {
	IDs   []int    `json:"image_ids"`
	Paths []string `json:"paths"`
	Focus string   `json:"focus"`
}

var VisionTool = model.Tool{Name: "vision", Description: "Inspect images for factual evidence. Supply either attached image IDs or file paths in the requested order, and a focus.", Parameters: map[string]any{
	"type": "object", "properties": map[string]any{"image_ids": map[string]any{"type": "array", "items": map[string]any{"type": "integer", "minimum": 1}}, "paths": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}, "focus": map[string]any{"type": "string"}}, "required": []string{"focus"}, "additionalProperties": false}}

func ParseVisionRequest(raw string) (VisionRequest, error) {
	var r VisionRequest
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if !json.Valid([]byte(raw)) || d.Decode(&r) != nil || (len(r.IDs) > 0) == (len(r.Paths) > 0) || strings.TrimSpace(r.Focus) == "" || len(r.Focus) > 4096 {
		return r, errors.New("provide either image_ids or paths and a nonempty focus of at most 4096 bytes")
	}
	return r, nil
}

type visionTarget struct {
	raw, canonical string
	identity       os.FileInfo
}
type visionPaths struct {
	focus   string
	targets []visionTarget
}

func (w *Workspace) prepareVision(call model.Call) (*Action, error) {
	if w.InspectImages == nil {
		return nil, errors.New("unsupported tool: vision")
	}
	r, err := ParseVisionRequest(call.Arguments)
	if err != nil {
		return nil, err
	}
	if len(r.Paths) == 0 {
		return nil, errors.New("expected image paths")
	}
	v := &visionPaths{focus: r.Focus}
	seen := map[string]bool{}
	var names []string
	inside := true
	for _, raw := range r.Paths {
		if strings.TrimSpace(raw) == "" {
			return nil, errors.New("empty image path")
		}
		target, err := w.resolve(raw)
		if err != nil {
			return nil, err
		}
		if seen[target] {
			return nil, errors.New("duplicate image path")
		}
		seen[target] = true
		if err = w.checkFile(target); err != nil {
			return nil, err
		}
		info, err := os.Stat(target)
		if err != nil {
			return nil, err
		}
		if !info.Mode().IsRegular() {
			return nil, errors.New("expected a regular image file")
		}
		v.targets = append(v.targets, visionTarget{raw, target, info})
		names = append(names, target)
		inside = inside && w.containingRoot(target) != ""
	}
	encoded, _ := json.Marshal(names)
	return &Action{Call: call, vision: v, workspace: w, Target: string(encoded), Routine: inside}, nil
}

func (a *Action) inspectPaths(ctx context.Context) (string, error) {
	var images []model.Image
	for i, t := range a.vision.targets {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		im, err := a.workspace.visionSnapshot(t)
		if err != nil {
			return "", err
		}
		im.ID = i + 1
		images = append(images, im)
	}
	result, err := a.workspace.InspectImages(ctx, a.vision.focus, images, a.workspace.ContextLimits.VisionOutputBytes())
	a.Usage = result.Usage
	if err == nil {
		a.VisionResult = &result
	}
	if !result.Success && err == nil {
		return "", errors.New(result.Content)
	}
	return result.Content, err
}

func (w *Workspace) visionSnapshot(t visionTarget) (model.Image, error) {
	var zero model.Image
	path, err := w.resolve(t.raw)
	if err != nil {
		return zero, err
	}
	if path != t.canonical {
		return zero, errors.New("vision target changed after preview")
	}
	f, err := w.openTextFile(path)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	check := func() error {
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if !os.SameFile(info, t.identity) || info.Size() != t.identity.Size() || !info.ModTime().Equal(t.identity.ModTime()) {
			return errors.New("vision target changed after preview")
		}
		return nil
	}
	if err = check(); err != nil {
		return zero, err
	}
	if t.identity.Size() > attachment.MaxImageBytes {
		return zero, fmt.Errorf("image exceeds %d bytes", attachment.MaxImageBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, attachment.MaxImageBytes+1))
	if err != nil {
		return zero, err
	}
	if err = check(); err != nil {
		return zero, err
	}
	return attachment.ImageFromBytes("", data)
}
