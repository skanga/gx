package model

import "testing"

func TestRedactDiagnosticAlreadyMasked(t *testing.T) {
	const input = "bad credential Bearer **************; bearer **original; token=plain; password=***"
	const want = "bad credential Bearer **************; bearer [redacted]; token=[redacted]; password=***"
	if got := RedactDiagnostic(input); got != want {
		t.Fatalf("got %q", got)
	}
}
