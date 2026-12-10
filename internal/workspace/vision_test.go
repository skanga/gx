package workspace

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gx/internal/attachment"
	"gx/internal/model"
)

func TestVisionRequestSources(t *testing.T) {
	for _, args := range []string{
		`{"focus":" inspect ","image_ids":[2,1]}`,
		`{"image_ids":[2,1],"paths":null,"focus":" inspect "}`,
		`{"paths":[ ],"focus":" inspect ","image_ids":[2,1]}`,
	} {
		request, err := ParseVisionRequest(args)
		if err != nil || request.Focus != " inspect " || !slices.Equal(request.IDs, []int{2, 1}) || len(request.Paths) != 0 {
			t.Fatalf("%s: %+v %v", args, request, err)
		}
	}
	for _, empty := range []string{"[]", "null"} {
		request, err := ParseVisionRequest(`{"focus":"look","paths":["b","a"],"image_ids":` + empty + `}`)
		if err != nil || !slices.Equal(request.Paths, []string{"b", "a"}) {
			t.Fatal(request, err)
		}
	}
}

func TestInvalidVisionRequestDiagnostics(t *testing.T) {
	for _, tc := range []struct{ args, code string }{
		{`{"image_ids":[1],`, "InvalidVisionJson"},
		{`{"focus":"\ud800","image_ids":[1]}`, "InvalidVisionJson"},
		{`{"focus":"look","image_ids":[1],"image_ids":[2]}`, "InvalidVisionJson"},
		{`{"focus":"look","IMAGE_IDS":[1]}`, "InvalidVisionRequest"},
		{`{"focus":"look","image_ids":[1],"paths":["a"]}`, "InvalidVisionRequest"},
		{`{"focus":"look","image_ids":[1],"path":"a"}`, "InvalidVisionRequest"},
		{`{"focus":null,"image_ids":[1]}`, "InvalidVisionRequest"},
		{`{"focus":" \n\t","image_ids":[1]}`, "EmptyFocus"},
		{`{"focus":"` + strings.Repeat("猫", 1366) + `","paths":["a"]}`, "FocusTooLong"},
		{`{"focus":"look","image_ids":[]}`, "EmptyImageIds"},
		{`{"focus":"look","image_ids":[],"paths":[]}`, "EmptyPaths"},
		{`{"focus":"look","image_ids":[1,1]}`, "DuplicateImageId"},
		{`{"focus":"look","image_ids":[0]}`, "InvalidImageId"},
		{`{"focus":"look","image_ids":[1.5]}`, "InvalidImageId"},
		{`{"focus":"look","paths":["a","a"]}`, "DuplicateImagePath"},
		{`{"focus":"look","paths":[" \t"]}`, "InvalidImagePath"},
		{`{"focus":"look","paths":[null]}`, "InvalidImagePath"},
		{`{"focus":"look","paths":["` + strings.Repeat("x", maxToolPathBytes()+1) + `"]}`, "InvalidImagePath"},
	} {
		_, err := ParseVisionRequest(tc.args)
		if err == nil || !strings.HasPrefix(err.Error(), "vision arguments are invalid: "+tc.code+". ") {
			t.Errorf("%s: %v", tc.code, err)
		}
	}
}

