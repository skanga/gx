package model

import "encoding/json"

const QuestionCancelled = "(user cancelled the question)"

type QuestionAnswer struct {
	Question string `json:"question"`
	Answer   string `json:"answer"`
}

// DecodeQuestionAnswers accepts only complete batches with both string fields on every row.
func DecodeQuestionAnswers(result string) []QuestionAnswer {
	var rows []map[string]json.RawMessage
	if json.Unmarshal([]byte(result), &rows) != nil || len(rows) < 1 || len(rows) > 20 {
		return nil
	}
	batch := make([]QuestionAnswer, len(rows))
	for i, row := range rows {
		q, a := row["question"], row["answer"]
		if len(q) == 0 || q[0] != '"' || len(a) == 0 || a[0] != '"' {
			return nil
		}
		if json.Unmarshal(q, &batch[i].Question) != nil || json.Unmarshal(a, &batch[i].Answer) != nil {
			return nil
		}
	}
	return batch
}
