package registry

import "testing"

func TestHAAdoptionPhaseGuard(t *testing.T) {
	for _, tc := range []struct {
		from, to   string
		generation int64
		want       bool
	}{
		{"imported_pending_authority", "adopted", 2, false},
		{"imported_pending_authority", "acquiring", 2, true},
		{"acquiring", "acquired", 2, true},
		{"acquired", "marker_pending", 2, true},
		{"marker_pending", "adopted", 2, true},
		{"marker_pending", "adopted", 1, false},
		{"adopted", "acquiring", 3, false},
	} {
		if got := ValidHAAdoptionTransition(tc.from, HAAdoption{Phase: tc.to, LockGeneration: 1, AcquiredGeneration: tc.generation}); got != tc.want {
			t.Errorf("%s -> %s generation=%d: %v", tc.from, tc.to, tc.generation, got)
		}
	}
}
