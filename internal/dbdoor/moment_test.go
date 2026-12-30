package dbdoor

import (
	"errors"
	"os"
	"testing"
	"time"

	lsfile "github.com/benbjohnson/litestream/file"

	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/lease"
)

// The door's restore, its planner and the history it shows go by the one rule
// lease.TestRestoreToAMoment asks of the agent's restore: the same replicas,
// the same moments, the same rows.
func TestAMomentIsOneRule(t *testing.T) {
	for _, tc := range dbdoortest.AllMoments(t) {
		t.Run(tc.Name, func(t *testing.T) {
			t.Parallel()
			rd := lsfile.NewReplicaClient(tc.Dir)
			_, from, known, err := PositionAndHistory(t.Context(), rd, 1000)
			if err != nil || !known {
				t.Fatal(known, err)
			}
			var bh *BeforeHistoryError
			if _, err := PlanFrom(t.Context(), rd, from); err != nil {
				t.Errorf("the history starts %v, and a restore to it says %v", from, err)
			}
			if _, err := PlanFrom(t.Context(), rd, from.Add(-time.Second)); !errors.As(err, &bh) || !bh.Oldest.Equal(from) {
				t.Errorf("a second before the history at %v: %v", from, err)
			}
			for _, m := range tc.Of {
				at := m.At.Sub(dbdoortest.Day)
				got, rerr := RestoreAsOf(t.Context(), NewClient(newTestDoor(t, tc.Dir).do), t.TempDir(), m.At)
				if rerr == nil {
					defer os.RemoveAll(got.Dir)
				}
				plan, perr := PlanFrom(t.Context(), rd, m.At)
				for who, err := range map[string]error{"the restore": rerr, "the plan": perr} {
					switch {
					case m.Rows == dbdoortest.None && !errors.As(err, &bh):
						t.Errorf("%s at %v: %v, want before the history", who, at, err)
					case m.Rows == dbdoortest.Gap && !errors.Is(err, lease.ErrChainGap):
						t.Errorf("%s at %v: %v, want a gap", who, at, err)
					case m.Rows > 0 && err != nil:
						t.Errorf("%s at %v: %v", who, at, err)
					}
				}
				if m.Rows <= 0 || rerr != nil || perr != nil {
					continue
				}
				if rows := countRows(t, got.Path); rows != m.Rows || plan.TXID != got.TXID {
					t.Errorf("%v: %d rows at %d, want %d; the plan ends at %d", at, rows, got.TXID, m.Rows, plan.TXID)
				}
				if got.MayStopShort != m.Short || plan.MayStopShort != m.Short {
					t.Errorf("%v: may stop short %v; the restore says %v, the plan %v", at, m.Short, got.MayStopShort, plan.MayStopShort)
				}
			}
		})
	}
}
