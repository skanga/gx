package session

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

// ArchiveAfter is the number of visible turns preceding the summary.
// End on the enclosing checkpoint can point further back, to a retained turn.
type fxCheckpoint struct {
	PortableCounts *compactionCounts `json:",omitempty"`
	blockText      string
	keptTurns      uint64
	// Set when the journal wrote this checkpoint between two turns.
	// A fork ending at this message boundary predates the checkpoint.
	AfterFinishedMessages int `json:",omitempty"`
	ArchiveAfter          int
	Records               map[string]string `json:",omitempty"`
	Steps                 uint64            `json:",omitempty"`
	Steering              uint64            `json:",omitempty"`
}

type fxCut struct {
	Summary               string
	From                  *uint64 `json:"keep_from_turn"`
	Steps                 uint64  `json:"keep_tool_steps"`
	Steering              uint64  `json:"keep_steering"`
	afterFinishedMessages int
	recordMap             string
	seq                   uint64
}

type fxTurnStart struct {
	number, seq uint64
	index       int
}

func (view fxJournalView) restoreCheckpoints(state *snapshot, id string, root bool, cuts []fxCut, starts []fxTurnStart) error {
	if len(cuts) == 0 {
		return nil
	}
	detail, err := view.inspect(id, 0, root)
	if err != nil {
		return err
	}
	i := 0
	recorded := make(map[string]string)
	var priorMap string
	for _, turn := range detail.History {
		if turn.CompactedSummary == nil {
			continue
		}
		if i >= len(cuts) {
			return ErrInvalidSessionFormat
		}
		cut := cuts[i]
		saved := &fxCheckpoint{ArchiveAfter: turn.Removed, AfterFinishedMessages: cut.afterFinishedMessages}
		end := len(state.Messages)
		j := sort.Search(len(starts), func(j int) bool {
			if cut.From != nil {
				return starts[j].number >= *cut.From
			}
			return starts[j].seq > cut.seq
		})
		if j < len(starts) {
			start := starts[j]
			end = start.index
			if cut.From != nil && start.number == *cut.From {
				saved.Steps, saved.Steering = cut.Steps, cut.Steering
			}
		}
		if cut.recordMap != "" && cut.recordMap != priorMap {
			if err := saved.loadRecords(view.dir, cut.recordMap, recorded); err != nil {
				return err
			}
			priorMap = cut.recordMap
		}
		c := Checkpoint{End: end, Notes: cut.Summary, Folded: true, FX: saved}
		if err := c.restoreFXReplay(); err != nil {
			return err
		}
		state.Checkpoints = append(state.Checkpoints, c)
		i++
	}
	if i != len(cuts) {
		return ErrInvalidSessionFormat
	}
	return validateCheckpoints(*state)
}

func validFXRecordID(id string) bool {
	if len(id) < 2 || strings.IndexByte("MTL", id[0]) < 0 {
		return false
	}
	n, err := strconv.Atoi(id[1:])
	return err == nil && n > 0 && strconv.Itoa(n) == id[1:]
}

func compactedFilenameID(name string) string {
	id, ok := strings.CutPrefix(name, "compacted-")
	id, ext := strings.CutSuffix(id, ".txt")
	if !ok || !ext || !validFXRecordID(id) {
		return ""
	}
	return id
}

// Session conversion leaves older compactor records in tool-results. fx v2
// moves the same named files to blobs. Newer checkpoint records take priority.
func (a fxArtifacts) restoreMovedRecords(state *snapshot) error {
	if len(state.Checkpoints) == 0 {
		return nil
	}
	latest := state.Checkpoints[len(state.Checkpoints)-1].FX
	if latest == nil {
		return nil
	}
	existing := fxArchiveRecords(*state)
	add := func(id string, data []byte) {
		if !utf8.Valid(data) {
			return
		}
		if latest.Records == nil {
			latest.Records = map[string]string{}
		}
		latest.Records[id] = string(data)
	}
	const limit = 512 << 20
	if a.moved != nil {
		for key, digest := range a.moved {
			name, ok := strings.CutPrefix(key, "tool-results/")
			id := compactedFilenameID(name)
			if _, found := existing[id]; !ok || id == "" || found {
				continue
			}
			data, err := readFXBlob(a.dir, digest, limit)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidSessionFormat) {
				continue
			}
			if err != nil {
				return err
			}
			add(id, data)
		}
		return nil
	}
	dir := filepath.Join(a.dir, "tool-results")
	if err := checkStoreDirectory(dir); err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		id := compactedFilenameID(entry.Name())
		if id == "" || !entry.Type().IsRegular() {
			continue
		}
		f, err := openSnapshotFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		info, err := f.Stat()
		if err != nil {
			f.Close()
			return err
		}
		if info.Size() > limit {
			f.Close()
			continue
		}
		data, err := io.ReadAll(io.LimitReader(f, info.Size()+1))
		f.Close()
		if err != nil {
			return err
		}
		if int64(len(data)) == info.Size() {
			add(id, data)
		}
	}
	return nil
}

