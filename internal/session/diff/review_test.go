package diff

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestReviewStreamsLargeCommonEnds(t *testing.T) {
	const n = 50000
	prefix := strings.Repeat("\n", n) + "p1\np2\np3\np4\np5\n"
	suffix := "s1\ns2\ns3\ns4\ns5\n" + strings.Repeat("\n", n)
	before := prefix + "old\n" + suffix
	after := prefix + "a\nb\n" + suffix
	var changes, contexts []string
	ok := WalkReview(context.Background(), before, after, func(kind, text string, line int) bool {
		changes = append(changes, fmt.Sprintf("%s %d %q", kind, line, text))
		return true
	}, func(run ContextRun, old, new int, pre, post, computed bool) bool {
		contexts = append(contexts, fmt.Sprintf("%d/%d %t/%t/%t %q %d %q", old, new, pre, post, computed, run.Head, run.Omitted, run.Tail))
		return true
	})
	wantChanges := []string{`deletion 50006 "old"`, `addition 50006 "a"`, `addition 50007 "b"`}
	wantContext := []string{`1/1 false/true/false [] 50000 ["p1" "p2" "p3" "p4" "p5"]`, `50007/50008 true/false/false ["s1" "s2" "s3" "s4" "s5"] 50000 []`}
	if !ok || !reflect.DeepEqual(changes, wantChanges) || !reflect.DeepEqual(contexts, wantContext) {
		t.Fatalf("changes %v, context %v", changes, contexts)
	}
}

func BenchmarkLargeReview(b *testing.B) {
	common := strings.Repeat("\n", 1<<20)
	old, next := common+"old\n"+common, common+"new\n"+common
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		WalkReview(context.Background(), old, next, func(string, string, int) bool { return true }, func(ContextRun, int, int, bool, bool, bool) bool { return true })
	}
}
