package capture

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"gx/internal/safepath"
)

const conversionScratch = "conversion.tmp"

// Stage the screened bytes with Git's content conversion rules. The private
// index needs the old blob IDs because automatic line-ending conversion
// preserves existing CRLF text in the index. Source objects are read-only.
type conversionIndex struct {
	ctx                                             context.Context
	skippedAttributes                               bool
	attributesFile, format, store                   string
	dir, work, gitDir, sourceObjects, autocrlf, eol string
	seed, paths                                     bytes.Buffer
	modes                                           map[string]string
	filterEnv                                       []string
}

func newConversionIndex(ctx context.Context, base, format string, r repository) (*conversionIndex, error) {
	parent := filepath.Join(base, conversionScratch)
	if err := os.Mkdir(parent, 0700); err != nil {
		return nil, err
	}
	// A new name keeps a git process orphaned by SIGKILL from writing to a
	// later capture's index if it finishes after the store lock is released.
	dir, err := os.MkdirTemp(parent, "stage-")
	if err != nil {
		return nil, err
	}
	x := &conversionIndex{
		attributesFile: r.attributesFile, format: format, store: filepath.Join(base, "store.git"), ctx: ctx, dir: dir, work: filepath.Join(dir, "work"), gitDir: filepath.Join(dir, "git"),
		sourceObjects: filepath.Join(r.commonDir, "objects"),
		autocrlf:      r.autocrlf, eol: r.eol, modes: make(map[string]string),
	}
	if err := os.Mkdir(x.work, 0700); err != nil {
		return nil, err
	}
	for _, name := range r.ignoredAttributes {
		f, err := safepath.Open(filepath.Join(r.workTree, filepath.FromSlash(name)), false)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(f, maxUntrackedBytes+1))
		if err = errors.Join(err, f.Close()); err != nil {
			return nil, err
		}
		if len(data) > maxUntrackedBytes || bytes.Contains(data[:min(len(data), 4096)], []byte("PRIVATE KEY-----")) {
			x.skippedAttributes = true
			continue
		}
		if err := x.writeFile(name, bytes.NewReader(data), int64(len(data))); err != nil {
			return nil, err
		}
	}
	return x, nil
}

func (x *conversionIndex) seedEntry(c candidate) {
	if c.tracked {
		fmt.Fprintf(&x.seed, "%s %s\t%s%c", c.mode, c.object, c.path, 0)
	}
}

func (x *conversionIndex) put(c candidate, mode string, src io.Reader, size int64) error {
	// localGitPath has already checked this name. The scratch tree contains
	// regular files only, even when the source checkout emulates symlinks.
	if err := x.writeFile(c.path, src, size); err != nil {
		return err
	}
	x.seedEntry(c)
	x.paths.WriteString(c.path)
	x.paths.WriteByte(0)
	x.modes[c.path] = mode
	return nil
}