func (saved *fxCheckpoint) loadRecords(dir, digest string, recorded map[string]string) error {
	raw, err := readFXBlob(dir, digest, 512<<20)
	if err != nil {
		return err
	}
	var files map[string]string
	if json.Unmarshal(raw, &files) != nil || files == nil {
		return ErrInvalidSessionFormat
	}
	for name, digest := range files {
		id := compactedFilenameID(name)
		if id == "" {
			continue
		}
		if recorded[id] == digest && digest != "" {
			continue
		}
		content, err := readFXBlob(dir, digest, 512<<20)
		if err != nil {
			return err
		}
		if saved.Records == nil {
			saved.Records = make(map[string]string)
		}
		saved.Records[id] = string(content)
		recorded[id] = digest
	}
	return nil
}

func (c Checkpoint) validFX(state snapshot, i int) bool {
	n := c.FX.ArchiveAfter
	if !c.Folded || n < 0 || n > len(state.TurnSeals)+1 || c.End < 0 || c.End > len(state.Messages) {
		return false
	}
	if c.End < len(state.Messages) && state.Messages[c.End].Role != "user" {
		return false
	}
	if i > 0 {
		prior := state.Checkpoints[i-1].FX
		if prior == nil || prior.ArchiveAfter > n {
			return false
		}
	}
	for id := range c.FX.Records {
		if !validFXRecordID(id) {
			return false
		}
	}
	return true
}

func fxSummaryMessage(summary string) model.Message {
	text := (CompactedSummary{Summary: summary}).Text()
	if !strings.HasPrefix(summary, "fx-compactor-v1\n") {
		text = "This session is being continued from earlier compacted context. The summary below covers the earlier portion of the conversation.\n\n" + summary + "\n\nRecent conversation turns are preserved verbatim.\nContinue the conversation from where it left off without asking the user to repeat context. Resume directly."
	}
	return model.Message{Role: "user", Content: text}
}

// A partial cut counts batches of calls as steps. A retained steering message
// must follow all removed steps or fx keeps the original turn whole.
func (cut fxCheckpoint) retained(messages []model.Message) []model.Message {
	if cut.Steps == 0 && cut.Steering == 0 || len(messages) == 0 {
		return messages
	}
	end := 1
	for end < len(messages) && messages[end].Role != "user" {
		end++
	}
	kept := make([]model.Message, 0, len(messages))
	var steps, steering uint64
	for i, m := range messages[:end] {
		keep := true
		switch m.Role {
		case "assistant":
			if m.StandaloneResponse || len(m.Calls) > 0 && !m.InterruptedTool {
				steps++
				keep = steps > cut.Steps
			}
		case "tool":
			keep = m.InterruptedTool || steps > cut.Steps
		case "steering":
			steering++
			keep = steering > cut.Steering
			if keep && steps < cut.Steps {
				return messages
			}
		case model.HookContextRole:
			keep = steps > cut.Steps || steps == cut.Steps && steering >= cut.Steering
		}
		if keep {
			kept = append(kept, m)
		}
		if i+1 < end && messages[i+1].Role == "steering" && len(kept) > 0 {
			prefix := ""
			if steering >= cut.Steering {
				prefix = m.InterruptedReply
			}
			kept[len(kept)-1].InterruptedReply = prefix
		}
	}
	if steps < cut.Steps || steering < cut.Steering {
		return messages
	}
	return append(kept, messages[end:]...)
}

func fxArchiveRecords(state snapshot) map[string]string {
	var records map[string]string
	for _, c := range state.Checkpoints {
		if c.FX == nil {
			break
		}
		for id, text := range c.FX.Records {
			if records == nil {
				records = make(map[string]string)
			}
			records[id] = text
		}
	}
	return records
}

func (c Checkpoint) existsAt(state snapshot, end int) bool {
	if c.End > end {
		return false
	}
	if c.FX == nil || c.FX.ArchiveAfter == 0 {
		return true
	}
	n := c.FX.ArchiveAfter
	return n > 0 && n <= len(state.TurnSeals) && state.TurnSeals[n-1].End <= end
}

// A finished-turn fork stops at the commit record. Several later metadata
// records, including a compaction, can share the same message offset.
func (state *snapshot) trimFinishedCheckpoints(end int) {
	for i, c := range state.Checkpoints {
		if !c.existsAt(*state, end) || (c.FX != nil && c.FX.AfterFinishedMessages > 0 && end <= c.FX.AfterFinishedMessages) {
			state.Checkpoints = state.Checkpoints[:i]
			break
		}
	}
}

func (state snapshot) includeFXSummaries(d *Detail) {
	var history []InspectTurn
	at := 0
	for i, c := range state.Checkpoints {
		if c.FX == nil {
			break
		}
		n := min(c.FX.ArchiveAfter, len(d.History))
		history = append(history, d.History[at:n]...)
		summary := &CompactedSummary{Summary: c.Notes, Removed: n, Compactions: i + 1}
		if counts := c.FX.PortableCounts; counts != nil {
			summary.Removed, summary.Compactions = counts.Removed, counts.Count
		}
		history = append(history, InspectTurn{Kind: "compacted_summary", CompactedSummary: summary})
		at = n
	}
	if history != nil {
		d.History = append(history, d.History[at:]...)
	}
}
