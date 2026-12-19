package runner

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

var sandboxUser = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// Vercel runs Linux. Keep Unix paths intact and give Windows volumes a
// stable absolute location shared by setup, upload, exec, and download.
func sandboxPath(local string) string {
	volume := filepath.VolumeName(local)
	if volume == "" {
		return filepath.ToSlash(local)
	}
	prefix := hex.EncodeToString([]byte(strings.ToLower(volume)))
	return path.Join("/gx/volumes", prefix, filepath.ToSlash(local[len(volume):]))
}

// withWorkspace verifies the remote generation while holding the same repository
// lock that protects the subsequent upload and local manifest commit.
func (s persistentSandbox) withWorkspace(ctx context.Context, root string, report *syncReport, push func(sandboxSession, string) error) (sandboxSession, error) {
	if !filepath.IsAbs(root) {
		return sandboxSession{}, errors.New("workspace root must be absolute")
	}
	var prepared sandboxSession
	_, err := s.withSession(ctx, report, func(session sandboxSession, created bool) error {
		root := sandboxPath(root)
		repaired, recovered := false, false
		for {
			sizeNote, err := s.applySize(ctx, &session)
			if err == nil {
				var gen string
				gen, err = s.prepareWorkspace(ctx, session, root, created, report)
				if err == nil {
					report.SizeNote, report.Recovered = sizeNote, recovered
					err = push(session, gen)
				}
			}
			if err == nil {
				prepared = session
				return nil
			}
			if errors.Is(err, errUploadFolderMissing) && !repaired {
				repaired = true
				created = true // Recreate the folder and invalidate the old file baseline.
				continue
			}
			if !isSandboxStatus(err, 404) && !isSandboxStatus(err, 410) {
				return err
			}
			// A session can disappear between setup and the last upload. Expire
			// its record even when this run already used its one recovery.
			expired := int64(0)
			session.Expires = &expired
			if saveErr := s.saveSession(session); saveErr != nil {
				return saveErr
			}
			if recovered {
				return err
			}
			recovered = true
			session, created, err = s.establish(ctx, time.Now())
			if err != nil {
				return err
			}
		}
	})
	return prepared, err
}

func (s persistentSandbox) prepareWorkspace(ctx context.Context, session sandboxSession, root string, created bool, report *syncReport) (string, error) {
	if created {
		if err := s.ensureRoot(ctx, session, root); err != nil {
			return "", err
		}
		if _, err := s.startGeneration(ctx, session, root, report); err != nil {
			return "", err
		}
	}
	marker, code, err := s.setupCommand(ctx, session, "cat", []string{path.Join(root, ".git/fx-generation")}, false)
	if err != nil {
		return "", err
	}
	marker = strings.Trim(marker, " \r\n\t")
	gen, err := s.manifestGeneration(report)
	if err != nil {
		return "", err
	}
	if code == 0 && marker != "" && marker == gen {
		return marker, nil
	}
	gen, err = s.startGeneration(ctx, session, root, report)
	if errors.Is(err, errWriteMarker) && !created {
		// A previous first use may have been interrupted before mkdir.
		if err := s.ensureRoot(ctx, session, root); err != nil {
			return "", err
		}
		return s.startGeneration(ctx, session, root, report)
	}
	return gen, err
}

func (s persistentSandbox) ensureRoot(ctx context.Context, session sandboxSession, root string) error {
	user, code, err := s.setupCommand(ctx, session, "id", []string{"-un"}, false)
	if err != nil {
		return err
	}
	if code != 0 {
		return errors.New("id -un failed")
	}
	user = strings.Trim(user, " \r\n\t")
	if !sandboxUser.MatchString(user) {
		return errors.New("the user name is not valid")
	}
	_, code, err = s.setupCommand(ctx, session, "bash", []string{"-c", `mkdir -p -- "$1" && chown -- "$2" "$1"`, "gx", root, user}, true)
	if err != nil {
		return err
	}
	if code != 0 {
		return errors.New("the sandbox folder could not be set up")
	}
	return nil
}

var errWriteMarker = errors.New("the marker could not be written")

