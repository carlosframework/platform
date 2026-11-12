package edge

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
)

// retireDo sends method with body for host to the hub. No t.Fatal: it may
// run off the test's goroutine, so a failed request is a result with code
// 0 and the error as its text.
func retireDo(srvURL, host, method, body string) drainResult {
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, srvURL+"/", rd)
	if err != nil {
		return drainResult{method, body, 0, err.Error()}
	}
	req.Host = host
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		return drainResult{method, body, 0, err.Error()}
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	return drainResult{method, body, resp.StatusCode, string(b)}
}

// retireLoad is GET and POST load on shop.example.com through the hub:
// workers each alternate the method, every POST with its own body.
type retireLoad struct {
	stop chan struct{}
	wg   sync.WaitGroup
	mu   sync.Mutex
	res  []drainResult
}

func startRetireLoad(srvURL string, workers int) *retireLoad {
	l := &retireLoad{stop: make(chan struct{})}
	for w := 0; w < workers; w++ {
		l.wg.Add(1)
		go func(w int) {
			defer l.wg.Done()
			for i := 0; ; i++ {
				select {
				case <-l.stop:
					return
				default:
				}
				method, body := "GET", ""
				if (w+i)%2 == 0 {
					method, body = "POST", fmt.Sprintf("w%d-%d", w, i)
				}
				res := retireDo(srvURL, "shop.example.com", method, body)
				l.mu.Lock()
				l.res = append(l.res, res)
				l.mu.Unlock()
				time.Sleep(2 * time.Millisecond)
			}
		}(w)
	}
	return l
}

// count is how many requests of the load have finished.
func (l *retireLoad) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.res)
}

// more waits for n more of the load's requests to finish.
func (l *retireLoad) more(t *testing.T, what string, n int) {
	t.Helper()
	base := l.count()
	replicaAwait(t, what, func() bool { return l.count() >= base+n })
}

func (l *retireLoad) end() []drainResult {
	close(l.stop)
	l.wg.Wait()
	return l.res
}

// checkServed fails t for every result that is not a 200 with the
// echoing copy's answer from one of boxes.
func checkServed(t *testing.T, phase string, res []drainResult, boxes ...string) (posts, gets int) {
	t.Helper()
	for _, r := range res {
		ok := r.code == http.StatusOK
		if ok {
			ok = false
			for _, b := range boxes {
				if r.got == b+" "+r.method+" "+r.body {
					ok = true
				}
			}
		}
		if !ok {
			t.Errorf("%s: %s %q: %d %q, want 200 from %v", phase, r.method, r.body, r.code, r.got, boxes)
		}
		if r.method == "POST" {
			posts++
		} else {
			gets++
		}
	}
	return posts, gets
}

// retireBox00 makes box-00's two-copy row the one provisioning holds
// (Provisioned) and returns it; retire then drops it the way the box's
// provisioning pass does when its copy retires (reconcile.go:
// DeleteReplicaAssignment, "removed retired instance route ... (record
// gone)"), and the box's registry poll reloads its edge.
func retireBox00(t *testing.T, b0 *replicaDrainBox) (retire func()) {
	t.Helper()
	reg := b0.edge.reg
	row, err := reg.Get("shop.example.com")
	if err != nil {
		t.Fatal(err)
	}
	row.Provisioned = true
	if err := reg.Upsert(*row); err != nil {
		t.Fatal(err)
	}
	if err := b0.edge.Reload(); err != nil {
		t.Fatal(err)
	}
	if !ManyCopies(*row) {
		t.Fatalf("box-00's row is not a two-copy set: %+v", *row)
	}
	held := *row
	return func() {
		t.Helper()
		deleted, err := reg.DeleteReplicaAssignment(held)
		if err != nil || !deleted {
			t.Fatalf("retire box-00's copy: deleted %v, %v", deleted, err)
		}
		if err := b0.edge.Reload(); err != nil {
			t.Fatal(err)
		}
		if _, ok := b0.edge.current()["shop.example.com"]; ok {
			t.Fatal("box-00 still serves shop.example.com after its copy retired")
		}
	}
}

