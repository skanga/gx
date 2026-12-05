package session

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

var ErrNoSavedSessions = errors.New("no saved sessions for this workspace")

type TurnImage struct {
	Path      string `json:"path"`
	MediaType string `json:"media_type"`
}
type TurnUser struct {
	Text   string      `json:"text"`
	Images []TurnImage `json:"images"`
}
type InspectCall struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Arguments string `json:"arguments_json"`
}
type InspectResult struct {
	ID          string `json:"tool_call_id"`
	Name        string `json:"tool_name"`
	Status      string `json:"status"`
	Output      string `json:"output"`
	OutputBytes int    `json:"output_bytes"`
	StoredBytes int    `json:"stored_output_bytes"`
}
type InspectStep struct {
	Assistant string          `json:"assistant"`
	Calls     []InspectCall   `json:"tool_calls"`
	Results   []InspectResult `json:"tool_results"`
}
type TurnExecution struct {
	Steps []InspectStep `json:"tool_steps"`
}
type InspectTurn struct {
	Kind      string        `json:"kind"`
	User      TurnUser      `json:"user"`
	Assistant string        `json:"assistant"`
	Execution TurnExecution `json:"execution"`
}
type Detail struct {
	Kind     string        `json:"kind"`
	ID       string        `json:"id"`
	Created  int64         `json:"created_at_ms"`
	Updated  int64         `json:"updated_at_ms"`
	Total    int           `json:"history_len"`
	First    int           `json:"first_turn,omitempty"`
	Language string        `json:"conversation_language"`
	History  []InspectTurn `json:"history"`
}

func LatestSummary(root, repo string) (Summary, error) {
	page, err := SavedPage(root, repo, false, 1, "")
	if err != nil {
		return Summary{}, err
	}
	if page.Count == 0 {
		return Summary{}, ErrNoSavedSessions
	}
	return page.Sessions[0], nil
}

// Inspect opens one immutable generation of the snapshot. Opening a Session
// would take its lock, run recovery and change the activity timestamp.
func Inspect(root, repo, id string, tail int) (Detail, error) {
	var result Detail
	if !validID(id) {
		return result, os.ErrNotExist
	}
	dir, _, err := location(root, repo)
	if err != nil {
		return result, err
	}
	path := filepath.Join(dir, id+".json")
	f, err := openForListing(path)
	if errors.Is(err, os.ErrNotExist) {
		// Session IDs address the whole profile, even from another checkout.
		base := filepath.Dir(dir)
		entries, readErr := os.ReadDir(base)
		if readErr != nil {
			return result, readErr
		}
		for _, e := range entries {
			if !e.IsDir() || len(e.Name()) != 64 {
				continue
			}
			if _, bad := hex.DecodeString(e.Name()); bad != nil {
				continue
			}
			f, err = openForListing(filepath.Join(base, e.Name(), id+".json"))
			if !errors.Is(err, os.ErrNotExist) {
				break
			}
		}
	}
	if err != nil {
		return result, err
	}
	defer f.Close()
	var s snapshot
	if err = json.NewDecoder(f).Decode(&s); err != nil {
		return result, err
	}
	if s.Version != 1 || s.Repository == "" {
		return result, errors.New("invalid saved session")
	}
	updated := time.Unix(0, s.ActiveAt).UnixMilli()
	if s.ActiveAt == 0 {
		info, err := f.Stat()
		if err != nil {
			return result, err
		}
		updated = info.ModTime().UnixMilli()
	}
	result = Detail{Kind: "session_detail", ID: id, Created: updated, Updated: updated, Language: s.conversationLanguage(), History: []InspectTurn{}}
	if s.Summary != nil {
		result.Created = s.Summary.Created
	}
	operations := make(map[string]Operation, len(s.Operations))
	for _, op := range s.Operations {
		operations[op.Call.ID] = op
	}
	var turn *InspectTurn
	for _, m := range s.Messages {
		switch m.Role {
		case "user":
			if turn != nil {
				turn.Kind = "interrupted"
				result.History = append(result.History, *turn)
			}
			turn = &InspectTurn{Kind: "assistant", User: TurnUser{Text: m.Content, Images: []TurnImage{}}, Execution: TurnExecution{Steps: []InspectStep{}}}
			for _, im := range m.Images {
				turn.User.Images = append(turn.User.Images, TurnImage{im.Name, im.MediaType})
			}
		case "assistant":
			if turn == nil {
				continue
			}
			if len(m.Calls) == 0 {
				turn.Assistant = m.Content
				result.History = append(result.History, *turn)
				turn = nil
				continue
			}
			step := InspectStep{Assistant: m.Content, Results: []InspectResult{}}
			for _, call := range m.Calls {
				step.Calls = append(step.Calls, InspectCall{call.ID, call.Name, call.Arguments})
				if op, ok := operations[call.ID]; ok && op.Status != "started" {
					step.Results = append(step.Results, InspectResult{call.ID, call.Name, op.Status, op.Result, len(op.Result), len(op.Result)})
				}
			}
			turn.Execution.Steps = append(turn.Execution.Steps, step)
		}
	}
	if turn != nil && s.Interrupted {
		turn.Kind = "interrupted"
		result.History = append(result.History, *turn)
	}
	result.Total = len(result.History)
	if tail > 0 {
		start := max(0, result.Total-tail)
		result.First = start + 1
		result.History = result.History[start:]
	}
	return result, nil
}
