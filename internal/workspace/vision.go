package workspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"unicode/utf8"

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

var (
	errVisionJSON          = errors.New("vision arguments are invalid: InvalidVisionJson. Send focus and exactly one of paths or image_ids, each a list.")
	errVisionRequest       = errors.New("vision arguments are invalid: InvalidVisionRequest. Send focus and exactly one of paths or image_ids, each a list.")
	errDuplicateVisionPath = errors.New("vision arguments are invalid: DuplicateImagePath. List each image once.")
)

func unusedVisionSource(raw json.RawMessage) bool {
	return bytes.Equal(raw, []byte("null")) || len(raw) >= 2 && raw[0] == '[' && len(bytes.TrimSpace(raw[1:len(raw)-1])) == 0
}

func visionPathLimit() int {
	switch runtime.GOOS {
	case "windows":
		return 32767*3 + 1
	case "darwin", "ios", "freebsd", "openbsd", "netbsd", "dragonfly", "illumos", "solaris":
		return 1024
	default:
		return 4096
	}
}

func ParseVisionRequest(raw string) (VisionRequest, error) {
	var r VisionRequest
	if !utf8.ValidString(raw) || !json.Valid([]byte(raw)) {
		return r, errVisionJSON
	}
	d := json.NewDecoder(strings.NewReader(raw))
	if first, _ := d.Token(); first != json.Delim('{') {
		return r, errVisionRequest
	}
	fields := make(map[string]json.RawMessage, 3)
	for d.More() {
		key, _ := d.Token()
		name := key.(string)
		switch name {
		case "focus", "image_ids", "paths":
		default:
			return r, errVisionRequest
		}
		if fields[name] != nil {
			return r, errVisionJSON
		}
		var value json.RawMessage
		if err := d.Decode(&value); err != nil {
			return r, errVisionJSON
		}
		fields[name] = value
	}
	ids, paths := fields["image_ids"], fields["paths"]
	if ids != nil && paths != nil {
		switch {
		case unusedVisionSource(ids):
			ids = nil
		case unusedVisionSource(paths):
			paths = nil
		}
	}
	if (ids == nil) == (paths == nil) || len(fields["focus"]) == 0 || fields["focus"][0] != '"' || json.Unmarshal(fields["focus"], &r.Focus) != nil {
		return r, errVisionRequest
	}
	if strings.Trim(r.Focus, " \n\r\t") == "" {
		return r, errors.New("vision arguments are invalid: EmptyFocus. Say what to look for in focus.")
	}
	if len(r.Focus) > 4096 {
		return r, errors.New("vision arguments are invalid: FocusTooLong. Shorten focus.")
	}
	if ids != nil {
		if ids[0] != '[' {
			return r, errVisionRequest
		}
		if json.Unmarshal(ids, &r.IDs) != nil {
			return r, errors.New("vision arguments are invalid: InvalidImageId. Image ids are positive integers.")
		}
		if len(r.IDs) == 0 {
			return r, errors.New("vision arguments are invalid: EmptyImageIds. List at least one image.")
		}
		seen := make(map[int]bool, len(r.IDs))
		for _, id := range r.IDs {
			if id <= 0 {
				return r, errors.New("vision arguments are invalid: InvalidImageId. Image ids are positive integers.")
			}
			if seen[id] {
				return r, errors.New("vision arguments are invalid: DuplicateImageId. List each image once.")
			}
			seen[id] = true
		}
	} else {
		if paths[0] != '[' {
			return r, errVisionRequest
		}
		if json.Unmarshal(paths, &r.Paths) != nil {
			return r, errors.New("vision arguments are invalid: InvalidImagePath. Each path must be a non-empty file path.")
		}
		if len(r.Paths) == 0 {
			return r, errors.New("vision arguments are invalid: EmptyPaths. List at least one image.")
		}
		seen := make(map[string]bool, len(r.Paths))
		for _, path := range r.Paths {
			if strings.Trim(path, " \n\r\t") == "" || len(path) > visionPathLimit() {
				return r, errors.New("vision arguments are invalid: InvalidImagePath. Each path must be a non-empty file path.")
			}
			if seen[path] {
				return r, errDuplicateVisionPath
			}
			seen[path] = true
		}
	}
	return r, nil
}

type visionTarget struct {
	canonical string
	identity  os.FileInfo
}
type visionRequestAction struct {
	images  []model.Image
	ids     []int
	focus   string
	targets []visionTarget
}

func (w *Workspace) prepareVision(call model.Call) (*Action, error) {
	if w.InspectImages == nil {
		return nil, errors.New("Unsupported tool: vision")
	}
	action, err := w.PrepareVisionPermission(call)
	if err != nil {
		return nil, err
	}
	if len(action.vision.ids) > 0 {
		catalog := map[int]model.Image{}
		if w.AttachmentCatalog != nil {
			for _, im := range w.AttachmentCatalog() {
				catalog[im.ID] = im
			}
		}
		for _, id := range action.vision.ids {
			im, found := catalog[id]
			if !found {
				return nil, errors.New("Each image ID must identify a distinct authorized attachment.")
			}
			action.vision.images = append(action.vision.images, im)
		}
	}
	return action, nil
}

// PrepareVisionPermission resolves the permission targets without accessing image contents.
func (w *Workspace) PrepareVisionPermission(call model.Call) (*Action, error) {
	r, err := ParseVisionRequest(call.Arguments)
	if err != nil {
		return nil, err
	}
	v := &visionRequestAction{focus: r.Focus, ids: r.IDs}
	if len(r.IDs) > 0 {
		return &Action{Call: call, vision: v, workspace: w, Target: "vision", Routine: true}, nil
	}
	seen := map[string]bool{}
	var names []string
	inside := true
	for _, raw := range r.Paths {
		target, err := w.resolve(raw)
		if err != nil {
			return nil, err
		}
		if seen[target] {
			return nil, errors.New("Vision paths must reference different files; two paths resolve to the same file.")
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
			return nil, errors.New("Vision paths must reference regular files.")
		}
		v.targets = append(v.targets, visionTarget{target, info})
		names = append(names, target)
		inside = inside && w.containingRoot(target) != ""
	}
	encoded, _ := json.Marshal(names)
	return &Action{Call: call, vision: v, workspace: w, Target: string(encoded), Routine: inside}, nil
}

type PermissionTarget struct {
	Role, Path string
}

func (a *Action) VisionPermissionTargets() []PermissionTarget {
	if a.vision == nil {
		return nil
	}
	if len(a.vision.ids) > 0 {
		return []PermissionTarget{{"target", "vision"}}
	}
	var targets []PermissionTarget
	for _, target := range a.vision.targets {
		targets = append(targets, PermissionTarget{"image", target.canonical})
	}
	return targets
}

func (a *Action) inspectVision(ctx context.Context) (string, error) {
	images := a.vision.images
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
	path, err := w.resolve(t.canonical)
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
