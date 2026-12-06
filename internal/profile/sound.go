package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"strings"
)

type Sound struct {
	TurnEnd   bool `json:"turn_end"`
	Attention bool `json:"attention_required"`
	Max       bool `json:"max"`
}

func DefaultSound() Sound {
	return Sound{TurnEnd: runtime.GOOS == "darwin", Attention: runtime.GOOS == "darwin"}
}

func SoundLevel(level string) Sound {
	return Sound{TurnEnd: level != "off", Attention: level != "off", Max: level == "max"}
}

func (s Sound) Level() string {
	if s.TurnEnd != s.Attention {
		return "custom"
	}
	if !s.TurnEnd {
		return "off"
	}
	if s.Max {
		return "max"
	}
	return "on"
}

func soundFields(raw json.RawMessage) (map[string]bool, error) {
	if len(raw) == 0 || raw[0] != '{' {
		return nil, nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		return nil, err
	}
	fields := map[string]bool{}
	for _, key := range []string{"turn_end", "attention_required", "max"} {
		if v, ok := obj[key]; ok {
			switch string(v) {
			case "true":
				fields[key] = true
			case "false":
				fields[key] = false
			default:
				return nil, fmt.Errorf("sound.%s must be a boolean", key)
			}
		}
	}
	return fields, nil
}

func SoundPreferences(storage, repo string) (Sound, error) {
	level := DefaultSound()
	layers, err := readSettingsLayers(storage, repo)
	if err != nil {
		return level, err
	}
	for _, layer := range layers {
		fields, err := soundFields(layer.Sound)
		if err != nil {
			return level, err
		}
		if v, ok := fields["turn_end"]; ok {
			level.TurnEnd = v
		}
		if v, ok := fields["attention_required"]; ok {
			level.Attention = v
		}
		if v, ok := fields["max"]; ok {
			level.Max = v
		}
	}
	if env, ok := SoundEnvironment(); ok {
		level = env
	}
	return level, nil
}

func SoundEnvironment() (Sound, bool) {
	switch strings.ToLower(strings.TrimSpace(os.Getenv("GX_SOUND"))) {
	case "":
		return Sound{}, false
	case "max":
		return SoundLevel("max"), true
	case "off", "0", "false":
		return SoundLevel("off"), true
	default:
		return SoundLevel("on"), true
	}
}

func (s Sound) Fields() map[string]bool {
	return map[string]bool{"turn_end": s.TurnEnd, "attention_required": s.Attention, "max": s.Max}
}

func SetSoundField(storage, field string, value *bool) (bool, error) {
	if _, ok := (Sound{}).Fields()[field]; !ok {
		return false, fmt.Errorf("unknown sound setting %q", field)
	}
	return editSettings(storage, nil, value != nil, func(doc map[string]any) (bool, error) {
		raw, exists := doc["sound"]
		group, ok := raw.(map[string]any)
		if exists && !ok {
			return false, fmt.Errorf("sound must be an object")
		}
		if value == nil {
			if _, ok := group[field]; !ok {
				return false, nil
			}
			delete(group, field)
			if len(group) == 0 {
				delete(doc, "sound")
			}
			return true, nil
		}
		if group == nil {
			group = map[string]any{}
			doc["sound"] = group
		}
		changed := group[field] != *value
		group[field] = *value
		return changed, nil
	})
}

func SaveSound(storage string, level Sound) error {
	_, err := editSettings(storage, []string{"sound"}, true, func(node map[string]any) (bool, error) {
		changed := node["turn_end"] != level.TurnEnd || node["attention_required"] != level.Attention || node["max"] != level.Max
		node["turn_end"], node["attention_required"], node["max"] = level.TurnEnd, level.Attention, level.Max
		return changed, nil
	})
	return err
}
