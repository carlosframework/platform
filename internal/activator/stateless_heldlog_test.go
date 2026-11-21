package activator

import (
	"context"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/replicas"
)

// residentRows lists one row as the box's always-on instances.
type residentRows struct{ rows *routeRows }

func (r residentRows) ResidentInstances() ([]registry.Route, error) {
	r.rows.mu.Lock()
	defer r.rows.mu.Unlock()
	var out []registry.Route
	for _, rt := range r.rows.rows {
		out = append(out, rt)
	}
	return out, nil
}

// TestReplicaHeldAttemptLogsOncePerChange is the carried-over #511 F11 log
// fix: an always-on start that meets a held release attempt, one this box
// knows never started, is retried on every tick with no backoff. Ten such
// attempts write one "starting it" line, one journal line for the held
// attempt and one member event, not ten of each. A change of attempt, or
// of the error's class, is said again; the retries stay without backoff.
func TestReplicaHeldAttemptLogsOncePerChange(t *testing.T) {
	r := newWakeRelRig(t)
	store := wireStatelessRig(r)
	memoryMarks(r.a)
	r.rt.Hibernate = false
	r.routes.set(r.rt)
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Token: 1})
	r.a.residentLister = residentRows{r.routes}
	r.a.residentJitter = func() float64 { return 0 }
	facts, err := r.a.cfg.ReplicaRecord(context.Background(), r.rt)
	if err != nil {
		t.Fatal(err)
	}
	identity := facts.Identity
	hold := func(id, phase string) {
		store.mu.Lock()
		store.d = &replicas.Deploy{ID: id, Incarnation: identity.Incarnation, Target: replicas.Build{Version: r.next.Version, Digest: "canonical"}, Phase: phase}
		store.mu.Unlock()
		if err := r.a.MarkReplicaRelease(identity, replicas.ReleaseMark{ID: id, Closed: true}); err != nil {
			t.Fatal(err)
		}
	}
	logs := captureLog(t)
	count := func() (starting, held, events int) {
		for _, line := range strings.Split(logs.String(), "\n") {
			if !strings.Contains(line, r.rt.Host) {
				continue
			}
			if strings.Contains(line, "starting it") {
				starting++
			}
			if strings.Contains(line, "held by release attempt") {
				held++
			}
		}
		for _, msg := range r.sink.msgs() {
			if strings.Contains(msg, "release") {
				events++
			}
		}
		return
	}
	attempts := func(n int) {
		t.Helper()
		for i := 0; i < n; i++ {
			tickSettled(t, r.a)
			if r.a.hasEntry(r.rt.Host) {
				t.Fatal("a held attempt started the instance")
			}
			if d := retryIn(r.a, r.clk, r.rt.Host); d > 0 {
				t.Fatalf("held attempt backed off by %s", d)
			}
		}
	}
	hold("deploy-a", "unknown")
	attempts(10)
	if s, h, e := count(); s != 1 || h != 1 || e != 1 {
		t.Fatalf("ten attempts against one held attempt: starting=%d held=%d events=%d, want 1 each\n%s", s, h, e, logs)
	}
	// Another attempt, same class: said again, once.
	hold("deploy-b", "unknown")
	attempts(10)
	if s, h, e := count(); s != 1 || h != 2 || e != 2 {
		t.Fatalf("changed attempt: starting=%d held=%d events=%d, want 1/2/2\n%s", s, h, e, logs)
	}
	// The same attempt, another class (its release failed): said again.
	hold("deploy-b", "failed")
	attempts(10)
	if s, h, e := count(); s != 1 || h != 3 || e != 3 {
		t.Fatalf("changed class: starting=%d held=%d events=%d, want 1/3/3\n%s", s, h, e, logs)
	}
	if n := len(r.b.releaseStarts()); n != 0 {
		t.Fatalf("held attempts ran %d release commands", n)
	}
}
