package usage

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/carlosframework/platform/internal/release"
)

func TestGetStatementRoundTrip(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	want := Statement{V: 1, Account: "abc", Month: "2026-10", Meters: map[string]float64{MeterInstanceHours: 12.5}, CoveredDays: 3, DaysInMonth: 31}
	if err := UpsertStatement(ctx, s, want); err != nil {
		t.Fatal(err)
	}
	got, err := GetStatement(ctx, s, "abc", "2026-10")
	if err != nil || got.Meters[MeterInstanceHours] != 12.5 || got.Account != "abc" || got.Month != "2026-10" {
		t.Fatalf("GetStatement = %+v, %v", got, err)
	}
	if _, err := GetStatement(ctx, s, "abc", "2026-09"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing month = %v, want os.ErrNotExist", err)
	}
}
