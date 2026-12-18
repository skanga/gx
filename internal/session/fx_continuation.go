package session

import (
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
)

// fx can copy a stopped turn in full, extend it with new steps, or abandon a
// continuation. Read the markers before importing any messages or artifacts.
type fxLogTurn struct {
	number     uint64
	prompt     [sha256.Size]byte
	user       bool
	continued  bool
	extends    bool
	ended      bool
	terminal   bool
	stopped    bool
	superseded bool
	skip, join bool
	extended   bool
	crashes    uint8
}

// The v1 converter writes transcript-wide metadata after its last turn.
// Only carry the language confirmed by the conversion marker across a
// copy boundary. A later preference change belongs to the next turn.
type fxConversionLanguage struct {
	pending, confirmed string
}

func (l *fxConversionLanguage) observe(r fxRecord) {
	switch r.Kind {
	case "turn_started":
		// A damaged or unfinished next turn does not advance the copy boundary.
		l.pending = ""
	case "turn_committed", "turn_interrupted":
		*l = fxConversionLanguage{}
	case "set":
		switch r.Key {
		case "language":
			l.pending, _ = fxLanguage(r.Value)
		case "v1_source":
			if isConversionMarker(r.Value) {
				l.confirmed = l.pending
			}
		}
	}
}

func isConversionMarker(value json.RawMessage) bool {
	var source fxConversionSource
	return json.Unmarshal(value, &source) == nil && source.Fingerprint != ""
}

type fxJournalView struct {
	conversion fxConversionLanguage
	dir        string
	// A pinned descriptor keeps every pass on the same journal prefix.
	// Forks and recovery finish open turns at the chosen boundary.
	file        *os.File
	length      int64
	bounded     bool
	fork        bool
	cutTime     int64
	cancelTurn  uint64
	childCopies map[string]string
}

func (v fxJournalView) readConversation(id string, writable bool, visit func(fxRecord, *fxLogTurn) error) (Summary, bool, error) {
	dir := v.dir
	f, size := v.file, v.length
	if f == nil {
		var err error
		f, err = openSnapshotFile(filepath.Join(dir, "log.jsonl"))
		if err != nil {
			return Summary{}, false, err
		}
		defer f.Close()
		info, err := f.Stat()
		if err != nil {
			return Summary{}, false, err
		}
		size = info.Size()
	}
	scan := func(length int64, count *int64, visit func(fxRecord) error) (Summary, bool, error) {
		s, root, err := scanFXJournal(io.NewSectionReader(f, 0, length), length, id, count, visit)
		if err == nil && v.cancelTurn != 0 {
			// A fork closes a child turn that was open at the parent cut.
			s.Turns++
			err = visit(fxRecord{Kind: "turn_interrupted", Turn: v.cancelTurn, Reason: "cancel", TS: &v.cutTime})
		}
		return s, root, err
	}
	var goodBytes int64
	var turns []*fxLogTurn
	var current *fxLogTurn
	var last uint64
	_, _, err := scan(size, &goodBytes, func(r fxRecord) error {
		switch r.Kind {
		case "turn_started":
			if current != nil || r.Turn <= last {
				return ErrInvalidSessionFormat
			}
			last = r.Turn
			current = &fxLogTurn{number: r.Turn}
			turns = append(turns, current)
		case "compacted":
			if writable {
				var ref struct {
					From *uint64 `json:"keep_from_turn"`
				}
				if json.Unmarshal(r.Data, &ref) != nil {
					return ErrInvalidSessionFormat
				}
				if ref.From != nil {
					n := sort.Search(len(turns), func(i int) bool { return turns[i].number >= *ref.From })
					if n == len(turns) || turns[n].number != *ref.From {
						return ErrInvalidSessionFormat
					}
				}
			}
		case "item":
			if current == nil {
				return nil // No open turn owns this item.
			}
			switch r.Type {
			case "user":
				raw, err := fxPiece(dir, r.Data)
				if err != nil {
					return err
				}
				var u struct{ Text *string }
				if current.user || json.Unmarshal(raw, &u) != nil || u.Text == nil {
					return ErrInvalidSessionFormat
				}
				current.user = true
				current.prompt = sha256.Sum256([]byte(*u.Text))
			case "turn_continued":
				raw, err := fxPiece(dir, r.Data)
				if err != nil {
					return err
				}
				var format struct{ Extends bool }
				var count struct{ Crashes uint64 }
				current.continued = !current.user
				current.extends = json.Unmarshal(raw, &format) == nil && format.Extends
				if json.Unmarshal(raw, &count) == nil {
					current.crashes = uint8(min(count.Crashes, 255))
				}
			case "turn_end", "interruption":
				current.terminal = true
			case "superseded":
				current.superseded = true
			}
		case "turn_committed", "turn_interrupted":
			// During recovery fx closes the active turn by journal order.
			if current == nil || r.Turn == 0 || (!v.bounded && r.Turn != current.number) {
				return ErrInvalidSessionFormat
			}
			current.ended = true
			current.stopped = r.Kind == "turn_interrupted" && (r.Reason == "closed" || r.Reason == "crash") && !current.terminal
			current = nil
		}
		return nil
	})
	if err != nil {
		return Summary{}, false, err
	}

	var held []*fxLogTurn
	for _, turn := range turns {
		if turn.superseded && turn.ended && !turn.terminal {
			turn.skip = true
			continue
		}
		if !turn.user {
			continue
		}
		if turn.continued && len(held) > 0 && held[0].prompt == turn.prompt {
			if turn.extends {
				// A reader sees the stopped turn until the extension finishes.
				if !writable && !turn.ended && !turn.terminal {
					turn.skip = true
					continue
				}
				turn.join = true
				held[len(held)-1].extended = true
			} else {
				for _, old := range held {
					old.skip = true
				}
				held = nil
			}
		} else {
			held = nil
		}
		if turn.stopped {
			held = append(held, turn)
		} else {
			held = nil
		}
	}
	var removed int
	for _, turn := range turns {
		if turn.skip && turn.ended || !turn.skip && turn.join {
			removed++
		}
	}
	n := 0
	var turn *fxLogTurn
	summary, root, err := scan(goodBytes, nil, func(r fxRecord) error {
		switch r.Kind {
		case "turn_started":
			if n >= len(turns) || r.Turn != turns[n].number {
				return ErrInvalidSessionFormat
			}
			turn = turns[n]
			n++
		case "item", "turn_interrupted", "turn_committed":
			if r.Kind == "item" {
				if turn == nil {
					return nil
				}
				// fx attaches pieces to the turn open at this journal position.
				r.Turn = turn.number
			}
			if v.bounded && turn != nil && r.Kind != "item" && r.Turn != 0 {
				r.Turn = turn.number
			}
			if turn == nil || r.Turn != turn.number {
				return ErrInvalidSessionFormat
			}
		default:
			return visit(r, nil)
		}
		active := turn
		if r.Kind == "turn_committed" || r.Kind == "turn_interrupted" {
			turn = nil
		}
		if active.skip {
			return nil
		}
		return visit(r, active)
	})
	summary.Turns -= removed
	return summary, root, err
}
