// Package schemas contains the editor schemas emitted by gx config schema.
package schemas

import (
	_ "embed"
	"io"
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