// tickUntil steps the hub's probe clock a second at a time until cond
// holds, letting the probes each tick starts finish before the next tick
// could time them out (relive's three back-to-back ticks can, under -race).
func tickUntil(t *testing.T, r *drainRig, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("timed out: " + what)
		}
		r.clock.advance(time.Second)
		time.Sleep(5 * time.Millisecond)
		for settle := time.Now().Add(time.Second); time.Now().Before(settle); time.Sleep(time.Millisecond) {
			r.clock.mu.Lock()
			idle := r.clock.started == r.clock.completed
			r.clock.mu.Unlock()
			if idle {
				break
			}
		}
	}
}

// reliveSteady brings box-00's copy back into the hub's live set after a
// refusal ejected it, as relive does.
func reliveSteady(t *testing.T, r *drainRig) {
	t.Helper()
	tickUntil(t, r, "both copies live again", func() bool { return len(r.edge.replicaProbes.Live("shop.example.com")) == 2 })
}

// TestReplicaRetiredCopyServedBySurvivor is #511 R28's witness, drill 4's
// scale-down from two copies to one through the real hub and box wiring
// (a hub Edge and TunnelHub, fleet credentials from the registry, the
// production tunnel loop, box Edges, box-00's instance through the real
// appSocketProxy): under GET and POST load, box-00 drops its row the way
// its provisioning pass does when its copy retires, while the hub still
// lists box-00 in the set (its prober still finds the copy healthy: the
// worst case, longer than a real probe of a host the box no longer
// serves). Every late request the hub sends box-00, GETs and POSTs, is
// refused unprocessed and served by box-01; then the hub rewrites the set
// to box-01 alone under the same load. Zero failures throughout, and
// box-00's app sees none of the late requests.
//
// Without the refusal box-00 answers them 404 "unknown host", as drill
// 4's 14 POSTs got.
func TestReplicaRetiredCopyServedBySurvivor(t *testing.T) {
	genAct := newReplicaGenActivator()
	r := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: genAct})
	b0, b1 := r.boxes[0], r.boxes[1]
	retire := retireBox00(t, b0)

	// Load on both copies, then box-00's copy retires under it.
	load := startRetireLoad(r.url, 4)
	replicaAwait(t, "both copies serving the load", func() bool { return b0.backend.Load() > 0 && b1.backend.Load() > 0 })
	retire()
	if !b0.edge.retired.retiring("shop.example.com") {
		t.Fatal("box-00 did not record its copy as retiring")
	}
	load.more(t, "load across the retirement", 40)
	across := load.end()
	// Requests box-00 took before its row went may finish there.
	checkServed(t, "load across the retirement", across, "box-00", "box-01")
	// The activator retires the instance (RetireExcept): its app stops.
	genAct.app.stop()
	appAfter := b0.backend.Load()

	// The hub keeps sending box-00 requests: every time its copy comes
	// back into the live set (two passing probes), the next request of a
	// pair goes to it. Each is refused, and box-01 serves it.
	for wave := 0; wave < 3; wave++ {
		for _, method := range []string{"POST", "GET"} {
			reliveSteady(t, r)
			reached, posts := b0.reached.Load(), b0.reachedPost.Load()
			var pair []drainResult
			for k := 0; k < 2; k++ {
				body := ""
				if method == "POST" {
					body = fmt.Sprintf("late-%d-%d", wave, k)
				}
				pair = append(pair, retireDo(r.url, "shop.example.com", method, body))
			}
			// TestReplicaRetiredCopyServedBySurvivor
			checkServed(t, "a late request", pair, "box-01")
			if got := b0.reached.Load() - reached; got != 1 {
				t.Fatalf("wave %d %s: %d of the pair reached box-00, want 1 (the hub picks copies in turn)", wave, method, got)
			}
			if method == "POST" && b0.reachedPost.Load()-posts != 1 {
				t.Fatalf("wave %d: the POST did not reach box-00", wave)
			}
		}
		// A burst while box-00 is live again.
		reliveSteady(t, r)
		var burst []<-chan drainResult
		for k := 0; k < 10; k++ {
			method, body := "GET", ""
			if k%2 == 0 {
				method, body = "POST", fmt.Sprintf("burst-%d-%d", wave, k)
			}
			ch := make(chan drainResult, 1)
			go func() { ch <- retireDo(r.url, "shop.example.com", method, body) }()
			burst = append(burst, ch)
		}
		var got []drainResult
		for _, ch := range burst {
			got = append(got, <-ch)
		}
		checkServed(t, "a burst", got, "box-01")
	}

	// The hub's own reload: its provision pass rewrites the set to box-01
	// alone, under load.
	load = startRetireLoad(r.url, 4)
	load.more(t, "load before the hub's rewrite", 20)
	one := registry.Route{Host: "shop.example.com", Kind: registry.KindForward, Region: "fleet/pi", Account: "bab", App: "shop", Stateless: true,
		FleetBoxes: `["box-01"]`, Copies: 1, ReplicaRevision: 2, ReplicaIncarnation: "life"}
	if err := r.edge.reg.PutForward(one); err != nil {
		t.Fatal(err)
	}
	if err := r.edge.Reload(); err != nil {
		t.Fatal(err)
	}
	load.more(t, "load across the hub's rewrite", 40)
	posts, gets := checkServed(t, "load across the hub's rewrite", load.end(), "box-01")
	if posts == 0 || gets == 0 {
		t.Fatalf("the load across the hub's rewrite sent %d POSTs and %d GETs", posts, gets)
	}
	if b0.backend.Load() != appAfter {
		t.Fatalf("box-00's app saw %d requests after its copy retired", b0.backend.Load()-appAfter)
	}
}

