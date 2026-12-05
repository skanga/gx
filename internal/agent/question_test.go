package agent

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestQuestionValidation(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"{}", "missing required array \"questions\""},
		{"{\"questions\":{}}", "\"questions\" must be an array"},
		{"{\"questions\":[]}", "provide 1 to 20 questions"},
		{"{\"questions\":[1]}", "question 1: must be an object with a \"question\" and \"options\""},
		{"{\"questions\":[{}]}", "question 1: requires a \"question\" string"},
		{"{\"questions\":[{\"question\":1}]}", "question 1: \"question\" must be a string"},
		{"{\"questions\":[{\"question\":\"  \",\"options\":[]}]}", "question 1: question text must not be empty"},
		{"{\"questions\":[{\"question\":\"Q?\"}]}", "question 1: requires an \"options\" array"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":1}]}", "question 1: \"options\" must be an array"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[]}]}", "question 1: provide 2 to 6 options"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[1,2]}]}", "question 1, option 1: must be an object with a \"label\""},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[{},{}]}]}", "question 1, option 1: requires a \"label\" string"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[{\"label\":1},{\"label\":\"No\"}]}]}", "question 1, option 1: \"label\" must be a string"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[{\"label\":\"\"},{\"label\":\"No\"}]}]}", "question 1, option 1: label must not be empty"},
		{"{\"questions\":[{\"question\":\"Q?\",\"options\":[{\"label\":\"Yes\"},{\"label\":\" yes \"}]}]}", "question 1, option 2: label repeats an earlier option; labels must be unique within a question"},
	} {
		var args map[string]any
		_ = json.Unmarshal([]byte(tc.raw), &args)
		_, err := parseQuestions(args)
		if err == nil || err.Error() != tc.want {
			t.Errorf("input %s: got %v, want %s", tc.raw, err, tc.want)
		}
	}
}

func TestQuestionTextAndCompositeArrays(t *testing.T) {
	rawOptions := `[{"label":"Other"},{"label":" Yes\n now ","description":" run\u0007\tnow\n\n    next " }]`
	encoded, _ := json.Marshal([]map[string]string{{"question": " 日\t本\r\nConfirm\u202e? ", "options": rawOptions}})
	batch, err := parseQuestions(map[string]any{"questions": string(encoded)})
	if err != nil {
		t.Fatal(err)
	}
	q := batch[0]
	if q.Text != "日  本\nConfirm\\u{202e}?" || len(q.Options) != 1 || q.Options[0].Label != "Yes now" || q.Options[0].Description != "run\\x07 now\n    next" {
		t.Fatalf("%#v", q)
	}
	for _, n := range []int{20, 21} {
		raw := "[" + strings.TrimSuffix(strings.Repeat(`{"question":"Q","options":[{"label":"A"},{"label":"B"}]},`, n), ",") + "]"
		batch, err := parseQuestions(map[string]any{"questions": raw})
		if n == 20 && (err != nil || len(batch) != 20) || n == 21 && err == nil {
			t.Fatalf("%d: %v", n, err)
		}
	}
}
