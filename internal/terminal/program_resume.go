package terminal

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gx/internal/session"
)

// TakeProgramResume removes the terminal's token before any gx child can
// inherit it, including processes started by non-interactive commands.
func TakeProgramResume() *ProgramResume {
	token := os.Getenv("OSC7577_TOKEN")
	os.Unsetenv("OSC7577_TOKEN")
	if len(token) < 22 || len(token) > 64 || strings.Trim(token, "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789_-") != "" {
		return nil
	}
	executable := os.Args[0]
	if executable == "" || len(executable) > 255 || executable[0] == '-' || strings.ContainsRune(executable, '/') || !resumeText(executable) {
		var err error
		executable, err = os.Executable()
		if err != nil {
			executable = "gx"
		}
	}
	return &ProgramResume{token: token, executable: executable}
}

// ProgramResume keeps the last record published to an interactive terminal.
type ProgramResume struct {
	token, executable, lastID string
	reported, namesFolder     bool
}

func resumeText(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (r *ProgramResume) frame(body string) string {
	tag := sha256.Sum256([]byte(body + ":" + r.token))
	seq := fmt.Sprintf("\x1b]7577;%s:mac=%x\x1b\\", body, tag)
	if len(seq) > 2048 {
		return ""
	}
	return seq
}

func (r *ProgramResume) clear(header string) string {
	if !r.reported {
		return ""
	}
	r.reported = false
	return r.frame(header + ":clear=1")
}

func resumeHeader() string {
	return fmt.Sprintf("pid=%d:time=%d", os.Getpid(), time.Now().Unix())
}

func (r *ProgramResume) update(id, folder, cwd string) string {
	if id == "" || id == r.lastID {
		return ""
	}
	r.lastID = id
	header := resumeHeader()
	if strings.HasPrefix(cwd, "/") && resumeText(cwd) && resumeText(r.executable) {
		encode := base64.StdEncoding.EncodeToString
		argv := header + ":argv=" + encode([]byte(r.executable)) + "," + encode([]byte("--resume")) + ","
		workingDir := ":cwd=" + encode([]byte(cwd))
		for _, value := range []string{folder, id} {
			if value == "" || !resumeText(value) {
				continue
			}
			frame := r.frame(argv + encode([]byte(value)) + workingDir)
			if frame != "" {
				r.reported = true
				r.namesFolder = value == folder
				return frame
			}
		}
	}
	return r.clear(header)
}

func (t *Terminal) reportResume() string {
	id := t.Agent.Session.ID()
	if id == t.ProgramResume.lastID {
		return ""
	}
	folder := session.ResumeFolder(t.Storage, id)
	if frame := t.ProgramResume.update(id, folder, t.launchDirectory()); frame != "" {
		if t.writeControl(frame) == nil && t.ProgramResume.reported && t.ProgramResume.namesFolder {
			return folder
		}
	}
	return ""
}
