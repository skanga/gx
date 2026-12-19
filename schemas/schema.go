// Package schemas contains the editor schemas emitted by gx config schema.
package schemas

import (
	_ "embed"
	"encoding/json"
	"io"
	"maps"
	"slices"
)

//go:embed settings.json
var settings string

//go:embed gx.json
var project string

func Write(out io.Writer, projectFile bool) error {
	doc := settings
	if projectFile {
		doc = project
	}
	_, err := io.WriteString(out, doc)
	return err
}

// PropertyNames returns the keys in the selected schema object. An empty
// definition selects the document root.
func PropertyNames(projectFile bool, definition string) []string {
	doc := settings
	if projectFile {
		doc = project
	}
	type object struct {
		Properties    map[string]json.RawMessage
		PropertyNames struct{ Enum []string }
	}
	var schema struct {
		object
		Defs map[string]object `json:"$defs"`
	}
	if err := json.Unmarshal([]byte(doc), &schema); err != nil {
		panic(err)
	}
	props := schema.Properties
	if definition != "" {
		obj := schema.Defs[definition]
		if len(obj.PropertyNames.Enum) > 0 {
			return obj.PropertyNames.Enum
		}
		props = obj.Properties
	}
	return slices.Sorted(maps.Keys(props))
}