// TestRetiredCopyGraceEnds: R28's refusal lasts retiredCopyGrace. After it
// box-00 answers a request for the retired host as an unknown host again
// (404), the normal behaviour.
func TestRetiredCopyGraceEnds(t *testing.T) {
	genAct := newReplicaGenActivator()
	r := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: genAct})
	b0 := r.boxes[0]
	retireBox00(t, b0)()
	genAct.app.stop()

	pair := func() (res []drainResult) {
		reliveSteady(t, r)
		reached := b0.reached.Load()
		for k := 0; k < 2; k++ {
			res = append(res, retireDo(r.url, "shop.example.com", "GET", ""))
		}
		if got := b0.reached.Load() - reached; got != 1 {
			t.Fatalf("%d of the pair reached box-00, want 1", got)
		}
		return res
	}
	checkServed(t, "within the grace", pair(), "box-01")

	b0.edge.retired.mu.Lock()
	b0.edge.retired.now = func() time.Time { return time.Now().Add(retiredCopyGrace) }
	b0.edge.retired.mu.Unlock()
	var notFound, survivor int
	for _, res := range pair() {
		switch {
		case res.code == http.StatusNotFound && strings.Contains(res.got, "unknown host"):
			notFound++
		case res.code == http.StatusOK && res.got == "box-01 GET ":
			survivor++
		default:
			t.Errorf("after the grace: %d %q", res.code, res.got)
		}
	}
	// TestRetiredCopyGraceEnds
	if notFound != 1 || survivor != 1 {
		t.Fatalf("after the grace: %d answered 404 by box-00 and %d by box-01, want 1 and 1", notFound, survivor)
	}
}

