package terminal

import (
	"embed"
	"os"
	"os/exec"
)

//go:embed chimes/*.caf
var chimes embed.FS

func playChime(cue string) bool {
	data, err := chimes.ReadFile("chimes/" + cue + ".caf")
	if err != nil {
		return false
	}
	file, err := os.CreateTemp("", "gx-chime-*.caf")
	if err != nil {
		return false
	}
	path := file.Name()
	_, writeErr := file.Write(data)
	if err := file.Close(); err != nil || writeErr != nil {
		os.Remove(path)
		return false
	}
	player := exec.Command("/usr/bin/afplay", path)
	if err := player.Start(); err != nil {
		os.Remove(path)
		return false
	}
	go func() { _ = player.Wait(); _ = os.Remove(path) }()
	return true
}
