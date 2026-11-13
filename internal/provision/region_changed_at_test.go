package provision

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

// RegionChangedAt (member backups slice 2b, B-1): the two writes that
// change Region outside a guarded move, the legacy move's cut and
// placement's SetRecordRegion, stamp it; nothing else does, and a record
// without it reads and writes as before.

func regionChangedFixture(t *testing.T) (context.Context, *release.DirStore, func() Record) {
	t.Helper()
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	rec := Record{Schema: 1, Host: "a.go.example.com", Slug: "a", App: "app", Account: "bab",
		Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}
	if err := CreateRecord(ctx, s, rec); err != nil {
		t.Fatal(err)
	}
	return ctx, s, func() Record {
		t.Helper()
		got, err := GetRecord(ctx, s, "bab", "app", "a.go.example.com")
		if err != nil {
			t.Fatal(err)
		}
		return *got
	}
}

func requireStampedBetween(t *testing.T, what string, got, before, after time.Time) {
	t.Helper()
	if got.Before(before) || got.After(after) || got.Location() != time.UTC {
		t.Fatalf("%s: RegionChangedAt = %v, want a UTC time in [%v, %v]", what, got, before, after)
	}
}

func TestRegionChangedAtAbsentByDefault(t *testing.T) {
	_, s, read := regionChangedFixture(t)
	raw, _, err := s.Get(context.Background(), RecordKey("bab", "app", "a.go.example.com"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "region_changed_at") {
		t.Fatalf("a record never re-homed carries the field: %s", raw)
	}
	if got := read(); !got.RegionChangedAt.IsZero() {
		t.Fatalf("decoded RegionChangedAt = %v, want zero", got.RegionChangedAt)
	}
	rec, err := DecodeRecord([]byte(`{"schema":1,"host":"a.go.example.com","slug":"a","app":"app","account":"bab","region":"ie","channel":"stable","created_at":"2026-09-01T08:00:00Z"}`))
	if err != nil || !rec.RegionChangedAt.IsZero() {
		t.Fatalf("an older record: %v, RegionChangedAt %v", err, rec.RegionChangedAt)
	}
}

func TestSetRecordRegionStampsRegionChangedAt(t *testing.T) {
	ctx, s, read := regionChangedFixture(t)
	if err := SetRecordRegion(ctx, s, "bab", "app", "a.go.example.com", "ie"); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.RegionChangedAt.IsZero() {
		t.Fatalf("the same region stamped RegionChangedAt %v", got.RegionChangedAt)
	}
	before := time.Now().UTC()
	if err := SetRecordRegion(ctx, s, "bab", "app", "a.go.example.com", "uk"); err != nil {
		t.Fatal(err)
	}
	got := read()
	requireStampedBetween(t, "ie to uk", got.RegionChangedAt, before, time.Now().UTC())
	if got.Region != "uk" || got.LastMove != nil {
		t.Fatalf("after the re-home: region %q, last move %+v", got.Region, got.LastMove)
	}
	stamped := got.RegionChangedAt
	if err := SetRecordRegion(ctx, s, "bab", "app", "a.go.example.com", "uk"); err != nil {
		t.Fatal(err)
	}
	if got := read(); !got.RegionChangedAt.Equal(stamped) {
		t.Fatalf("a same-region write moved RegionChangedAt %v -> %v", stamped, got.RegionChangedAt)
	}
}

func TestMoveCompleteStampsRegionChangedAt(t *testing.T) {
	ctx, s, read := regionChangedFixture(t)
	mv := func(mut func(*Record) error) {
		t.Helper()
		if _, err := SetRecordMove(ctx, s, "bab", "app", "a.go.example.com", mut); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now()
	mv(MoveRequest("uk", now))
	mv(MovePromoteReady(now))
	mv(MoveMarkCutting())
	if got := read(); !got.RegionChangedAt.IsZero() {
		t.Fatalf("stamped before the cut: %v", got.RegionChangedAt)
	}
	before := time.Now().UTC()
	mv(MoveComplete())
	got := read()
	requireStampedBetween(t, "the legacy cut", got.RegionChangedAt, before, time.Now().UTC())
	if got.Region != "uk" || got.Move != nil || got.LastMove != nil {
		t.Fatalf("after the cut: region %q, move %+v, last move %+v", got.Region, got.Move, got.LastMove)
	}
}
