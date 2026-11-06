package activator

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestDemoClaimFreezeWakeAndOwner(t *testing.T) {
	a, backend, _, reg := testActivator(t, time.Hour)
	defer reg.Close()
	rt := testRoute("shop.example.com")
	rt.Status = "moving"
	rt.HoldOp = "demo-claim/operation"
	ctx := maintenanceContext(t, time.Second)
	_, err := a.FenceAndStopAs(ctx, rt.Host, 7, rt.HoldOp)
	if !errors.Is(err, ErrStopUnproven) || !a.Quiesced(rt.Host) || a.StopUncertain(rt.Host) {
		t.Fatalf("restart stop history: %v", err)
	}
	// The local fence refuses even an old ready route captured before freeze.
	stale := rt
	stale.Status = "ready"
	stale.HoldOp = ""
	if release, err := a.beginRequest(ctx, stale); err == nil {
		release()
		t.Fatal("fenced wake admitted")
	}
	if a.LiftFenceAs(rt.Host, 8, rt.HoldOp) || a.LiftFenceAs(rt.Host, 7, "other") {
		t.Fatal("foreign abort lifted fence")
	}
	if !a.LiftFenceAs(rt.Host, 7, rt.HoldOp) {
		t.Fatal("own abort failed")
	}
	// A fresh service has no memory fence; the persisted hold still refuses ticks.
	rr := httptest.NewRecorder()
	a.ServeScheduled(rr, httptest.NewRequest("GET", "http://shop.example.com/", nil), rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("held request dispatched") }))
	if rr.Code != 503 {
		t.Fatal("held scheduled wake", rr.Code)
	}
	if _, _, starts := backend.counts(); starts != 0 {
		t.Fatal("held source started")
	}
}
