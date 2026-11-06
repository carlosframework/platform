// The dead-holder guard test (region HA P1b-2 follow-up): the real
// activator, through the real edge, against a holder that served and then
// went away while its lease and this box's cache entry stay live. It is
// package edge_test because the activator imports internal/edge; the scene
// comes from forwardha_export_test.go.
package edge_test

import (
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
)

const unreachableBody = "instance is waking elsewhere; retry shortly\n"

func TestDeadHolderGuardRealWiring(t *testing.T) {
	for _, c := range []struct {
		name       string
		blackholed bool
	}{{"refused", false}, {"blackholed", true}} {
		t.Run(c.name, func(t *testing.T) { deadHolderGuard(t, c.blackholed) })
	}
}

func deadHolderGuard(t *testing.T, blackholed bool) {
	fx := locktest.NewLockFixture(t)
	prefix := activator.HibernatePrefix("", edge.HAForwardHost)
	lockGets := func() int {
		n := 0
		for _, r := range fx.Requests() {
			if r == "GET "+prefix+"/lock.json" {
				n++
			}
		}
		return n
	}
	body, err := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: time.Now().Add(10 * time.Minute).UTC(),
		Owner: "box/v1;ref=" + edge.HAForwardHolder + ";iid=i-b;pid=7;ha=1"})
	if err != nil {
		t.Fatal(err)
	}
	fx.PutLock(prefix, body)
	cfg := activator.Config{Bucket: fx.Bucket, Idle: time.Hour,
		Self: func() hafresh.Self { return hafresh.Self{Ref: "annie", IID: "i-a"} }}
	svc := activator.New(cfg, &activator.ExecBackend{ServedPools: (provision.ReconcileConfig{}).ServedPools, Cfg: cfg}, nil)
	x := edge.NewHAForwardScene(t, svc)

	// The holder serves one forward.
	if status, _, got, err := x.Get("/"); err != nil || status != 200 || got != "betty|"+edge.HAForwardHost+"|/" {
		t.Fatalf("the first forward: %d %q %v, want betty's 200", status, got, err)
	}
	if x.Dials() != 1 || lockGets() != 1 {
		t.Fatalf("the first forward: %d dials and %d lock reads, want 1 and 1", x.Dials(), lockGets())
	}

	// The holder goes away; its lease and the cache entry stay live.
	x.HolderDown(blackholed)
	dials, reads := x.Dials(), lockGets()
	var wg sync.WaitGroup
	type answer struct {
		status      int
		retry, body string
		err         error
	}
	answers := make([]answer, 20)
	for i := range answers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var a answer
			a.status, a.retry, a.body, a.err = x.Get("/")
			answers[i] = a
		}()
	}
	wg.Wait()
	for i, a := range answers {
		if a.err != nil || a.status != 503 || a.retry != "10" || a.body != unreachableBody {
			t.Fatalf("request %d: %d Retry-After %q %q %v, want 503, 10", i, a.status, a.retry, a.body, a.err)
		}
	}
	if n, m := x.Dials()-dials, lockGets()-reads; n != 1 || m > 1 {
		t.Fatalf("20 concurrent requests for a gone holder: %d dials and %d lock reads, want 1 dial and at most 1 N-HA15 read", n, m)
	}

	// N-HA15 spends one shared re-read, during the burst or afterward.
	// The rest of the window has no reads or dials.
	dials = x.Dials()
	start := time.Now()
	for i := range 10 {
		status, retry, got, err := x.Get("/")
		if err != nil || status != 503 || retry != "10" || got != unreachableBody {
			t.Fatalf("sequential request %d: %d Retry-After %q %q %v", i, status, retry, got, err)
		}
	}
	if took := time.Since(start); took >= 10*time.Second {
		t.Fatalf("the sequential requests took %v, past the window", took)
	}
	if n, m := x.Dials()-dials, lockGets()-reads; n != 0 || m != 1 {
		t.Fatalf("sequential requests within the window: %d dials and %d lock reads, want 0 dials and 1 shared N-HA15 read", n, m)
	}
}
