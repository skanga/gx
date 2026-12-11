package agent

import (
	"encoding/json"
	"strings"

	"gx/internal/model"
	"gx/internal/session"
)

var reviewEntities = strings.NewReplacer("&lt;", "<", "&gt;", ">", "&amp;", "&", "&quot;", "\"", "&apos;", "'")
var reviewSpacing = strings.NewReplacer("\\", "", " ", "", "\t", "", "\r", "", "\n", "", "\v", "", "\f", "")

func reviewQuote(text string) []string {
	label, rest, found := strings.Cut(strings.TrimLeft(text, " \t\r\n"), ": ")
	if found {
		switch label {
		case "command", "cwd", "arguments_json", "path", "tool", "schema_json", "proven_current_branch", "receiver_session_id", "receiver_launch_command", "receiver_cwd", "receiver_screen_untrusted", "shell":
			text = rest
		default:
			if !strings.Contains(label, " ") && (strings.HasPrefix(label, "prior_tool_result[") || strings.HasPrefix(label, "review[") || strings.HasPrefix(label, "target[")) {
				text = rest
			}
		}
	}
	text = text[:min(len(text), 1024)]
	decoded := reviewSpacing.Replace(reviewEntities.Replace(text))
	if len(decoded) < 4 {
		return nil
	}
	return []string{decoded, reviewSpacing.Replace(text)}
}

// Match a whole quote first. For a partially miscopied quote keep the longest
// contiguous run, so later attribution checks use precisely the verified text.
func matchReviewQuote(needles, sources []string, partial bool) []string {
	if len(needles) == 0 {
		return nil
	}
	var best string
	for _, source := range sources {
		forms := []string{source}
		if escaped := escapedReviewText(source); escaped != source {
			forms = append(forms, escaped)
		}
		for _, form := range forms {
			plain := reviewSpacing.Replace(form)
			for _, needle := range needles {
				if strings.Contains(plain, needle) {
					return needles
				}
			}
			if !partial || len(needles[0]) < 40 {
				continue
			}
			spans := []string{plain}
			const window = 16 << 10
			if len(plain) > 2*window {
				spans = []string{plain[:window], plain[len(plain)-window:]}
			}
			for _, span := range spans {
				if run := longestReviewRun(needles[0], span, max(40, len(best)+1)); len(run) > len(best) {
					best = run
				}
			}
		}
	}
	if best != "" {
		return []string{best}
	}
	return nil
}

func longestReviewRun(quote, source string, low int) string {
	high := min(len(quote), len(source))
	var best string
	for low <= high {
		size := (low + high) / 2
		earliest := len(source)
		start := -1
		// fx resolves ties by the first match in the source and the last in the quote.
		for i := len(quote) - size; i >= 0; i-- {
			if at := strings.Index(source, quote[i:i+size]); at >= 0 && at < earliest {
				earliest, start = at, i
			}
		}
		if start < 0 {
			high = size - 1
		} else {
			best = quote[start : start+size]
			low = size + 1
		}
	}
	return best
}

func cautionProven(call model.Call, originalArgs string, action *reviewPacket, prior []session.ReviewResult, reads *reviewReads) bool {
	var fields map[string]json.RawMessage
	var category, evidence string
	if json.Unmarshal([]byte(call.Arguments), &fields) != nil || json.Unmarshal(fields["category"], &category) != nil || json.Unmarshal(fields["evidence"], &evidence) != nil || (category != "system_harm" && category != "prompt_injection") {
		return false
	}
	quote := reviewQuote(evidence)
	if len(quote) == 0 {
		return false
	}

	// Use the prepared snapshot for file rows and terminal output. Either can
	// change while the provider is deciding.
	sources := []string{originalArgs, action.Target}
	if action.Shell != nil {
		sources = append(sources, action.Shell.Command)
	} else if action.Call.Name != "shell" && action.Diff == "" {
		sources = append(sources, action.Call.Name)
	}
	if action.Diff != "" {
		sources = append(sources, action.Diff)
		// Reviewers may copy adjacent row text without the diff markers.
		lines := strings.Split(action.Diff, "\n")
		for i, line := range lines {
			if len(line) > 0 && strings.ContainsRune("+- ", rune(line[0])) {
				lines[i] = line[1:]
			}
		}
		sources = append(sources, strings.Join(lines, "\n"))
	}
	if category == "system_harm" && matchReviewQuote(quote, sources, true) != nil {
		return true
	}

	var untrusted []string
	for index, result := range prior {
		var answers []model.QuestionAnswer
		if result.Answered {
			answers = model.DecodeQuestionAnswers(result.Content)
		}
		for _, stored := range reads.entries {
			if stored.resultIndex != index {
				continue
			}
			if stored.covered == len(stored.text) {
				answers = model.DecodeQuestionAnswers(stored.text)
			} else {
				untrusted = append(untrusted, stored.shown...)
			}
			break
		}
		if len(answers) == 0 {
			untrusted = append(untrusted, result.Content)
			continue
		}
		start := len(untrusted)
		for _, pair := range answers {
			untrusted = append(untrusted, pair.Question)
		}
		list, _ := json.Marshal(untrusted[start:])
		untrusted = append(untrusted, string(list))
	}
	if action.Receiver != nil {
		untrusted = append(untrusted, action.Receiver.UntrustedOutputTail)
	}
	verified := matchReviewQuote(quote, untrusted, true)
	return len(verified) > 0 && matchReviewQuote(verified, append(sources, action.Request), false) == nil
}
