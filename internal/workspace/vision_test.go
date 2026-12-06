package workspace

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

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
		{`{"focus":"look","paths":["` + strings.Repeat("x", visionPathLimit()+1) + `"]}`, "InvalidImagePath"},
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