func TestVisionCanonicalTargetDiagnostics(t *testing.T) {
	w, err := Open(t.TempDir(), filepath.Join(t.TempDir(), "auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(w.Root, "sample"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ paths, message string }{
		{`["."]`, "Vision paths must reference regular files."},
		{`["sample","./sample"]`, "Vision paths must reference different files; two paths resolve to the same file."},
	} {
		_, err := w.PrepareVisionPermission(model.Call{Name: "vision", Arguments: `{"focus":"inspect","paths":` + tc.paths + `}`})
		if err == nil || err.Error() != tc.message {
			t.Errorf("%s: got %v, want %s", tc.paths, err, tc.message)
		}
	}
}

func TestVisionPathSnapshotAfterApproval(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"missing", "FileNotFound"}, {"replacement", "ImageTargetChanged"},
		{"symlink", "ImageTargetChanged"}, {"directory", "ImageTargetChanged"}, {"FIFO", "ImageTargetChanged"},
		{"bad format", "UnsupportedImageType"}, {"too large", "ImageTooLarge"},
		{"in-place update", ""}, {"hard link", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w, err := Open(t.TempDir(), filepath.Join(t.TempDir(), "auth"))
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(w.Root, "sample.png")
			data := []byte("\x89PNG\r\n\x1a\noriginal")
			if err := os.WriteFile(path, data, 0600); err != nil {
				t.Fatal(err)
			}
			var inspected bool
			w.InspectImages = func(_ context.Context, _ string, images []model.Image, _ int) (model.VisionResult, error) {
				inspected = true
				if len(images) != 1 || images[0].Base64 != base64.StdEncoding.EncodeToString(data) {
					t.Fatalf("unexpected snapshot: %v", images)
				}
				return model.VisionResult{Success: true, Content: "inspected"}, nil
			}
			ctx := context.Background()
			action, err := w.Prepare(ctx, model.Call{Name: "vision", Arguments: `{"paths":["sample.png"],"focus":"look"}`})
			if err != nil {
				t.Fatal(err)
			}
			switch tc.name {
			case "missing", "replacement", "symlink", "hard link", "directory", "FIFO":
				if err = os.Rename(path, path+".original"); err != nil {
					t.Fatal(err)
				}
				switch tc.name {
				case "replacement":
					err = os.WriteFile(path, data, 0600)
				case "FIFO":
					if runtime.GOOS == "windows" {
						t.Skip("Windows has no filesystem FIFO")
					}
					mkfifo, lookupErr := exec.LookPath("mkfifo")
					if lookupErr != nil {
						t.Skip("mkfifo unavailable")
					}
					err = exec.Command(mkfifo, path).Run()
				case "directory":
					err = os.Mkdir(path, 0700)
				case "symlink":
					err = os.Symlink(path+".original", path)
					if err != nil {
						t.Skipf("symlinks unavailable: %v", err)
					}
				case "hard link":
					err = os.Link(path+".original", path)
					if err != nil {
						t.Skipf("hard links unavailable: %v", err)
					}
				}
			case "bad format":
				err = os.WriteFile(path, []byte("plain text"), 0600)
			case "too large":
				err = os.Truncate(path, attachment.MaxImageBytes+1)
			case "in-place update":
				data = append(data, []byte(" updated")...)
				err = os.WriteFile(path, data, 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			_, err = action.Execute(ctx)
			if tc.code == "" {
				if err != nil || !inspected {
					t.Fatal(inspected, err)
				}
				return
			}
			if err == nil || inspected {
				t.Fatal(inspected, err)
			}
			var failure struct {
				Error struct {
					Type                string
					Tool                string `json:"tool_name"`
					Message, Suggestion string
					Details             map[string]string
				}
			}
			if json.Unmarshal([]byte(err.Error()), &failure) != nil || strings.Contains(err.Error(), path) ||
				failure.Error.Tool != "vision" || failure.Error.Type != "tool_execution_failed" ||
				failure.Error.Message != "Vision could not load an approved image path." ||
				failure.Error.Details["error"] != tc.code || !strings.Contains(failure.Error.Suggestion, "20 MiB") {
				t.Fatal(err)
			}
		})
	}
}

func TestVisionRevalidationDetectsMergedTargets(t *testing.T) {
	w, err := Open(t.TempDir(), filepath.Join(t.TempDir(), "auth"))
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(w.Root, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	w.InspectImages = func(context.Context, string, []model.Image, int) (model.VisionResult, error) {
		t.Fatal("provider received a merged pair")
		return model.VisionResult{}, nil
	}
	ctx := context.Background()
	action, err := w.Prepare(ctx, model.Call{Name: "vision", Arguments: `{"paths":["first","second"],"focus":"compare"}`})
	if err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(w.Root, "first")
	if err := os.Remove(first); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("second", first); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	if _, err := action.Execute(ctx); err == nil || err.Error() != "Vision paths must reference different files; two paths resolve to the same file." {
		t.Fatal(err)
	}
}
