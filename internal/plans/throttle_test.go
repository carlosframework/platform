package plans

import (
	"context"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
)

func TestThrottleActive(t *testing.T) {
	now := time.Date(2026, 10, 25, 12, 0, 0, 0, time.UTC)
	until := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var none *Throttle
	if none.Active(now) {
		t.Error("nil throttle active")
	}
	if !(&Throttle{Bandwidth: true, Until: until}).Active(now) {
		t.Error("bandwidth throttle before Until not active")
	}
	if (&Throttle{Awake: true, Until: until}).Active(until) {
		t.Error("throttle active at Until")
	}
	if (&Throttle{Until: until}).Active(now) {
		t.Error("throttle with neither flag active")
	}
}

func TestRecordRoundTripsThrottle(t *testing.T) {
	ctx := context.Background()
	s := release.NewDirStore(t.TempDir())
	until := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	rec := &Record{Account: "abc", CatalogID: "c", Plan: "free", Source: "default", Revision: 1,
		Throttle: &Throttle{Awake: true, Until: until}}
	if _, err := PutLimits(ctx, s, rec, ""); err != nil {
		t.Fatal(err)
	}
	got, _, err := GetLimits(ctx, s, "abc")
	if err != nil || got.Throttle == nil || !got.Throttle.Awake || got.Throttle.Bandwidth || !got.Throttle.Until.Equal(until) {
		t.Fatalf("round trip = %+v, %v", got, err)
	}
	plain, err := ParseLimits([]byte(`{"schema":1,"account":"abc","catalog_id":"c","plan":"free","source":"default","revision":1,"limits":{}}`), "abc")
	if err != nil || plain.Throttle != nil {
		t.Fatalf("record without throttle = %+v, %v", plain, err)
	}
}
