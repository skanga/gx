package workspace

import "testing"

func TestContextLimitDecimalSeparators(t *testing.T) {
	var limits ContextLimits
	for _, raw := range []string{"1_024", "01__024", "1024"} {
		if err := limits.Set("skill_chunk_bytes=" + raw); err != nil {
			t.Fatalf("%q: %v", raw, err)
		}
		if got, _ := limits.Resolve(skillChunk, 0); got != 1024 {
			t.Fatalf("%q resolved to %d", raw, got)
		}
	}
	for _, raw := range []string{"_1024", "1024_", "_", "1_x", "+1_024", "0x4_00", "18_446_744_073_709_551_616"} {
		if err := limits.Set("skill_chunk_bytes=" + raw); err == nil {
			t.Errorf("accepted invalid value %q", raw)
		}
	}
}
