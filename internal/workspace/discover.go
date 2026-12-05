package workspace

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const outputLimit = 64 << 10

func (a *Action) discover(ctx context.Context) (string, error) {
	var out strings.Builder
	full := errors.New("result limit reached")
	line := func(s string) error {
		if out.Len()+len(s)+1 > outputLimit {
			return full
		}
		out.WriteString(s)
		out.WriteByte('\n')
		return nil
	}
	credential, err := a.workspace.credential()
	if err != nil {
		return "", err
	}
	err = filepath.WalkDir(a.Target, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.Type()&os.ModeSymlink != 0 {
			info, err = os.Stat(path)
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if credential.matches(path, info) {
			return nil
		}
		name, _ := a.workspace.relative(path)
		if a.Call.Name == "list_files" {
			return line(name)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()
		opened, err := f.Stat()
		if err != nil {
			return err
		}
		if credential.matches(path, opened) {
			return nil
		}
		scan := bufio.NewScanner(f)
		scan.Buffer(make([]byte, 4096), maxFileBytes)
		for n := 1; scan.Scan(); n++ {
			if err := ctx.Err(); err != nil {
				return err
			}
			s := scan.Text()
			if strings.IndexByte(s, 0) >= 0 || !utf8.ValidString(s) {
				return nil
			}
			if strings.Contains(s, a.args["query"]) {
				if err := line(fmt.Sprintf("%s:%d: %s", name, n, s)); err != nil {
					return err
				}
			}
		}
		return scan.Err()
	})
	if errors.Is(err, full) {
		out.WriteString("[results truncated]\n")
		err = nil
	}
	return out.String(), err
}
