package host

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/metrics"
)

func TestHADepartureTelemetry(t *testing.T) {
	x := newScanRig(t, 1)
	x.c.telemetry.transfer(x.c, x.inv.Records[0], x.d, "adopted", 25*time.Millisecond)
	got, err := x.c.Metrics(t.Context())
	if err != nil || got.Transfers != 1 || got.TransferLatencyMS != 25 || got.Pending != 1 || got.OldestPendingSeconds < 3600 {
		t.Fatalf("metrics %+v %v", got, err)
	}
	if got.Started || got.Running {
		t.Fatal("unstarted consumer healthy")
	}
	x.c.cfg.Logf = func(f string, args ...any) {
		if strings.Contains(f, "Recovered duties") {
			d, _ := x.r.Departure(t.Context(), x.d.ID)
			if d.Phase != "complete" {
				t.Error("C4 before durable completion")
			}
		}
	}
	x.pass(t)
	x.pass(t)
	got, err = x.c.Metrics(t.Context())
	if err != nil || got.Pending != 0 || got.Completions != 1 {
		t.Fatalf("completed %+v %v", got, err)
	}
	// An existing sample/flush must preserve the additive departure fields.
	sm := &sampler{backfilled: true, buf: []metrics.Sample{{At: x.now, HADepartures: &got}}}
	if err = metricsFlush(context.Background(), x.store, "self", sm, x.now); err != nil {
		t.Fatal(err)
	}
	raw, _, err := x.store.Get(t.Context(), metrics.RawKey("self", metrics.HourOf(x.now)))
	if err != nil || !strings.Contains(string(raw), `"ha_departures"`) {
		t.Fatalf("flush: %s %v", raw, err)
	}
}
func TestHADeparturePermissionFaultOnce(t *testing.T) {
	x := newScanRig(t, 0)
	notices := 0
	x.c.cfg.Logf = func(f string, args ...any) {
		if strings.Contains(f, "ha_departure_permission_fault") {
			notices++
		}
	}
	for _, code := range []string{"permission_new", "permission", "permission"} {
		x.now = x.now.Add(2 * time.Hour)
		if err := x.c.retryScan(t.Context(), x.d, nil, code, true); err != nil {
			t.Fatal(err)
		}
	}
	if notices != 1 {
		t.Fatalf("permission fault repeated without a new durable fault generation: %d", notices)
	}
}

func TestHADepartureOldestSurvivesReobservation(t *testing.T) {
	x := newScanRig(t, 0)
	if err := x.r.ReobserveDeparture(t.Context(), x.d.ID, x.now); err != nil {
		t.Fatal(err)
	}
	got, err := x.c.Metrics(t.Context())
	if err != nil || got.OldestPendingSeconds < 3600 {
		t.Fatalf("restart erased pending age: %+v %v", got, err)
	}
}
