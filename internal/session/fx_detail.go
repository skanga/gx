package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
)

// Large fx items live in files named by the SHA-256 of their JSON payload.
func fxPiece(dir string, data json.RawMessage) (json.RawMessage, error) {
	const prefix = `{"$blob":"`
	if !bytes.HasPrefix(data, []byte(prefix)) {
		return data, nil
	}
	if len(data) != len(prefix)+64+2 || !bytes.HasSuffix(data, []byte(`"}`)) {
		return nil, ErrInvalidSessionFormat
	}
	id := string(data[len(prefix) : len(data)-2])
	return readFXBlob(dir, id, 512<<20)
}

func readFXBlob(dir, id string, limit int64) ([]byte, error) {
	digest, err := hex.DecodeString(id)
	if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != id {
		return nil, ErrInvalidSessionFormat
	}
	base := filepath.Join(dir, "blobs")
	if err := checkStoreDirectory(base); err != nil {
		return nil, err
	}
	f, err := openSnapshotFile(filepath.Join(base, id))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	actual := sha256.Sum256(raw)
	if int64(len(raw)) > limit || !bytes.Equal(digest, actual[:]) {
		return nil, ErrInvalidSessionFormat
	}
	return raw, nil
}

func inspectFXJournal(dir, id string, tail int) (Detail, error) {
	result := Detail{Kind: "session_detail", ID: id, History: []InspectTurn{}}
	apply := fxDetailEvents(&result, "log.jsonl")
	summary, root, err := projectFXTurns(dir, id, nil, func(r fxRecord, kind string, data json.RawMessage) error {
		return apply(int(r.Seq), kind, data)
	})
	if err != nil {
		return Detail{}, err
	}
	if !root {
		return Detail{}, os.ErrNotExist
	}
	result.Created, result.Updated, result.Language = summary.Created, summary.Updated, summary.Language
	if result.Language == "" {
		result.Language = "und"
	}
	result.trimHistory(tail)
	return result, nil
}

func projectFXTurns(dir, id string, observe func(fxRecord) error, apply func(fxRecord, string, json.RawMessage) error) (Summary, bool, error) {
	var open uint64
	var end string
	var payload json.RawMessage
	summary, root, err := readFXJournal(filepath.Join(dir, "log.jsonl"), id, func(r fxRecord) error {
		if observe != nil {
			if err := observe(r); err != nil {
				return err
			}
		}
		switch r.Kind {
		case "turn_started":
			if open != 0 || r.Turn == 0 {
				return ErrInvalidSessionFormat
			}
			open = r.Turn
		case "item":
			if open == 0 || open != r.Turn {
				return ErrInvalidSessionFormat
			}
			switch r.Type {
			case "user", "assistant", "tool_call", "tool_result", "steering":
				data, err := fxPiece(dir, r.Data)
				if err != nil {
					return err
				}
				return apply(r, r.Type, data)
			case "turn_end", "interruption":
				data, err := fxPiece(dir, r.Data)
				if err != nil {
					return err
				}
				end, payload = r.Type, data
			}
		case "turn_committed", "turn_interrupted":
			if open == 0 || r.Turn != open {
				return ErrInvalidSessionFormat
			}
			kind := "turn_completed"
			if r.Kind == "turn_interrupted" {
				kind = "interrupted"
				if end == "turn_end" {
					return ErrInvalidSessionFormat
				}
				if end == "" {
					payload = json.RawMessage(`{"files":[]}`)
				}
			} else if end != "turn_end" {
				return ErrInvalidSessionFormat
			}
			open = 0
			end = ""
			return apply(r, kind, payload)
		case "compacted":
			return ErrUnsupportedVersion
		}
		return nil
	})
	if err == nil && open != 0 && observe != nil {
		err = errUnfinishedFXTurn
	}
	return summary, root, err
}
