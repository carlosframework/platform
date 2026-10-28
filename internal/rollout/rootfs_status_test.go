package rollout

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/status"
)

// Rootfs apps Plan 3, Group W, Task W3: the box's rollout report carries each
// rootfs instance's worker states, as the activator reports them [pf W3.2].

func TestRolloutReportCarriesWorkers(t *testing.T) {
	h := newHarness(t, "shop", "bin", "bare")
	h.pass()
	// The activator answers out of order; a binary host and a rootfs host
	// with no declared workers answer none.
	h.act.setWorkers("shop", []activator.WorkerReport{
		{Name: "queue", State: activator.WorkerCrashLoop, Restarts: 7},
		{Name: "mailer", State: activator.WorkerRunning},
		{Name: "cron", State: activator.WorkerRestarting, Restarts: 2},
	})
	r := h.m.Status()
	want := []status.WorkerState{
		{Name: "cron", State: "restarting", Restarts: 2},
		{Name: "mailer", State: "running"},
		{Name: "queue", State: "crash-loop", Restarts: 7},
	}
	got := r.Hosts["shop"].Workers
	if len(got) != len(want) {
		t.Fatalf("shop workers = %+v, want %+v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("shop workers[%d] = %+v, want %+v (all: %+v)", i, got[i], want[i], got)
		}
	}
	for _, host := range []string{"bin", "bare"} {
		hr := r.Hosts[host]
		if hr.Workers != nil {
			t.Fatalf("%s workers = %+v, want none", host, hr.Workers)
		}
		b, err := json.Marshal(hr)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), `"workers"`) {
			t.Fatalf("%s JSON = %s, want no workers key", host, b)
		}
	}
	b, err := json.Marshal(r.Hosts["shop"])
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"workers":[{"name":"cron","state":"restarting","restarts":2},{"name":"mailer","state":"running"},`) {
		t.Fatalf("shop JSON = %s, want the workers in Plan 4's shape", b)
	}
	// The activator is asked once per host.
	if n := h.act.workerAsks("shop"); n != 1 {
		t.Fatalf("RootfsWorkers asked %d times for shop in one report, want 1", n)
	}
}

func TestRolloutReportAsksWorkersWithoutLocks(t *testing.T) {
	h := newHarness(t, "shop", "bin")
	h.pass()
	h.act.setWorkers("shop", []activator.WorkerReport{{Name: "mailer", State: activator.WorkerRunning}})
	h.m.mu.Lock()
	scheds := make([]*scheduler, 0, len(h.m.apps))
	for _, s := range h.m.apps {
		scheds = append(scheds, s)
	}
	h.m.mu.Unlock()
	if len(scheds) == 0 {
		t.Fatal("the pass built no scheduler")
	}
	// The ask must find the Manager's and every scheduler's lock free; the
	// probe fails the test (never deadlocks) when it does not.
	lp := &lockProbe{m: h.m, scheds: scheds, t: t, asked: map[string]*atomic.Int64{"RootfsWorkers": {}}}
	h.probe.onWorkersAsk(lp.check)
	defer h.probe.onWorkersAsk(nil)
	r := h.m.Status()
	if lp.asked["RootfsWorkers"].Load() == 0 {
		t.Fatal("Status never asked RootfsWorkers")
	}
	if len(r.Hosts["shop"].Workers) != 1 {
		t.Fatalf("shop workers = %+v, want the one the activator answered", r.Hosts["shop"].Workers)
	}
}
