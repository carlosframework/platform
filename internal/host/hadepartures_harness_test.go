package host

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/schedule"
)

func departureTickHandler(lifetime context.Context, runner *schedule.Runner) http.HandlerFunc {
	return func(_ http.ResponseWriter, _ *http.Request) {
		runner.Tick(lifetime)
	}
}

type departureTickDelivery struct {
	entered chan context.Context
	resume  chan struct{}
}

func (d departureTickDelivery) Deliver(ctx context.Context, _ registry.Route, _ *http.Request) (int, error) {
	d.entered <- ctx
	<-d.resume
	return http.StatusOK, ctx.Err()
}

func TestHADepartureHarnessTickLifetime(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	const host = "shop.example.com"
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", App: "shop", Account: "bab", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := reg.UpsertTimer(registry.Timer{Host: host, Name: "reminder", Kind: "once", Spec: "at 1", Path: "/remind", NextAt: 1, DueAt: 1}); err != nil {
		t.Fatal(err)
	}
	delivery := departureTickDelivery{entered: make(chan context.Context, 1), resume: make(chan struct{})}
	finished := make(chan struct{})
	runner := &schedule.Runner{Reg: reg, Deliver: delivery, Now: func() time.Time { return now }, Token: func(string) (string, error) { return "fixture", nil }, Report: func(registry.Route, schedule.Status) { close(finished) }}
	lifetime, stop := context.WithCancel(t.Context())
	defer stop()
	request, cancel := context.WithCancel(t.Context())
	defer cancel()
	departureTickHandler(lifetime, runner).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/tick", nil).WithContext(request))
	var call context.Context
	select {
	case call = <-delivery.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery did not enter")
	}
	cancel()
	if call.Err() != nil {
		t.Error("admin request completion cancelled scheduled delivery:", call.Err())
	}
	close(delivery.resume)
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("delivery did not finish")
	}
	timer, err := reg.GetTimer(host, "reminder")
	if err != nil || timer == nil || timer.NextAt != 0 || timer.LastStatus != "200" {
		t.Fatalf("delivery not durably completed: %+v, %v", timer, err)
	}
}
