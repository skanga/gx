package agent

import (
	"fmt"
	"path"
	"strings"

	"gx/internal/model"
	"gx/internal/workspace"
)

// prior is what the conversation already contains. current covers this turn,
// and batch covers results the model cannot see until the whole batch finishes.
type scopedDelivery struct {
	prior, current, batch map[string]uint64
}

func (d scopedDelivery) needsReview(rules []workspace.ScopedRule) bool {
	for _, r := range rules {
		stamp, ok := d.current[r.Source.Path]
		if !ok {
			stamp = d.prior[r.Source.Path]
		}
		if (d.batch[r.Source.Path] != 0 && d.batch[r.Source.Path] != r.Source.Stamp) || stamp != r.Source.Stamp {
			return true
		}
	}
	return false
}

func (d scopedDelivery) notes(rules []workspace.ScopedRule) []model.BoundaryNote {
	var full, reminders []string
	var sources []model.NoteSource
	var replaced bool
	for _, r := range rules {
		key, stamp := r.Source.Path, r.Source.Stamp
		batched := d.batch[key]
		if batched == stamp || batched == 0 && d.current[key] == stamp {
			continue
		}
		d.batch[key] = stamp
		from, scope := model.ContextScalar(r.Relative), model.ContextScalar(path.Dir(r.Relative))
		if d.prior[key] == stamp && d.current[key] == 0 && batched == 0 {
			reminders = append(reminders, fmt.Sprintf("<scoped-rules-reminder from=\"%s\" scope=\"%s\">The rules gx added earlier for this folder still apply.</scoped-rules-reminder>", from, scope))
			continue
		}
		full = append(full, fmt.Sprintf("<scoped-rules from=\"%s\" scope=\"%s\">\n%s\n</scoped-rules>", from, scope, r.Content))
		sources = append(sources, r.Source)
		_, known := d.prior[key]
		replaced = replaced || known || d.current[key] != 0 || batched != 0
	}
	var notes []model.BoundaryNote
	if len(full) > 0 {
		text := strings.Join(full, "\n\n")
		if replaced {
			text = "The rules below replace the earlier copy from the same file.\n\n" + text
		}
		notes = append(notes, model.BoundaryNote{Text: text, Sources: sources})
	}
	if len(reminders) > 0 {
		notes = append(notes, model.BoundaryNote{Text: strings.Join(reminders, "\n"), Sources: []model.NoteSource{}})
	}
	return notes
}

func (d scopedDelivery) attachmentNotes(w *workspace.Workspace, uris []string, images []model.Image) ([]model.BoundaryNote, error) {
	var paths []string
	for _, im := range images {
		if im.LocalPath != "" {
			paths = append(paths, im.LocalPath)
		}
	}
	if len(paths) == 0 && len(uris) == 0 {
		return nil, nil
	}
	rules, omissions, err := w.AttachmentRules(uris, paths)
	if err != nil {
		return nil, err
	}
	notes := d.notes(rules)
	if omissions != "" {
		notes = append(notes, model.BoundaryNote{Text: omissions, Sources: []model.NoteSource{}})
	}
	return notes, nil
}
