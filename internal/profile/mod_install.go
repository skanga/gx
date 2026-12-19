package profile

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

const modCopyLimit = 64 << 20

var errModTooLarge = errors.New("mod exceeds the 4096-file or 64 MiB limit")

// InstallMod previews the private copy that will become the live version.
// Changes to the source while the confirmation prompt is open cannot change it.
func InstallMod(ctx context.Context, storage, source string, confirm func(ModShow) error) (ModShow, error) {
	return publishMod(ctx, storage, source, nil, func(s ModShow, _ ModChanges) error { return confirm(s) })
}

func publishMod(ctx context.Context, storage, source string, old *installedVersion, confirm func(ModShow, ModChanges) error) (ModShow, error) {
	var preview ModShow
	if !ModsEnabled(storage) {
		return preview, errors.New("enable experimental.mods in settings.json to manage mods")
	}
	origin, remote, err := parseModSource(source)
	if err != nil {
		return preview, err
	}
	if remote {
		temp, err := os.MkdirTemp("", "gx-mod-fetch-")
		if err != nil {
			return preview, err
		}
		defer os.RemoveAll(temp)
		source = filepath.Join(temp, "mod")
		if err = fetchMod(ctx, source, &origin); err != nil {
			return preview, err
		}
		if old != nil && old.record.Commit != nil && *old.record.Commit == *origin.Commit {
			return preview, errModCurrent
		}
	}
	src, err := filepath.Abs(source)
	if err != nil {
		return preview, err
	}
	src, err = filepath.EvalSymlinks(src)
	if err != nil {
		return preview, fmt.Errorf("%s is not a folder", source)
	}
	f, err := safepath.Open(src, true)
	if err != nil {
		return preview, fmt.Errorf("%s is not a folder", src)
	}
	f.Close()
	if !remote {
		origin.Source = &src
	}
	if len(*origin.Source) > 1024 {
		return preview, errors.New("source path is too long")
	}
	// Check the manifest before creating the installation store.
	if _, err = installManifest(src); err != nil {
		return preview, err
	}
	root, err := filepath.Abs(filepath.Join(storage, "mods"))
	if err != nil {
		return preview, err
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return preview, err
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		return preview, err
	}
	store := filepath.Join(root, ".store")
	if rel, e := filepath.Rel(src, store); e == nil && (rel == "." || filepath.IsLocal(rel)) {
		return preview, errors.New("mod source contains its installation store")
	}
	for _, dir := range []string{store, filepath.Join(root, ".locks")} {
		if err = os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return preview, err
		}
		f, err := safepath.Open(dir, true)
		if err != nil {
			return preview, err
		}
		f.Close()
	}
	stage, err := os.MkdirTemp(store, ".install-")
	if err != nil {
		return preview, err
	}
	defer os.RemoveAll(stage)
	budget := modCopyBudget{ctx: ctx}
	if err = budget.copyDir(src, stage, 0); err != nil {
		return preview, err
	}
	m, err := installManifest(stage)
	if err != nil {
		return preview, err
	}
	if old != nil && m.Name != old.name {
		return preview, errors.New("mod.json names a different mod")
	}
	live := filepath.Join(root, m.Name)
	preview.ListedMod = ListedMod{Name: m.Name, Version: &m.Version, ModSource: origin}
	preview.Description = m.Description
	preview.scanAssets(stage)
	preview.Providers, preview.Error = modProviders(m.Providers, live)
	if preview.Error != nil {
		return preview, errors.New(*preview.Error)
	}
	preview.MCP = modServers(m.MCP)
	servers, err := modMembers(m.MCP)
	if err != nil || len(servers) != len(preview.MCP) {
		return preview, errors.New("mod.json contains an invalid MCP server")
	}
	record, err := json.Marshal(preview.ModSource)
	if err != nil {
		return preview, err
	}
	if err = os.WriteFile(filepath.Join(stage, ".fx-mod-source.json"), record, 0600); err != nil {
		return preview, err
	}
	var changes ModChanges
	if old != nil {
		changes = old.changes(stage, m, preview, live)
	}
	if old == nil || changes != (ModChanges{}) {
		if err = confirm(preview, changes); err != nil {
			return preview, err
		}
	}
	if err = ctx.Err(); err != nil {
		return preview, err
	}
	lock, err := filelock.Try(filepath.Join(root, ".locks", m.Name))
	if err != nil {
		return preview, err
	}
	published := false
	defer func() {
		lock.Close()
		if published && old == nil {
			collectModStore(root, m.Name)
		}
	}()
	if old != nil {
		live, err = old.currentLink(root)
		if err != nil {
			return preview, err
		}
	} else {
		for _, link := range []string{live, live + ".off"} {
			if _, err = os.Lstat(link); err == nil {
				return preview, fmt.Errorf("mod '%s' is already installed", m.Name)
			} else if !errors.Is(err, os.ErrNotExist) {
				return preview, err
			}
		}
	}
	var token [8]byte
	if _, err = rand.Read(token[:]); err != nil {
		return preview, err
	}
	folder := m.Name + "-" + hex.EncodeToString(token[:])
	version := filepath.Join(store, folder)
	if _, err = os.Lstat(version); !errors.Is(err, os.ErrNotExist) {
		return preview, errors.New("mod version path is in use")
	}
	if err = os.Rename(stage, version); err != nil {
		return preview, err
	}
	link := live
	if old != nil {
		link = filepath.Join(root, ".link-"+folder)
	}
	err = os.Symlink(filepath.Join(".store", folder), link)
	if err == nil && old != nil {
		err = replaceModLink(link, live)
		if err != nil {
			os.Remove(link)
		}
	}
	if err != nil {
		os.RemoveAll(version)
		return preview, err
	}
	published = true
	return preview, nil
}

