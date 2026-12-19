package terminal

import "gx/internal/profile"

func (t *Terminal) playSound(cue string) {
	if !t.raw {
		return
	}
	if cue == "attention" {
		if !t.sound.Attention {
			return
		}
		_ = t.writeControl("\a")
		playChime("success")
		return
	}
	if !t.sound.TurnEnd || (cue == "release" || cue == "toggle") && !t.sound.Max {
		return
	}
	if !playChime(cue) {
		_ = t.writeControl("\a")
	}
}

func (t *Terminal) setSound(level string) error {
	next := profile.SoundLevel(level)
	old := onOff(t.sound.TurnEnd)
	if t.sound.TurnEnd && t.sound.Max {
		old = "max"
	}
	apply := func() error {
		t.sound = next
		err := profile.SaveSound(t.Storage, next)
		t.print("sound: " + level + "\n")
		return err
	}
	// A custom pair can change even when the hook sees the same level label.
	return t.checkSetting("settings", "sound_level", old, level, "setting", t.sound != next, apply)
}
