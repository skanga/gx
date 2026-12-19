package terminal

import (
	"testing"

	"gx/internal/model"
	"gx/internal/provider"
)

func TestChildOptionChoice(t *testing.T) {
	current := model.TurnSelection{Model: "test", Effort: "high", Fast: true}
	caps := provider.Capabilities{Fast: true, Ultrafast: true, Efforts: []string{"low", "high"}}
	for _, test := range []struct {
		command, arg, effort, speed string
	}{
		{"/effort", "low", "low", "fast"},
		{"/effort", "default", "auto", "fast"},
		{"/fast", "", "high", "normal"},
		{"/ultrafast", "status", "high", "fast"},
		{"/ultrafast", "on", "high", "ultrafast"},
	} {
		got, notice, err := childOptionChoice(current, test.command, test.arg, caps)
		if err != nil || notice == "" || got.Model != current.Model || got.Effort != test.effort || got.Speed() != test.speed || got.Fast && got.Ultrafast {
			t.Errorf("%+v: %+v %q %v", test, got, notice, err)
		}
	}
	for _, command := range []string{"/fast", "/ultrafast", "/effort"} {
		got, _, err := childOptionChoice(current, command, "on", provider.Capabilities{})
		if err == nil || got != current {
			t.Errorf("unsupported %s changed selection: %+v %v", command, got, err)
		}
	}
}
