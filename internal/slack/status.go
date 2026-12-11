// Package slack manages the workspace bot's local installation.
package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/localtime"
	"gx/internal/safepath"
)

type installation struct {
	Version        int     `json:"version"`
	Origin         string  `json:"bridge_origin"`
	ClientID       string  `json:"client_id"`
	AppID          string  `json:"app_id"`
	TeamID         string  `json:"team_id"`
	BotUserID      string  `json:"bot_user_id"`
	BotID          string  `json:"bot_id"`
	Installer      string  `json:"installed_by"`
	Scope          string  `json:"scope"`
	AccessToken    string  `json:"access_token"`
	RefreshToken   *string `json:"refresh_token"`
	Expires        *int64  `json:"expires_at_ms"`
	RefreshExpires *int64  `json:"refresh_expires_at_ms"`
}

var idPattern = regexp.MustCompile("^[A-Z][A-Z0-9]{1,63}$")

func validID(id, prefixes string) bool {
	return idPattern.MatchString(id) && strings.IndexByte(prefixes, id[0]) >= 0
}

var invalidRecord = errors.New("invalid Slack installation file")

func decode(raw []byte) (*installation, error) {
	var r installation
	r.Version = 1
	fields := map[string]any{
		"version": &r.Version, "bridge_origin": &r.Origin, "client_id": &r.ClientID,
		"app_id": &r.AppID, "team_id": &r.TeamID, "bot_user_id": &r.BotUserID,
		"bot_id": &r.BotID, "installed_by": &r.Installer, "scope": &r.Scope,
		"access_token": &r.AccessToken, "refresh_token": &r.RefreshToken,
		"expires_at_ms": &r.Expires, "refresh_expires_at_ms": &r.RefreshExpires,
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil, invalidRecord
	}
	for dec.More() {
		token, err := dec.Token()
		name, ok := token.(string)
		target := fields[name]
		if err != nil || !ok || target == nil {
			return nil, invalidRecord
		}
		if name == "version" {
			r.Version = 0
		}
		if dec.Decode(target) != nil {
			return nil, invalidRecord
		}
		delete(fields, name)
	}
	if end, err := dec.Token(); err != nil || end != json.Delim('}') {
		return nil, invalidRecord
	}
	delete(fields, "version")
	if _, err := dec.Token(); err != io.EOF || len(fields) != 0 {
		return nil, invalidRecord
	}
	validIDs := validID(r.AppID, "A") && validID(r.TeamID, "T") && validID(r.BotUserID, "UW") && validID(r.BotID, "B") && validID(r.Installer, "UW")
	rotating := r.RefreshToken != nil
	if r.Version != 1 || r.Origin == "" || r.ClientID == "" || !validIDs || r.Scope != "app_mentions:read" || r.AccessToken == "" ||
		rotating != (r.Expires != nil) || rotating != (r.RefreshExpires != nil) {
		return nil, invalidRecord
	}
	return &r, nil
}

func load(home string) (*installation, error) {
	path, err := filepath.Abs(filepath.Join(home, "slack", "installation.json"))
	if err != nil {
		return nil, err
	}
	f, err := safepath.Open(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	for _, parent := range []string{filepath.Dir(path), filepath.Dir(filepath.Dir(path))} {
		dir, err := safepath.Open(parent, true)
		if err != nil {
			return nil, err
		}
		info, err := dir.Stat()
		dir.Close()
		if err != nil {
			return nil, err
		}
		if !privateDirectory(info) {
			return nil, errors.New("unsafe Slack installation directory")
		}
	}
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !privateRecord(info) {
		return nil, errors.New("unsafe Slack installation file")
	}
	const limit = 65536
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	defer clear(b)
	if len(b) > limit {
		return nil, invalidRecord
	}
	return decode(b)
}

func installationLock(ctx context.Context, path string) (*os.File, error) {
	wait, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	lock, err := filelock.ForPath(wait, path)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return nil, errors.New("lock busy")
	}
	return lock, err
}

func Status(home string, out io.Writer, asJSON bool) error {
	path, err := filepath.Abs(filepath.Join(home, "slack", "installation.json"))
	if err != nil {
		return err
	}
	lock, err := installationLock(context.Background(), path)
	if err != nil {
		return err
	}
	defer lock.Close()
	r, err := load(home)
	if err != nil {
		return err
	}
	return render("status", r, out, asJSON)
}

func render(action string, r *installation, out io.Writer, asJSON bool) error {
	var err error
	if asJSON {
		data := map[string]any{"action": action, "installed": r != nil, "app_id": nil, "team_id": nil, "bot_user_id": nil, "expires_at_ms": nil, "refresh_expires_at_ms": nil}
		if r != nil {
			data["app_id"], data["team_id"], data["bot_user_id"] = r.AppID, r.TeamID, r.BotUserID
			data["expires_at_ms"], data["refresh_expires_at_ms"] = r.Expires, r.RefreshExpires
		}
		return json.NewEncoder(out).Encode(data)
	}
	if r == nil {
		_, err = fmt.Fprintln(out, "No local Slack bot installation. Run gx slack install.")
		return err
	}
	message := "Your gx Slack bot credentials are saved on this computer."
	if action == "install" {
		message = "gx is now installed in your Slack workspace."
	}
	if _, err = fmt.Fprintln(out, message); err != nil {
		return err
	}
	if r.Expires != nil {
		if at, ok := localtime.Read(*r.Expires); ok {
			_, err = fmt.Fprintf(out, "Access expires on %s.\n", at.Format("Jan 2, 2006 at 15:04 MST"))
		} else {
			_, err = fmt.Fprintln(out, "Access expiration time is unavailable.")
		}
		if err == nil {
			_, err = fmt.Fprintln(out, "Run gx slack refresh to renew locally.")
		}
	}
	return err
}
