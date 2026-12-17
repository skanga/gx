package profile

import (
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

func SoundPreferences(storage, repo string) (Sound, error) {
	level := DefaultSound()
	layers, err := SettingsLayers(storage, repo)
	if err != nil {
		return level, err
	}
	for _, layer := range layers {
		fields := layer.Sound
		if v, ok := fields["turn_end"]; ok {
			level.TurnEnd = string(v) == "true"
		}
		if v, ok := fields["attention_required"]; ok {
			level.Attention = string(v) == "true"
		}
		if v, ok := fields["max"]; ok {
			level.Max = string(v) == "true"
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
	return setNestedBool(storage, "sound", field, value)
}

func SaveSound(storage string, level Sound) error {
	_, err := editSettings(storage, []string{"sound"}, true, func(node map[string]any) (bool, error) {
		changed := node["turn_end"] != level.TurnEnd || node["attention_required"] != level.Attention || node["max"] != level.Max
		node["turn_end"], node["attention_required"], node["max"] = level.TurnEnd, level.Attention, level.Max
		return changed, nil
	})
	return err
}
