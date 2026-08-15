package usage

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestUpsertStatementBoxHoursDeltaRoundTrips(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()

	// Create initial statement with MeterBoxHours and another meter
	st := Statement{
		V:           1,
		Account:     "bab",
		Month:       "2026-08",
		Meters:      map[string]float64{MeterBoxHours: 24.5, MeterEgressGB: 1.5},
		CoveredDays: 10,
		DaysInMonth: 31,
		UpdatedAt:   time.Date(2026, 8, 11, 0, 0, 0, 0, time.UTC),
	}
	if err := UpsertStatement(ctx, s, st); err != nil {
		t.Fatal(err)
	}

	// Update with a delta on MeterBoxHours
	st.Meters[MeterBoxHours] = 48.0
	st.CoveredDays = 11
	if err := UpsertStatement(ctx, s, st); err != nil {
		t.Fatal(err)
	}

	// Verify it round-tripped correctly
	raw, _, _ := s.Get(ctx, StatementKey("bab", "2026-08"))
	var got Statement
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got.Meters[MeterBoxHours] != 48.0 || got.Meters[MeterEgressGB] != 1.5 || got.CoveredDays != 11 {
		t.Fatalf("statement = %+v", got)
	}
}