func (s persistentSandbox) startGeneration(ctx context.Context, session sandboxSession, root string, report *syncReport) (string, error) {
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return "", err
	}
	gen := hex.EncodeToString(nonce[:])
	// Invalidate the old baseline first. A partial reset must be retried before
	// any old pending work or file hashes can be applied to this generation.
	if err := removeStateFile(s.dir, backJournalName); err != nil {
		return "", err
	}
	if err := removeStateFile(s.dir, "manifest.json"); err != nil {
		return "", err
	}
	count, err := s.countPendingEntries()
	if err != nil {
		return "", err
	}
	if err := removeStateEntry(s.dir, "pending"); err != nil {
		return "", err
	}
	report.PendingCleared += count
	_, code, err := s.setupCommand(ctx, session, "bash", []string{"-c", `cd "$1" && git init -q && printf %s "$2" > .git/fx-generation`, "gx", root, gen}, false)
	if err != nil {
		return "", err
	}
	if code != 0 {
		return "", errWriteMarker
	}
	b := []byte(fmt.Sprintf(`{"generation":"%s","pending_back":[],"spent_stamps":[],"files":{},"brought":{},"skipped":[]}`, gen))
	return gen, replaceRecord(s.dir, "manifest.json", b)
}

func (s persistentSandbox) countPendingEntries() (int, error) {
	dir, err := safepath.Open(filepath.Join(s.dir.Name(), "pending"), true)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	defer dir.Close()
	count := 0
	for {
		names, err := dir.Readdirnames(128)
		count += len(names)
		if err == io.EOF {
			return count, nil
		}
		if err != nil {
			return 0, err
		}
	}
}

func (s persistentSandbox) manifestGeneration(report *syncReport) (string, error) {
	b, err := readBounded(filepath.Join(s.dir.Name(), "manifest.json"), 64<<20)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	generation, ok := decodeGeneration(b)
	if !ok {
		report.ManifestReset = true
		return "", nil
	}
	return generation, nil
}

func (s persistentSandbox) setupCommand(ctx context.Context, session sandboxSession, command string, args []string, sudo bool) (string, int64, error) {
	p := "/v2/sandboxes/sessions/" + url.PathEscape(session.ID) + "/cmd?teamId=" + url.QueryEscape(s.team)
	body := struct {
		Command string   `json:"command"`
		Args    []string `json:"args"`
		Env     struct{} `json:"env"`
		Wait    bool     `json:"wait"`
		Logs    bool     `json:"logs"`
		Sudo    bool     `json:"sudo,omitempty"`
	}{command, args, struct{}{}, true, true, sudo}
	b, err := json.Marshal(body)
	if err != nil {
		return "", 0, err
	}
	resp, err := s.login.sendWithTimeout(ctx, http.MethodPost, p, bytes.NewReader(b), 0)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return "", 0, &sandboxStatus{code: resp.StatusCode, detail: "the command was refused"}
	}
	return setupOutput(resp.Body)
}

func setupOutput(r io.Reader) (string, int64, error) {
	var stdout strings.Builder
	var code *int64
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), (256<<10)+1)
	bad := errors.New("the command output is malformed")
	for scan.Scan() {
		raw := scan.Bytes()
		var event map[string]json.RawMessage
		if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 10000) || json.Unmarshal(raw, &event) != nil {
			return "", 0, bad
		}
		if command, ok := event["command"]; ok {
			var c map[string]json.RawMessage
			if json.Unmarshal(command, &c) != nil || c["exitCode"] == nil {
				return "", 0, bad
			}
			if string(c["exitCode"]) != "null" {
				var exit int64
				if json.Unmarshal(c["exitCode"], &exit) != nil {
					return "", 0, bad
				}
				code = &exit
			}
			continue
		}
		var stream, data *string
		if json.Unmarshal(event["stream"], &stream) != nil || json.Unmarshal(event["data"], &data) != nil || stream == nil || data == nil {
			return "", 0, bad
		}
		if *stream == "stdout" {
			if stdout.Len()+len(*data) > 4096 {
				return "", 0, errors.New("the command output is too large")
			}
			stdout.WriteString(*data)
		}
	}
	if err := scan.Err(); err != nil {
		return "", 0, err
	}
	if code == nil {
		return "", 0, errors.New("the command did not finish")
	}
	return stdout.String(), *code, nil
}
