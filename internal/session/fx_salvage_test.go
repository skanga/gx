package session

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gx/internal/filelock"
)

func TestRecoverFXJournal(t *testing.T) {
	const id = "RootV2Salvage"
	for _, scenario := range []string{"whole", "writer active", "torn tail", "broken frame", "missing blob", "changed blob", "unfinished turn", "side file omitted", "shared nested folder", "mismatched end number", "empty", "child"} {
		t.Run(scenario, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			write := fxFamilyFixture(t, home, repo)
			dir := filepath.Join(home, "sessions", "v2", id)
			data := []byte(`{"text":"second answer"}`)
			hash := fmt.Sprintf("%x", sha256.Sum256(data))
			var records []string
			for turn := 1; turn <= 2; turn++ {
				records = append(records, fmt.Sprintf(`"kind":"turn_started","turn":%d`, turn), fmt.Sprintf(`"kind":"item","turn":%d,"type":"user","data":{"text":"prompt %d","images":[]}`, turn, turn))
				answer := `"data":{"text":"first answer"}`
				if turn == 2 {
					answer = fmt.Sprintf(`"data":{"$blob":"%s"},"blobs":["%s"]`, hash, hash)
				}
				records = append(records, fmt.Sprintf(`"kind":"item","turn":%d,"type":"assistant",%s`, turn, answer), fmt.Sprintf(`"kind":"item","turn":%d,"type":"turn_end","data":{"files":[]}`, turn), fmt.Sprintf(`"kind":"turn_committed","turn":%d`, turn))
			}
			role := "root"
			if scenario == "child" {
				role = "child"
			}
			if scenario == "empty" {
				records = nil
			}
			if scenario == "unfinished turn" {
				records = records[:len(records)-1]
			}
			if scenario == "mismatched end number" {
				records[len(records)-1] = `"kind":"turn_committed","turn":9`
			}
			write(id, role, "", records...)
			requireOK(t, os.Mkdir(filepath.Join(dir, "blobs"), 0700))
			if scenario != "missing blob" {
				blob := data
				if scenario == "changed blob" {
					blob = []byte("wrong")
				}
				requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", hash), blob, 0600))
			}
			logPath := filepath.Join(dir, "log.jsonl")
			original, err := os.ReadFile(logPath)
			requireOK(t, err)
			switch scenario {
			case "broken frame":
				original = bytes.Replace(original, []byte("prompt 2"), []byte("PrOmPt 2"), 1)
			case "torn tail":
				original = append(original, []byte("{torn")...)
			case "writer active":
				lock, err := filelock.Try(filepath.Join(dir, "lock"))
				requireOK(t, err)
				defer lock.Close()
			}
			requireOK(t, os.WriteFile(logPath, original, 0600))
			side := filepath.Join(home, "terminal", id)
			requireOK(t, os.MkdirAll(side, 0700))
			requireOK(t, os.WriteFile(filepath.Join(side, "transcript"), []byte("captured"), 0600))
			if scenario == "side file omitted" {
				if runtime.GOOS == "windows" {
					t.Skip("symlink creation may require privileges")
				}
				requireOK(t, os.Symlink(logPath, filepath.Join(side, "link")))
			}
			if scenario == "shared nested folder" {
				if runtime.GOOS == "windows" {
					t.Skip("POSIX directory permissions")
				}
				path := filepath.Join(side, "shared")
				requireOK(t, os.Mkdir(path, 0700))
				requireOK(t, os.Chmod(path, 0755))
			}
			copy, err := Recover(home, repo, id)
			if scenario == "child" || scenario == "empty" {
				want := ErrRecoveryBoundary
				if scenario == "child" {
					want = os.ErrNotExist
				}
				if !errors.Is(err, want) || copy.RecoveredID != "" {
					t.Fatalf("%+v, %v", copy, err)
				}
				return
			}
			requireOK(t, err)
			after, err := os.ReadFile(logPath)
			requireOK(t, err)
			if !bytes.Equal(original, after) {
				t.Fatal("source journal modified")
			}
			want := 2
			switch scenario {
			case "missing blob", "changed blob", "broken frame", "unfinished turn":
				want = 1
			}
			status := "recovered"
			if scenario == "side file omitted" || scenario == "shared nested folder" {
				status = RecoveryWithUnverifiedArtifacts
			}
			if copy.Status != status || copy.Turns != want || copy.RecoveredID == id {
				t.Fatal(copy)
			}
			if scenario != "writer active" {
				requireOK(t, os.RemoveAll(dir))
			}
			d, err := Inspect(home, repo, copy.RecoveredID, 0)
			requireOK(t, err)
			if len(d.History) != want || d.History[0].Assistant == nil || *d.History[0].Assistant != "first answer" {
				t.Fatal(d)
			}
			if want == 2 && (d.History[1].Assistant == nil || *d.History[1].Assistant != "second answer") {
				t.Fatal(d.History[1])
			}
			got, err := os.ReadFile(filepath.Join(home, "terminal", copy.RecoveredID, "transcript"))
			requireOK(t, err)
			if string(got) != "captured" {
				t.Fatal(string(got))
			}
			s, err := OpenStoredID(home, repo, copy.RecoveredID)
			requireOK(t, err)
			requireOK(t, s.Close())
		})
	}
}