// TestRetiredCopyNeverServedHost404: the refusal is only for a host whose
// copy this box retired. Inside box-00's grace for shop.example.com, a
// host box-00 never served, which the hub sends to box-00 alone, still
// gets box-00's 404 (a refusal would leave the hub no copy: 503).
func TestRetiredCopyNeverServedHost404(t *testing.T) {
	genAct := newReplicaGenActivator()
	r := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: genAct})
	b0 := r.boxes[0]
	retireBox00(t, b0)()
	if !b0.edge.retired.retiring("shop.example.com") {
		t.Fatal("box-00 did not record its copy as retiring")
	}
	never := registry.Route{Host: "never.example.com", Kind: registry.KindForward, Region: "fleet/pi", Account: "bab", App: "never", Stateless: true,
		FleetBoxes: `["box-00"]`, Copies: 1, ReplicaRevision: 1, ReplicaIncarnation: "never-life"}
	if err := r.edge.reg.PutForward(never); err != nil {
		t.Fatal(err)
	}
	if err := r.edge.Reload(); err != nil {
		t.Fatal(err)
	}
	// Its probing job starts with the reload: tick until it has passed.
	tickUntil(t, r, "box-00's copy of never.example.com live at the hub", func() bool { return len(r.edge.replicaProbes.Live("never.example.com")) == 1 })
	for _, method := range []string{"GET", "POST"} {
		reached := b0.reached.Load()
		res := retireDo(r.url, "never.example.com", method, "x")
		// TestRetiredCopyNeverServedHost404
		if res.code != http.StatusNotFound || !strings.Contains(res.got, "unknown host") || b0.reached.Load()-reached != 1 {
			t.Fatalf("a %s for a host box-00 never served: %d %q (reached box-00: %d), want box-00's 404", method, res.code, res.got, b0.reached.Load()-reached)
		}
	}
}

// TestReplicaRetiringDialHoldRefused is #511 R28 review round 1's witness
// (Astra (e)) through the real appSocketProxy, genRoundTripper and dial
// hold on box-00, in production's order: a POST and a GET select box-00's
// route and are taken by its activator (held there, before the dial);
// box-00's copy retires (its row dropped, its edge reloaded); RetireExcept
// stops the app; then they dial. The dial hold ends within a step, both
// are refused unprocessed (refuseUnreachedApp, nothing written to the
// app), and box-01 serves both, well inside the 13 s hold.
//
// Without the retirement arm of holdEnded and refuseUnreachedApp they
// wait out the hold and fail.
func TestReplicaRetiringDialHoldRefused(t *testing.T) {
	genAct := newReplicaGenActivator()
	r := newReplicaDrainRig(t, drainRigOpts{drains: true, genAct: genAct})
	b0, b1 := r.boxes[0], r.boxes[1]
	retire := retireBox00(t, b0)
	appBefore, b1Before := b0.backend.Load(), b1.backend.Load()

	gate := make(chan struct{})
	genAct.gate.Store(&gate)
	t.Cleanup(func() {
		select {
		case <-gate:
		default:
			close(gate)
		}
	})
	held := []<-chan drainResult{
		parkOn(t, r.url, "POST", "/", "selected", func() bool { return genAct.gated.Load() >= 1 }),
		parkOn(t, r.url, "GET", "/", "", func() bool { return genAct.gated.Load() >= 2 }),
	}
	retire()
	genAct.app.stop() // RetireExcept: the activator stops the retired copy's app
	start := time.Now()
	close(gate)
	for _, ch := range held {
		res := <-ch
		// TestReplicaRetiringDialHoldRefused
		if res.code != 200 || res.got != "box-01 "+res.method+" "+res.body {
			t.Errorf("a request selected before the retirement: %s %d %q, want box-01's answer", res.method, res.code, res.got)
		}
	}
	if took := time.Since(start); took > 2*time.Second {
		t.Fatalf("the dial hold ended %s after the gate opened, want within a step (the hold is %s)", took, localDialHold)
	}
	if b0.backend.Load() != appBefore {
		t.Fatal("box-00's app saw a request selected before the retirement")
	}
	if n := b1.backend.Load() - b1Before; n < 2 {
		t.Fatalf("box-01 served %d of the held requests", n)
	}
}