func (x *conversionIndex) writeFile(name string, src io.Reader, size int64) error {
	path := filepath.Join(x.work, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	for size > 0 {
		if err = x.ctx.Err(); err != nil {
			break
		}
		var copied int64
		copied, err = io.CopyN(f, src, min(size, 1<<20))
		if err != nil {
			break
		}
		size -= copied
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return nil
}

// Git consults a directory's .gitattributes even if the file is ignored.
// Supply those rules to the private worktree without adding them to its index.
func (r *repository) readIgnoredAttributes(ctx context.Context, entries map[string]candidate, paths []string) (bool, error) {
	seen := make(map[string]bool)
	complete := true
	for _, name := range paths {
		if err := ctx.Err(); err != nil {
			return false, err
		}
		for dir := path.Dir(name); !seen[dir]; dir = path.Dir(dir) {
			seen[dir] = true
			attr := path.Join(dir, ".gitattributes")
			if _, listed := entries[attr]; listed {
				continue
			}
			local := filepath.Join(r.workTree, filepath.FromSlash(attr))
			info, err := os.Lstat(local)
			if os.IsNotExist(err) {
				continue
			}
			if err != nil {
				return false, err
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if info.Size() > maxUntrackedBytes {
				complete = false
				continue
			}
			r.ignoredAttributes = append(r.ignoredAttributes, attr)
		}
	}
	return complete, nil
}

func (x *conversionIndex) command(ctx context.Context, args ...string) *exec.Cmd {
	flags := []string{
		"--git-dir=" + x.gitDir, "--work-tree=" + x.work,
		"-c", "core.attributesFile=" + x.attributesFile, "-c", "core.autocrlf=" + x.autocrlf, "-c", "core.eol=" + x.eol,
		"-c", "core.fileMode=false", "-c", "core.safecrlf=false", "-c", "gc.auto=0",
	}
	cmd := gitCmd(ctx, x.work, append(flags, args...)...)
	if len(x.filterEnv) > 0 && args[0] == "add" {
		flags = append([]string{"--no-pager", "--no-optional-locks", "-c", "core.hooksPath=" + os.DevNull, "-c", "core.fsmonitor=false"}, flags...)
		cmd = filterGit(ctx, x.work, append(flags, args...)...)
		cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
		cmd.Env = append(cmd.Env, x.filterEnv...)
	}
	cmd.Env = append(cmd.Env,
		"GIT_INDEX_FILE="+filepath.Join(x.dir, "index"),
		"GIT_ALTERNATE_OBJECT_DIRECTORIES="+quotedPath(x.sourceObjects),
		"GIT_ATTR_NOSYSTEM=1", "GIT_LITERAL_PATHSPECS=1",
	)
	return cmd
}

func (x *conversionIndex) finish(ctx context.Context, w *bufio.Writer) error {
	if len(x.modes) == 0 {
		return nil
	}
	if _, err := git(ctx, x.dir, "init", "--quiet", "--bare", "--template=", "--object-format="+x.format, x.gitDir); err != nil {
		return err
	}
	filters, err := trustedFilters(ctx, x.store)
	if err != nil {
		return err
	}
	x.filterEnv = filters
	if x.seed.Len() > 0 {
		cmd := x.command(ctx, "update-index", "-z", "--index-info")
		cmd.Stdin = &x.seed
		if err := cmd.Run(); err != nil {
			return err
		}
	}
	add := x.command(ctx, "add", "--force", "--pathspec-from-file=-", "--pathspec-file-nul")
	add.Stdin = &x.paths
	if err := add.Run(); err != nil {
		return err
	}
	list := x.command(ctx, "ls-files", "--stage", "-z")
	var index gitOutput
	list.Stdout = &index
	if err := list.Run(); err != nil {
		return err
	}
	var ids bytes.Buffer
	var paths []string
	for _, line := range bytes.Split(index.data.Bytes(), []byte{0}) {
		if len(line) == 0 {
			continue
		}
		meta, path, ok := bytes.Cut(line, []byte{'\t'})
		fields := strings.Fields(string(meta))
		if !ok || len(fields) != 3 {
			return errors.New("invalid conversion index")
		}
		if _, ok := x.modes[string(path)]; !ok {
			continue
		}
		paths = append(paths, string(path))
		fmt.Fprintln(&ids, fields[1])
	}
	if len(paths) != len(x.modes) {
		return errors.New("missing converted file")
	}
	cmd := x.command(ctx, "cat-file", "--batch")
	cmd.Stdin = &ids
	out, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Copy only the resulting blobs, including ones Git found in the source
	// object directory. The capture stays readable if that repository is pruned.
	r := bufio.NewReader(out)
	for _, path := range paths {
		if err = writeConvertedBlob(r, w, x.modes[path], path); err != nil {
			break
		}
	}
	out.Close()
	return errors.Join(err, cmd.Wait())
}

func writeConvertedBlob(r *bufio.Reader, w *bufio.Writer, mode, path string) error {
	header, err := r.ReadString('\n')
	if err != nil {
		return err
	}
	fields := strings.Fields(header)
	if len(fields) != 3 || fields[1] != "blob" {
		return errors.New("invalid converted blob")
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size < 0 {
		return errors.New("invalid converted blob size")
	}
	fmt.Fprintf(w, "M %s inline %s\ndata %d\n", mode, quotedPath(path), size)
	if _, err := io.CopyN(w, r, size); err != nil {
		return err
	}
	b, err := r.ReadByte()
	if err != nil || b != '\n' {
		return errors.New("incomplete converted blob")
	}
	return w.WriteByte('\n')
}

// Resolve Git's optional per-user attributes file before staging. Relative
// config paths refer to the real worktree, not the temporary staging tree.
func globalAttributes(ctx context.Context, root string, configured *string) (string, error) {
	var name string
	if configured != nil {
		data, err := git(ctx, root, "-c", "gx.attributesfile="+*configured, "config", "--null", "--type=path", "--get", "gx.attributesfile")
		if err != nil {
			return "", err
		}
		name = strings.TrimSuffix(string(data), "\x00")
	} else {
		dir := os.Getenv("XDG_CONFIG_HOME")
		if dir == "" {
			home, err := os.UserHomeDir()
			if err != nil {
				return os.DevNull, nil
			}
			dir = filepath.Join(home, ".config")
		}
		name = filepath.Join(dir, "git", "attributes")
	}
	if name == "" || name == os.DevNull {
		return os.DevNull, nil
	}
	if !filepath.IsAbs(name) {
		name = filepath.Join(root, name)
	}
	info, err := os.Stat(name)
	if errors.Is(err, os.ErrNotExist) {
		return os.DevNull, nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("invalid global Git attributes file")
	}
	return name, nil
}

func (r *repository) conversionSettings(ctx context.Context, entries map[string]candidate, paths []string) (convert, comparable bool, err error) {
	r.autocrlf, r.eol = "false", "native"
	comparable = true
	var configuredAttrs *string
	raw, err := scopedConfig(ctx, r.workTree, `^(filter\.|core\.(autocrlf|attributesfile|eol|safecrlf)$)`)
	if err != nil {
		return false, false, err
	}
	fields := bytes.Split(raw, []byte{0})
	for i := 0; i+1 < len(fields); i += 2 {
		scope := string(fields[i])
		key, v, hasValue := strings.Cut(string(fields[i+1]), "\n")
		value := strings.ToLower(v)
		switch key {
		case "core.autocrlf":
			switch {
			case !hasValue || value == "on" || value == "yes" || value == "true" || value == "1":
				r.autocrlf = "true"
			case value == "input":
				r.autocrlf = "input"
			default:
				r.autocrlf = "false"
			}
		case "core.eol":
			if value == "lf" || value == "crlf" || value == "native" {
				r.eol = value
			}
		case "core.attributesfile":
			if scope == "global" || scope == "system" {
				configuredAttrs = &v
			} else {
				comparable = false
			}
		default:
			if scope != "global" && scope != "system" && strings.HasPrefix(key, "filter.") {
				comparable = false
			}
		}
	}
	r.attributesFile, err = globalAttributes(ctx, r.workTree, configuredAttrs)
	if err != nil {
		return false, false, err
	}
	hasAttributes := r.attributesFile != os.DevNull
	for _, c := range entries {
		if filepath.Base(c.path) == ".gitattributes" {
			hasAttributes = true
			break
		}
	}
	complete, err := r.readIgnoredAttributes(ctx, entries, paths)
	if err != nil {
		return false, false, err
	}
	comparable = comparable && complete
	hasAttributes = hasAttributes || len(r.ignoredAttributes) > 0
	r.lineEndingsOnly = !hasAttributes && r.autocrlf != "false"
	convert = hasAttributes || r.lineEndingsOnly
	for _, dir := range []string{r.gitDir, r.commonDir} {
		if _, err := os.Stat(filepath.Join(dir, "info", "attributes")); !errors.Is(err, os.ErrNotExist) {
			comparable = false
		}
	}
	return convert, comparable, nil
}
