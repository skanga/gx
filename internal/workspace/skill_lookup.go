package workspace

import (
	"errors"
	"fmt"
	"strings"

	"gx/internal/model"
)

// A lookup failure keeps the recovery instruction intact when the name or
// location is too large to fit in the model's tool-result budget.
func skillLookupError(name, location string, mismatch bool, limit uint64) error {
	const prefix = "Skill \""
	suffix := "\" not found. Refresh available skills and retry with an advertised name."
	fallback := "Skill not found. Refresh available skills and retry with an advertised name."
	middle := ""
	if location != "" {
		middle = "\" was not found at advertised location \""
		suffix = "\". Refresh available skills and retry with an advertised name and location."
		fallback = "Skill was not found at the advertised location. Refresh available skills and retry with an advertised name and location."
		if mismatch {
			middle = "\" does not match the skill advertised at location \""
			suffix = "\". Refresh available skills and retry with the advertised name and location."
			fallback = "Skill name and location do not match one advertised skill. Refresh available skills and retry with the advertised name and location."
		}
	}
	fixed := uint64(len(prefix) + len(middle) + len(suffix))
	reserve := uint64(3)
	if location != "" {
		reserve = 6
	}
	if fixed+reserve >= limit {
		return errors.New(fallback[:min(limit, uint64(len(fallback)))])
	}
	name = model.ContextScalar(name)
	if location == "" {
		room := limit - fixed
		if uint64(len(name)) > room {
			name = clipSkillField(name, room-3)
		}
		return errors.New(prefix + name + suffix)
	}
	available := limit - fixed - reserve
	first := min(uint64(len(name)), available, 256)
	return errors.New(prefix + clipSkillField(name, first) + middle + clipSkillField(model.ContextScalar(location), available-first) + suffix)
}

func clipSkillField(encoded string, budget uint64) string {
	if uint64(len(encoded)) <= budget {
		return encoded
	}
	cut := menuPrefix(encoded, int(budget))
	if i := strings.LastIndexByte(cut, '&'); i >= 0 && !strings.Contains(cut[i:], ";") {
		cut = cut[:i]
	}
	return cut + "..."
}

func ambiguousSkillError(name string, matches []Skill, limit uint64) error {
	var out strings.Builder
	fmt.Fprintf(&out, "Skill \"%s\" is ambiguous. Retry with the name and one advertised location: ", model.ContextScalar(name))
	suffix := ""
	shown := 0
	for i, s := range matches {
		remaining := len(matches) - i - 1
		nextSuffix := "."
		if remaining > 0 {
			plural := "s"
			if remaining == 1 {
				plural = ""
			}
			nextSuffix = fmt.Sprintf("; %d additional advertised location%s omitted by the %d-byte tool-result limit. Refresh available skills and retry with an advertised name and location.", remaining, plural, limit)
		}
		choice := "\"" + model.ContextScalar(s.modelLocation()) + "\""
		if i > 0 {
			choice = ", " + choice
		}
		if uint64(out.Len()+len(choice)+len(nextSuffix)) > limit {
			break
		}
		shown++
		out.WriteString(choice)
		suffix = nextSuffix
	}
	if shown == 0 {
		fallback := fmt.Sprintf("Requested skill name is ambiguous; all %d advertised locations were omitted by the %d-byte tool-result limit. Refresh available skills and retry with an advertised name and location.", len(matches), limit)
		return errors.New(fallback[:min(limit, uint64(len(fallback)))])
	}
	return errors.New(out.String() + suffix)
}
