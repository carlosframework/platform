package provision

import (
	"testing"
	"time"
)

// TestCopySinceTakesTheLaterBoundary: CopySince is the later of the last
// move's close and the last re-home outside a guarded move, and zero for a
// record with neither.
func TestCopySinceTakesTheLaterBoundary(t *testing.T) {
	late := time.Date(2026, 12, 10, 3, 0, 0, 0, time.UTC)
	early := late.Add(-24 * time.Hour)
	for name, c := range map[string]struct {
		lastMove, regionChanged time.Time
		want                    time.Time
	}{
		"neither":                 {want: time.Time{}},
		"last move only":          {lastMove: late, want: late},
		"re-home only":            {regionChanged: late, want: late},
		"last move after re-home": {lastMove: late, regionChanged: early, want: late},
		"re-home after last move": {lastMove: early, regionChanged: late, want: late},
	} {
		// A later CreatedAt is not a source: it changes the identity.
		rec := Record{CreatedAt: late.Add(time.Hour), RegionChangedAt: c.regionChanged}
		if !c.lastMove.IsZero() {
			rec.LastMove = &MoveOutcome{ID: "mv_1", Outcome: "done", At: c.lastMove}
		}
		if got := CopySince(rec); !got.Equal(c.want) {
			t.Errorf("%s: CopySince = %v, want %v", name, got, c.want)
		}
	}
}
