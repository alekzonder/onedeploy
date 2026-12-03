package planner

import "testing"

func TestRollbackSourceRoundTrip(t *testing.T) {
	for _, n := range []int{1, 40, 1234} {
		if got, ok := RollbackOf(RollbackSource(n)); !ok || got != n {
			t.Errorf("RollbackOf(RollbackSource(%d)) = %d, %v", n, got, ok)
		}
	}
	for _, s := range []string{"", "manual", "release 3", "retry", "rollback to ", "rollback to 0", "rollback to -1", "rollback to 07", "rollback to 3x", "rollback to  3"} {
		if n, ok := RollbackOf(s); ok {
			t.Errorf("RollbackOf(%q) = %d, true", s, n)
		}
	}
}
