package mcp

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

const expansionLimit = 1 << 20

type templateError struct{ error }

var invalidTemplate = errors.New("a ${...} in it isn't valid")
var invalidHeaders = errors.New(`its "headers" isn't valid`)

// A nil budget checks syntax for add without reading the environment.
// Each inventory shares a byte budget across its expanded server fields.
func expandTemplate(input, field string, remaining *int) (string, error) {
	var output strings.Builder
	write := func(text string) error {
		if remaining == nil {
			return nil
		}
		if len(text) > *remaining {
			return errors.New("environment_expansion_limit_exceeded")
		}
		*remaining -= len(text)
		output.WriteString(text)
		return nil
	}
	for {
		before, tail, found := strings.Cut(input, "${")
		escaped := found && strings.HasSuffix(before, "$")
		if escaped {
			before = before[:len(before)-1]
		}
		if err := write(before); err != nil {
			return "", err
		}
		if !found {
			return output.String(), nil
		}
		if escaped {
			if err := write("${"); err != nil {
				return "", err
			}
			input = tail
			continue
		}
		expression, rest, closed := strings.Cut(tail, "}")
		name, fallback, hasDefault := strings.Cut(expression, ":-")
		if !closed || !envName.MatchString(name) {
			return "", invalidTemplate
		}
		input = rest
		if remaining == nil {
			continue
		}
		value, ok := os.LookupEnv(name)
		if !ok {
			if !hasDefault {
				if len(name) > 128 {
					name = name[:125] + "..."
				}
				return "", fmt.Errorf("field %s requires environment variable '%s'; set it or use ${%s:-default}", field, name, name)
			}
			value = fallback
		}
		if err := write(value); err != nil {
			return "", err
		}
	}
}
