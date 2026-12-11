package runner

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

var (
	errNoLogin      = errors.New("gx did not run this command: no Vercel login. Ask the person to run `vercel login` or set VERCEL_TOKEN.")
	errExpiredLogin = errors.New("gx did not run this command: the Vercel login has expired or was rejected. Ask the person to run `vercel whoami` to refresh it, or run `vercel login`.")
)

func checkToken(token string) error {
	if len(token) == 0 || len(token) > 4096 {
		return errNoLogin
	}
	for i := 0; i < len(token); i++ {
		if token[i] < 0x21 || token[i] > 0x7e {
			return errNoLogin
		}
	}
	return nil
}

type vercelLogin struct {
	token string
	dir   string
}

func (vercelLogin) Format(s fmt.State, verb rune) { io.WriteString(s, "Vercel login (redacted)") }

func loadVercelLogin(now time.Time) (vercelLogin, error) {
	if token := os.Getenv("VERCEL_TOKEN"); token != "" {
		if err := checkToken(token); err != nil {
			return vercelLogin{}, err
		}
		return vercelLogin{token: token}, nil
	}
	home := os.Getenv("HOME")
	var dirs []string
	if runtime.GOOS == "darwin" && home != "" {
		dirs = append(dirs, filepath.Join(home, "Library", "Application Support"))
	}
	if xdg := os.Getenv("XDG_DATA_HOME"); xdg != "" {
		dirs = append(dirs, xdg)
	}
	if home != "" {
		dirs = append(dirs, filepath.Join(home, ".local", "share"))
	}
	for _, dir := range dirs {
		if !filepath.IsAbs(dir) {
			return vercelLogin{}, errNoLogin
		}
		path, err := filepath.EvalSymlinks(filepath.Join(dir, "com.vercel.cli", "auth.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return vercelLogin{}, errNoLogin
		}
		f, err := safepath.Open(path, false)
		if err != nil {
			return vercelLogin{}, errNoLogin
		}
		defer f.Close()
		login, err := readLoginFile(f, now)
		if err == nil {
			login.dir = filepath.Join(dir, "com.vercel.cli")
		}
		return login, err
	}
	return vercelLogin{}, errNoLogin
}

func readLoginFile(r io.Reader, now time.Time) (vercelLogin, error) {
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(r, limit+1))
	if err != nil || len(data) > limit || !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 10000) {
		return vercelLogin{}, errNoLogin
	}
	var fields map[string]json.RawMessage
	var token string
	if json.Unmarshal(data, &fields) != nil || json.Unmarshal(fields["token"], &token) != nil || checkToken(token) != nil {
		return vercelLogin{}, errNoLogin
	}
	if expiry := fields["expiresAt"]; expiry != nil && string(expiry) != "null" {
		var seconds int64
		if json.Unmarshal(expiry, &seconds) != nil {
			return vercelLogin{}, errNoLogin
		}
		if seconds <= now.Add(time.Minute).Unix() {
			return vercelLogin{}, errExpiredLogin
		}
	}
	return vercelLogin{token: token}, nil
}