type localModManifest struct {
	Name, Version, Description string
	Providers, MCP             json.RawMessage
}

func installManifest(dir string) (localModManifest, error) {
	var m localModManifest
	data, err := readModManifest(dir)
	if errors.Is(err, os.ErrNotExist) {
		return m, errors.New("mod.json is missing")
	}
	if err != nil {
		return m, fmt.Errorf("cannot read mod.json: %w", err)
	}
	if json.Unmarshal(data, &m) != nil || !modName.MatchString(m.Name) || !validModManifest(m.Name, data) {
		return m, errors.New("mod.json is invalid")
	}
	return m, nil
}

type modCopyBudget struct {
	ctx   context.Context
	files int
	bytes int64
}

func (b *modCopyBudget) copyDir(src, dst string, depth int) error {
	if depth >= 64 {
		return errModTooLarge
	}
	d, err := safepath.Open(src, true)
	if err != nil {
		return err
	}
	defer d.Close()
	for {
		entries, readErr := d.ReadDir(64)
		for _, e := range entries {
			if err = b.ctx.Err(); err != nil {
				return err
			}
			name := e.Name()
			if depth == 0 && name == ".git" {
				continue
			}
			if depth == 0 && name == ".fx-mod-source.json" {
				return errors.New("mod folder contains a reserved .fx-mod-source.json file")
			}
			source, dest := filepath.Join(src, name), filepath.Join(dst, name)
			switch {
			case e.Type()&os.ModeSymlink != 0:
				return errors.New("mod folder contains a symbolic link")
			case e.IsDir():
				if err = os.Mkdir(dest, 0700); err != nil {
					return err
				}
				if err = b.copyDir(source, dest, depth+1); err != nil {
					return err
				}
			case e.Type().IsRegular():
				if err = b.copyFile(source, dest); err != nil {
					return err
				}
			default:
				return errors.New("mod folder contains a special file")
			}
		}
		if errors.Is(readErr, io.EOF) {
			return nil
		}
		if readErr != nil {
			return readErr
		}
	}
}
func (b *modCopyBudget) copyFile(src, dst string) error {
	b.files++
	if b.files > 4096 {
		return errModTooLarge
	}
	f, err := safepath.Open(src, false)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	remaining := int64(modCopyLimit) - b.bytes
	if st.Size() > remaining {
		return errModTooLarge
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, st.Mode().Perm())
	if err != nil {
		return err
	}
	n, err := io.Copy(out, io.LimitReader(f, remaining+1))
	closeErr := out.Close()
	if err != nil {
		return err
	}
	b.bytes += n
	if n > remaining {
		return errModTooLarge
	}
	return closeErr
}
