package profile

import (
	"cmp"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

// HostMember identifies one saved root conversation in launch order.
type HostMember struct{ ID, Profile string }

type HostGroup struct {
	id      string
	written []HostMember
}

type hostRecord struct {
	id       string
	Version  int       `json:"version"`
	Updated  int64     `json:"updated_ms"`
	Sessions []string  `json:"sessions"`
	Profiles []*string `json:"profiles,omitempty"`
}

var hostID = regexp.MustCompile("^[a-zA-Z0-9_-]{1,128}$")

const maxHostRecord = 64 << 10

// Resolve ancestors of the configured storage directory (including /var on
// macOS), but do not follow a link in place of the hosts directory itself.
func hostDirectory(storage string) (string, error) {
	root, err := filepath.EvalSymlinks(storage)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "hosts")
	info, err := os.Lstat(dir)
	if err == nil && !info.IsDir() {
		return "", errors.New("invalid hosts directory")
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	return dir, nil
}

func hostRecords(dir string) ([]hostRecord, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var records []hostRecord
	for _, e := range entries {
		id, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !hostID.MatchString(id) || !e.Type().IsRegular() {
			continue
		}
		f, err := safepath.Open(filepath.Join(dir, e.Name()), false)
		if err != nil {
			continue
		}
		b, err := io.ReadAll(io.LimitReader(f, maxHostRecord+1))
		f.Close()
		var r hostRecord
		if err != nil || len(b) > maxHostRecord || json.Unmarshal(b, &r) != nil || r.Version != 1 || len(r.Sessions) == 0 || r.Profiles != nil && len(r.Profiles) != len(r.Sessions) {
			continue
		}
		if slices.ContainsFunc(r.Sessions, func(s string) bool { return !hostID.MatchString(s) }) || slices.ContainsFunc(r.Profiles, func(p *string) bool { return p != nil && !agentName.MatchString(*p) }) {
			continue
		}
		r.id = id
		records = append(records, r)
	}
	slices.SortFunc(records, func(a, b hostRecord) int {
		if n := cmp.Compare(b.Updated, a.Updated); n != 0 {
			return n
		}
		return cmp.Compare(b.id, a.id)
	})
	return records, nil
}

// RestoreHostGroup returns siblings in launch order, skipping sessions claimed
// by a newer group. Missing and invalid records do not prevent standalone resume.
func RestoreHostGroup(storage, id string) (HostGroup, []HostMember, error) {
	dir, err := hostDirectory(storage)
	if errors.Is(err, os.ErrNotExist) {
		return HostGroup{}, nil, nil
	}
	if err != nil {
		return HostGroup{}, nil, err
	}
	records, err := hostRecords(dir)
	if err != nil {
		return HostGroup{}, nil, err
	}
	seen := map[string]bool{id: true}
	for _, r := range records {
		if slices.Contains(r.Sessions, id) {
			var others []HostMember
			for i, s := range r.Sessions {
				if seen[s] {
					continue
				}
				seen[s] = true
				member := HostMember{ID: s}
				if len(r.Profiles) > 0 && r.Profiles[i] != nil {
					member.Profile = *r.Profiles[i]
				}
				others = append(others, member)
			}
			pruneHostRecords(dir, records, r.id)
			return HostGroup{id: r.id}, others, nil
		}
		for _, s := range r.Sessions {
			seen[s] = true
		}
	}
	pruneHostRecords(dir, records, "")
	return HostGroup{}, nil, nil
}

func pruneHostRecords(dir string, records []hostRecord, keep string) {
	remaining := 100
	if keep != "" {
		remaining--
	}
	for _, r := range records {
		if r.id == keep {
			continue
		}
		if remaining > 0 {
			remaining--
			continue
		}
		_ = os.Remove(filepath.Join(dir, r.id+".json"))
	}
}

// Save changes only this host's record. A named singleton retains its profile.
func (g *HostGroup) Save(storage string, members []HostMember) error {
	single := len(members) == 0 || len(members) == 1 && members[0].Profile == "main"
	if single && g.id == "" || slices.Equal(members, g.written) && !single {
		return nil
	}
	dir, err := hostDirectory(storage)
	if err != nil {
		return err
	}
	if single {
		err := os.Remove(filepath.Join(dir, g.id+".json"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		*g = HostGroup{}
		return nil
	}

	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	fresh := g.id == ""
	if fresh {
		var id [8]byte
		if _, err := rand.Read(id[:]); err != nil {
			return err
		}
		g.id = hex.EncodeToString(id[:])
	}
	record := hostRecord{Version: 1, Updated: time.Now().UnixMilli()}
	for _, member := range members {
		record.Sessions = append(record.Sessions, member.ID)
		record.Profiles = append(record.Profiles, &member.Profile)
	}
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(b)+1 > maxHostRecord {
		return errors.New("session group exceeds 64 KiB")
	}
	if err := replaceFile(filepath.Join(dir, g.id+".json"), append(b, '\n')); err != nil {
		return err
	}
	g.written = slices.Clone(members)
	if fresh {
		records, err := hostRecords(dir)
		if err != nil {
			return err
		}
		pruneHostRecords(dir, records, g.id)
		return filelock.SyncDir(dir)
	}
	return nil
}
