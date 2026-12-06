package syntax

import (
	"embed"
	"io/fs"
)

//go:embed themes/*.json
var shippedThemes embed.FS

// ShippedPalette loads the requested fx palette for the terminal background.
func ShippedPalette(name string, light, truecolor bool) (Palette, bool) {
	variant := "-dark.json"
	if light {
		variant = "-light.json"
	}
	file := "themes/" + name + variant
	if !fs.ValidPath(file) {
		return Palette{}, false
	}
	data, err := shippedThemes.ReadFile(file)
	if err != nil {
		return Palette{}, false
	}
	return NativePalette(data, truecolor)
}
