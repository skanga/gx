package profile

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

type passAnswer struct {
	Team   string
	Active bool
}

func readPassAnswers(path string) []passAnswer {
	dir, err := filepath.Abs(filepath.Dir(path))
	if err != nil {
		return nil
	}
	dir, err = filepath.EvalSymlinks(dir)
	if err != nil {
		return nil
	}
	f, err := safepath.Open(filepath.Join(dir, filepath.Base(path)), false)
	if err != nil {
		return nil
	}
	defer f.Close()
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	var doc struct{ Teams json.RawMessage }
	if err != nil || len(data) > limit || json.Unmarshal(data, &doc) != nil {
		return nil
	}
	// Decode object members in file order to retain the least recently
	// updated team at the front, as in fx's token-pass.json.
	d := json.NewDecoder(bytes.NewReader(doc.Teams))
	open, err := d.Token()
	if err != nil || open != json.Delim('{') {
		return nil
	}
	var answers []passAnswer
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return nil
		}
		var value any
		if d.Decode(&value) != nil {
			return nil
		}
		team, ok := key.(string)
		status, _ := value.(string)
		if ok && validTeamID(team) && (status == "has_pass" || status == "no_pass") {
			answers = append(answers, passAnswer{team, status == "has_pass"})
		}
	}
	return answers
}

func validTeamID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func TokenPass(root, team string) (active, known bool) {
	if root == "" || !validTeamID(team) {
		return false, false
	}
	for _, a := range readPassAnswers(filepath.Join(root, "token-pass.json")) {
		if a.Team == team {
			return a.Active, true
		}
	}
	return false, false
}

func SaveTokenPass(root, team string, active bool) error {
	if root == "" || !validTeamID(team) {
		return nil
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	path := filepath.Join(root, "token-pass.json")
	lock, err := filelock.Try(path + ".lock")
	deadline := time.Now().Add(time.Second)
	for errors.Is(err, filelock.ErrBusy) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		lock, err = filelock.Try(path + ".lock")
	}
	if err != nil {
		return err
	}
	defer lock.Close()
	answers := readPassAnswers(path)
	for i, a := range answers {
		if a.Team == team {
			if a.Active == active {
				return nil
			}
			answers = slices.Delete(answers, i, i+1)
			break
		}
	}
	if len(answers) >= 16 {
		answers = answers[len(answers)-15:]
	}
	answers = append(answers, passAnswer{team, active})
	var data bytes.Buffer
	data.WriteString(`{"teams":{`)
	for i, a := range answers {
		if i > 0 {
			data.WriteByte(',')
		}
		status := "no_pass"
		if a.Active {
			status = "has_pass"
		}
		fmt.Fprintf(&data, "%q:%q", a.Team, status)
	}
	data.WriteString("}}\n")
	return replaceFile(path, data.Bytes())
}
