package session

import (
	"cmp"
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/profile"
)

type fxReportFinish struct {
	Report    *bool
	Failure   json.RawMessage
	By, Cause string
	Unrun     *uint64
}

type fxPendingReport struct {
	key     fxWorkKey
	seq     uint64
	outcome string
	finish  fxReportFinish
}

func validFXWorkID(id string) bool {
	return len(id) <= 128 && utf8.ValidString(id) && !strings.ContainsRune(id, 0)
}

// Read the newest turn for each work ID, including one-off children whose
// transcripts aren't kept in the writable parent's roster.
func fxReportEvidence(source, parent, id string) map[string]ChildTurnEvidence {
	dir := filepath.Join(source, id)
	if checkStoreDirectory(dir) != nil {
		return nil
	}
	var owner string
	_, root, err := readFXJournal(filepath.Join(dir, "log.jsonl"), id, func(r fxRecord) error {
		if r.Kind == "session_created" {
			owner = r.Parent
		}
		return nil
	})
	if err != nil || root || owner != parent {
		return nil
	}
	d, err := inspectFXJournalRole(dir, id, 0, false)
	if err != nil {
		return nil
	}
	out := make(map[string]ChildTurnEvidence)
	for _, t := range d.History {
		if t.User.workID == "" {
			continue
		}
		e := ChildTurnEvidence{Found: true, Completed: t.Kind == "assistant"}
		if t.Assistant != nil {
			e.Reply = *t.Assistant
		}
		if t.Execution != nil {
			for _, file := range t.Execution.Files {
				if file.Status == "success" && (file.Action == "write" || file.Action == "edit") && !slices.Contains(e.ChangedFiles, file.Path) {
					e.ChangedFiles = append(e.ChangedFiles, file.Path)
				}
			}
		}
		out[t.User.workID] = e
	}
	return out
}

func (f fxFamily) restoreReports(state *snapshot, source, parent string) error {
	if len(f.pending) == 0 {
		return nil
	}
	limit := uint64(profile.DefaultToolBytes)
	settings, err := profile.AgentSettingEntries(filepath.Dir(filepath.Dir(source)), state.workspace(), profile.ToolBytesSetting, true)
	if err != nil {
		return err
	}
	for _, entry := range settings {
		if entry.Valid {
			limit, _ = profile.ParseLimit(entry.Key, string(entry.Raw))
		}
	}
	var ordered []fxPendingReport
	for _, r := range f.pending {
		ordered = append(ordered, r)
	}
	slices.SortFunc(ordered, func(a, b fxPendingReport) int { return cmp.Compare(a.seq, b.seq) })
	evidence := make(map[string]map[string]ChildTurnEvidence)
	for _, r := range ordered {
		id := r.key.Child
		if _, ok := evidence[id]; !ok {
			evidence[id] = fxReportEvidence(source, parent, id)
		}
		// fx treats an unreadable optional diagnostic as unavailable.
		text, _ := fxSnapshotBytes(r.finish.Failure)
		report := ChildReport{Agent: id, ChildID: id, WorkID: r.key.Work, Outcome: r.outcome}
		if report.Outcome == "ok" {
			report.Outcome = "completed"
		}
		if r.finish.By == "user" {
			report.StartedBy = "user"
		}
		switch r.finish.Cause {
		case "user_stop", "user_close", "fx_quit":
			report.Cause = r.finish.Cause
		}
		idle := false
		if i, ok := f.byID[id]; ok {
			c := f.children[i]
			if c.name != "" {
				report.Agent = c.name
			}
			idle = !c.open && !c.closed && report.Cause != "user_close" && !strings.HasPrefix(string(text), "profile_unavailable")
		}
		report.Output = r.output(evidence[id][r.key.Work], string(text))
		if !utf8.ValidString(report.Output) || strings.IndexByte(report.Output, 0) >= 0 {
			report.Output = fmt.Sprintf("binary or non-utf8 tool output omitted (%d bytes)", len(report.Output))
		}
		if uint64(len(report.Output)) > limit {
			marker := fmt.Sprintf("\n... [tool result truncated for subagent: original %d bytes; cap is %d bytes]\n", len(report.Output), limit)
			n := int(limit) - len(marker)
			for !utf8.RuneStart(report.Output[n]) {
				n--
			}
			report.Output = report.Output[:n] + marker
		}
		state.ChildReports = append(state.ChildReports, report.Message(idle))
	}
	return nil
}

func (r fxPendingReport) output(e ChildTurnEvidence, failure string) string {
	if cause, ok := strings.CutPrefix(failure, "start_failed: "); ok {
		switch cause {
		case "ThreadSpawnFailed":
			cause = "fx could not start a thread for it"
		case "OutOfMemory":
			cause = "fx ran out of memory"
		case "OwnerClosed":
			cause = "fx is closing"
		case "ChildBusy":
			cause = "its record still holds an earlier work"
		case "ReceiverRestarting":
			cause = "fx is restarting for an upgrade"
		}
		if n := r.finish.Unrun; n != nil {
			if *n == 0 {
				return fmt.Sprintf("The subagent could not continue the turn that the upgrade restart stopped: %s. Send it a message to go on.", cause)
			}
			if *n > 1 {
				return fmt.Sprintf("The subagent could not start the work your %d messages made: %s. They never ran. Send them again if they are still needed.", *n, cause)
			}
		}
		return fmt.Sprintf("The subagent could not start the work your message made: %s. It never ran. Send the message again if it is still needed.", cause)
	}
	switch r.outcome {
	case "ok":
		return cmp.Or(e.Reply, "The subagent ended its turn without a reply.")
	case "lost":
		return "fx stopped before this message reached the subagent, so it never ran. Send it again if it is still needed."
	case "failed":
		return e.EndedOutput("Subagent failed: "+cmp.Or(failure, "failure reason unavailable")+". Earlier tool calls may have completed; their effects are not rolled back.", "Partial result")
	case "cancelled":
		note := "Its turn was cancelled before it finished."
		switch r.finish.Cause {
		case "user_stop":
			note = "The user stopped its turn before it finished."
		case "user_close":
			note = "The user closed it before it finished. A later message to its name starts a new one."
		case "fx_quit":
			note = "fx quit before it finished."
		}
		return e.EndedOutput(note, "What it had written")
	default:
		return e.EndedOutput("fx stopped before it finished.", "What it had written")
	}
}
