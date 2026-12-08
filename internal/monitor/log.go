package monitor

import (
	"errors"
	"os"
	"path/filepath"
)

const rotateBytes = 4 << 20

// LogDirectory names the directory owned by one saved conversation.
type LogDirectory struct{ root, session string }

func NewLogDirectory(storage, session string) LogDirectory {
	if storage == "" || !plainName(session) {
		return LogDirectory{}
	}
	// The profile itself may live under a system alias such as /var on macOS.
	// Resolve it before adding the monitor-owned components.
	if resolved, err := filepath.EvalSymlinks(storage); err == nil {
		storage = resolved
	}
	if abs, err := filepath.Abs(storage); err == nil {
		storage = abs
	}
	return LogDirectory{filepath.Join(storage, "monitors"), session}
}

func plainName(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (d LogDirectory) folder(create bool) (string, error) {
	path := filepath.Join(d.root, d.session)
	for _, dir := range []string{d.root, path} {
		if create {
			if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
				return "", err
			}
		}
		info, err := os.Lstat(dir)
		if err != nil {
			return "", err
		}
		if !info.IsDir() {
			return "", errors.New("monitor log directory is not a directory")
		}
	}
	return path, nil
}

func (d LogDirectory) Remove() error {
	if d.root == "" {
		return nil
	}
	if err := d.Save(nil); err != nil {
		return err
	}
	dir, err := d.folder(false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func (d LogDirectory) Output(id string) OutputLog {
	if d.root == "" || !plainName(id) {
		return OutputLog{}
	}
	return OutputLog{dir: d, name: id + ".log"}
}

// OutputLog holds the writer's file handle so subsequent polls cannot append
// to a different file placed at the same path.
type OutputLog struct {
	dir     LogDirectory
	name    string
	file    *os.File
	path    string
	written int64
}

func (l *OutputLog) Path() string { return l.path }

func (l *OutputLog) Append(delta string) error {
	if l.name == "" || delta == "" {
		return nil
	}
	if l.file == nil || l.written >= rotateBytes {
		dir, err := l.dir.folder(true)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, l.name)
		if l.written >= rotateBytes {
			if err := l.Close(); err != nil {
				return err
			}
			if err := os.Rename(path, path+".1"); err != nil {
				return err
			}
			l.written = 0
		}
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return err
		}
		l.path, l.file = path, f
	}
	n, err := l.file.WriteString(delta)
	l.written += int64(n)
	return err
}

func (l *OutputLog) Close() error {
	if l.file == nil {
		return nil
	}
	err := l.file.Close()
	l.file = nil
	return err
}
