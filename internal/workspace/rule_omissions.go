package workspace

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

// The order is part of fx's saved omission digest.
type omissionReason uint8

const (
	homeUnavailable omissionReason = iota
	workspaceOutsideHome
	unsafeRuleTarget
	unreadableRule
	oversizedRule
	nonRegularRule
	symlinkedRule
	ruleSelectionCap
	hostRulesUnavailable
	ruleHookDenied
)

var omissionReasons = [...]string{
	"home unavailable", "workspace is not below home", "unsafe target", "unreadable rule file",
	"oversized rule file", "non-regular rule file", "symlinked rule file", "selection cap",
	"host cannot read instruction files", "a hook left it out",
}

type ruleOmission struct {
	path, shown, repair string
	reason              omissionReason
}

type ruleOmissions struct {
	records []ruleOmission
	counts  [len(omissionReasons)]uint64
	extra   uint64
	digest  hash.Hash
}

func (o *ruleOmissions) add(path, shown string, reason omissionReason, repair string) {
	for _, record := range o.records {
		if record.path == path && record.reason == reason {
			return
		}
	}
	if len(o.records) < 32 {
		o.records = append(o.records, ruleOmission{path, shown, repair, reason})
		return
	}
	if o.digest == nil {
		o.digest = sha256.New()
	}
	o.counts[reason]++
	o.extra++
	o.digest.Write([]byte("fx.context.omission-record\x00"))
	o.digest.Write([]byte{byte(reason)})
	o.digest.Write(binary.BigEndian.AppendUint64(nil, uint64(len(path))))
	o.digest.Write([]byte(path))
}

// The editor bounds its own omissions before passing them to rule selection.
func (o *ruleOmissions) mergeEditor(editor *ruleOmissions) {
	o.records = slices.Clone(editor.records)
	if editor.extra == 0 {
		return
	}
	o.extra, o.counts = editor.extra, editor.counts
	o.digest = sha256.New()
	o.digest.Write([]byte("fx.context.omission-summary\x00"))
	o.digest.Write(binary.BigEndian.AppendUint64(nil, editor.extra))
	for _, n := range editor.counts {
		o.digest.Write(binary.BigEndian.AppendUint64(nil, n))
	}
	o.digest.Write(editor.digest.Sum(nil))
}

func omissionSource(path string) (source, attrs, detail string) {
	if len(path) <= 256 {
		return model.ContextScalar(path), "", ""
	}
	n := 256
	for n > 0 && !utf8.RuneStart(path[n]) {
		n--
	}
	digest := sha256.Sum256([]byte(path))
	return model.ContextScalar(path[:n]) + "...",
		fmt.Sprintf(" source_bytes=\"%d\" source_sha256=\"%x\"", len(path), digest[:12]),
		fmt.Sprintf(" source_bytes=%d source_sha256=%x", len(path), digest[:12])
}

func (o *ruleOmissions) render(notice func(string)) []string {
	for _, r := range o.records {
		if notice != nil && r.reason != workspaceOutsideHome {
			source, _, detail := omissionSource(r.path)
			notice(fmt.Sprintf("[context] project instructions action=omitted reason=%s source=\"%s\"%s; repair=%s", omissionReasons[r.reason], source, detail, r.repair))
		}
	}
	slices.SortFunc(o.records, func(a, b ruleOmission) int {
		return cmp.Or(strings.Compare(a.path, b.path), cmp.Compare(a.reason, b.reason))
	})
	var notes []string
	for _, r := range o.records {
		shown, attrs, _ := omissionSource(r.shown)
		notes = append(notes, fmt.Sprintf("<project-rules-omitted from=\"%s\"%s reason=\"%s\" />", shown, attrs, omissionReasons[r.reason]))
	}
	if o.extra != 0 {
		var reasons, actionable []string
		for i, n := range o.counts {
			if n > 0 {
				count := fmt.Sprintf("%s:%d", omissionReasons[i], n)
				reasons = append(reasons, count)
				if omissionReason(i) != workspaceOutsideHome {
					actionable = append(actionable, count)
				}
			}
		}
		digest := o.digest.Sum(nil)[:12]
		notes = append(notes, fmt.Sprintf("<project-rules-omitted-summary omitted_count=\"%d\" reasons=\"%s\" records_sha256=\"%x\" />", o.extra, strings.Join(reasons, ", "), digest))
		if notice != nil && len(actionable) > 0 {
			notice(fmt.Sprintf("[context] project instructions action=omitted summary: %d additional records; reasons=\"%s\" records_sha256=%x; repair=review the listed omission reasons", o.extra-o.counts[workspaceOutsideHome], strings.Join(actionable, ", "), digest))
		}
	}
	return notes
}
