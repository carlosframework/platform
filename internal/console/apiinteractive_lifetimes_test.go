package console

// The session door and the lifetimes cutover (rootfs apps Plan 6 Task 10,
// PF-4): a session holds no unit past its upgrade, each admission and each
// end is its own write step, and an end the draining gate refuses waits in
// endPending for the sweep. Through the real gate: the cutover door, the
// gate's clock (useLifetimesClock), lifetimesWatchOnce and the sweep's
// lifetimesIteration. Also the request budget (PF-22), counted at the
// production S3 store's wire.

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/net/websocket"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/interactive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// newIxLtFx is the session world on a console whose gate runs on the
// test's clock, with paul an operator for the cutover door.
func newIxLtFx(t *testing.T, code string) (*interactiveFx, *lifetimesClock) {
	t.Helper()
	clock := useLifetimesClock(t)
	fx := newIxFx(t, code)
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	if got := fx.srv.cutover.status().State; got != "before" {
		t.Fatalf("the gate starts %s, want before", got)
	}
	return fx, clock
}

// ixCutover asks the cutover door as the operator: the gate drains.
func ixCutover(t *testing.T, fx *interactiveFx) {
	t.Helper()
	code, _, body := rawReq(t, http.MethodPost, fx.ts.URL+lifetimesCutoverPath, fx.owner, "")
	if code != http.StatusOK {
		t.Fatalf("cutover = %d %s", code, body)
	}
	if st := fx.srv.cutover.status().State; st != "draining" {
		t.Fatalf("after the cutover door the gate is %s, want draining", st)
	}
}

// ixActivate moves the gate's clock past the settle and runs one watch pass.
func ixActivate(t *testing.T, fx *interactiveFx, clock *lifetimesClock) {
	t.Helper()
	clock.Advance(lifetimeSettle + time.Second)
	fx.srv.lifetimesWatchOnce(context.Background())
	if !fx.srv.lifetimesOn() {
		t.Fatalf("the gate is %s, want on", fx.srv.cutover.status().State)
	}
}

// ixAlive sends a keepalive and wants one back.
func ixAlive(t *testing.T, wsAlive func() (byte, error)) {
	t.Helper()
	if kind, err := wsAlive(); err != nil || kind != interactive.KindAlive {
		t.Fatalf("keepalive: %q %v, want one back", kind, err)
	}
}

// stepSeen is one write step the hook saw.
type stepSeen struct {
	mode   cutoverState
	judged bool
	own    bool // the context carries the step's own unit
}

func hookSteps(t *testing.T) func() []stepSeen {
	t.Helper()
	var mu sync.Mutex
	var seen []stepSeen
	old := lifetimesStepHook
	lifetimesStepHook = func(ctx context.Context, u *admittedUnit) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, stepSeen{mode: u.mode, judged: provision.JudgeFrom(ctx) != nil, own: unitFrom(ctx) == u})
	}
	t.Cleanup(func() { lifetimesStepHook = old })
	return func() []stepSeen {
		mu.Lock()
		defer mu.Unlock()
		return append([]stepSeen(nil), seen...)
	}
}

func TestAWaitingSessionHoldsNoLifetimesUnit(t *testing.T) {
	fx, clock := newIxLtFx(t, "code-ix-lt-hold")
	g := fx.srv.cutover
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	alive := func() (byte, error) {
		if err := interactive.Send(ws, interactive.KindAlive, nil); err != nil {
			return 0, err
		}
		k, _, err := ixRecv(ws)
		return k, err
	}
	if p := g.status().Pending; p != 0 {
		t.Fatalf("a waiting session holds %d units, want none", p)
	}
	ixCutover(t, fx)
	select {
	case <-g.drainedCh():
	case <-time.After(time.Second):
		t.Fatal("the drain did not close within 1 s: the waiting session holds a unit")
	}
	if st := g.status().State; st != "draining" {
		t.Fatalf("the gate is %s before the settle, want draining", st)
	}
	ixAlive(t, alive)
	ixActivate(t, fx, clock)
	ixAlive(t, alive)
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
		t.Fatalf("the session ended across the cutover: %+v", evs)
	}
	steps := hookSteps(t)
	ws.Close()
	ixWaitEvents(t, fx, "interactive-end", 1)
	if s := steps(); len(s) != 1 || s[0].mode != cutoverOn || !s[0].judged || !s[0].own {
		t.Fatalf("the end's write steps %+v, want one judged unit of its own", s)
	}
}

func TestAdmissionRefusedWhileDrainingEndsWithC37(t *testing.T) {
	fx, _ := newIxLtFx(t, "code-ix-lt-refused")
	held, ok, _ := fx.srv.lifetimesAdmit(context.Background(), true)
	if !ok || held.mode != cutoverBefore {
		t.Fatal("the test's legacy unit was not admitted")
	}
	t.Cleanup(held.done)
	ixCutover(t, fx)
	watch := ixWatchReservation(fx.srv.interactive)
	snap := ixSnapshot(t, fx, ixHost)
	ws, err := ixDial(t, fx.ts.URL, fx.ixURL(ixHost), fx.alice)
	if err != nil {
		t.Fatalf("the door's checks are reads, admitted while draining: %v", err)
	}
	ixSendOpen(t, ws, ixOpenArgv())
	if e := ixWantEnd(t, ws); e.Reason != interactive.EndRefused || e.Detail != "could not open the session. try again" {
		t.Fatalf("end %+v, want refused with RFS-6-C37", e)
	}
	ixNothingWritten(t, fx, ixHost, snap)
	reserved := watch.waitReleased(t)
	if reserved == "" || hubState(fx.srv.interactive, reserved) != "" || hubCount(fx.srv.interactive) != 0 {
		t.Fatalf("the hub holds %q as %q", reserved, hubState(fx.srv.interactive, reserved))
	}
}

// ixSweep is one pass of the run sweep as its worker runs it: a mutating
// lifetimes iteration. It reports whether the pass was admitted.
func ixSweep(fx *interactiveFx) bool {
	return fx.srv.lifetimesIteration(context.Background(), "run sweep", true, false, func(ctx context.Context) {
		fx.srv.runSweepPass(ctx, time.Now(), false)
	})
}

func TestAWaitingSessionExpiresDuringTheDrain(t *testing.T) {
	fx, clock := newIxLtFx(t, "code-ix-lt-expire")
	h := fx.srv.interactive
	h.pickupWindow = time.Second
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	rec, _ := ixRecord(t, fx, ixHost)
	id := rec.Interactive.ID
	ixCutover(t, fx)
	if e := ixWantEnd(t, ws); e.Reason != interactive.EndExpired {
		t.Fatalf("end %+v, want expired at PickupBy, with no write needed to say so", e)
	}
	// The end step is refused while draining, after the CLI has its End.
	ixWaitHub(t, h, id, "pending")
	h.mu.Lock()
	pendingEnd := h.endPending[id]
	h.mu.Unlock()
	if pendingEnd.Reason != interactive.EndExpired {
		t.Fatalf("endPending %+v", pendingEnd)
	}
	grant := interactive.GrantKey(fx.acct, "shop", id)
	stays := func(what string) {
		t.Helper()
		if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive == nil || rec.Interactive.ID != id {
			t.Fatalf("%s: marker %+v, want %s kept", what, rec.Interactive, id)
		}
		if _, _, err := fx.rel.Get(context.Background(), grant); err != nil {
			t.Fatalf("%s: the grant: %v", what, err)
		}
		if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
			t.Fatalf("%s: end rows %+v", what, evs)
		}
	}
	stays("while draining")
	if ixSweep(fx) {
		t.Fatal("a sweep pass was admitted while draining")
	}
	stays("after a refused sweep pass")

	ixActivate(t, fx, clock)
	if !ixSweep(fx) {
		t.Fatal("the sweep pass was not admitted after activation")
	}
	if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive != nil {
		t.Fatalf("marker %+v left after the sweep", rec.Interactive)
	}
	if g := ixGrants(t, fx); len(g) != 0 {
		t.Fatalf("grants %v left after the sweep", g)
	}
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || ixEndRow(t, evs[0]).Reason != interactive.EndExpired || ixEndRow(t, evs[0]).ID != id {
		t.Fatalf("end rows %+v, want one expired", evs)
	}
	if st := hubState(h, id); st != "" {
		t.Fatalf("hub: %q, want it pruned: its cleanup is done and its pickup window has passed", st)
	}
	if !ixSweep(fx) {
		t.Fatal("the second sweep pass was not admitted")
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 1 {
		t.Fatalf("a second pass wrote again: %+v", evs)
	}
}

func TestASessionsEndStepIsItsOwnUnit(t *testing.T) {
	fx, clock := newIxLtFx(t, "code-ix-lt-end")
	ws := ixStart(t, fx, fx.alice, ixOpenArgv())
	ixCutover(t, fx)
	ixActivate(t, fx, clock)
	steps := hookSteps(t)
	slot := provision.HostIncarnationKey(ixHost)
	var mu sync.Mutex
	var slotReads int
	fx.rel.(*deletableStore).setGetHook(func(_ context.Context, key string) error {
		if key == slot {
			mu.Lock()
			slotReads++
			mu.Unlock()
		}
		return nil
	})
	ws.Close()
	evs := ixWaitEvents(t, fx, "interactive-end", 1)
	if d := ixEndRow(t, evs[0]); d.Reason != interactive.EndCancelled {
		t.Fatalf("end row %+v", d)
	}
	if s := steps(); len(s) != 1 || s[0].mode != cutoverOn || !s[0].judged || !s[0].own {
		t.Fatalf("the end's write steps %+v, want one unit admitted on, judged, its own", s)
	}
	mu.Lock()
	defer mu.Unlock()
	if slotReads == 0 {
		t.Fatal("the end's record write read no incarnation slot: it was not judged")
	}
	if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive != nil {
		t.Fatalf("marker %+v left", rec.Interactive)
	}
	if p := fx.srv.cutover.status().Pending; p != 0 {
		t.Fatalf("%d units still counted", p)
	}
}

// ixPingPong carries one data frame each way across a spliced session.
func ixPingPong(t *testing.T, cli, box *websocket.Conn, tag string) {
	t.Helper()
	if err := interactive.Send(cli, interactive.KindData, []byte("cli "+tag)); err != nil {
		t.Fatal(err)
	}
	if p := boxWant(t, box, interactive.KindData); string(p) != "cli "+tag {
		t.Fatalf("%s: box data %q", tag, p)
	}
	if err := interactive.Send(box, interactive.KindData, []byte("box "+tag)); err != nil {
		t.Fatal(err)
	}
	if p := boxWant(t, cli, interactive.KindData); string(p) != "box "+tag {
		t.Fatalf("%s: CLI data %q", tag, p)
	}
}

func TestCutoverDrainsWhileASplicedSessionRuns(t *testing.T) {
	fx, clock := newIxLtFx(t, "code-ixb-lt-drain")
	g := fx.srv.cutover
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, grant := ixSessionGrant(t, fx, ixHost)
	box, _ := boxAttach(t, fx, id, boxHeader(grant.Token))
	ixPingPong(t, cli, box, "before")
	if p := g.status().Pending; p != 0 {
		t.Fatalf("a spliced session holds %d units, want none", p)
	}
	ixCutover(t, fx)
	select {
	case <-g.drainedCh():
	case <-time.After(time.Second):
		t.Fatal("the drain did not close within 1 s: the spliced session holds a unit")
	}
	if st := g.status().State; st != "draining" {
		t.Fatalf("the gate is %s before the settle, want draining", st)
	}
	ixPingPong(t, cli, box, "draining")
	ixActivate(t, fx, clock)
	ixPingPong(t, cli, box, "on")
	if p := g.status().Pending; p != 0 {
		t.Fatalf("%d units counted while spliced", p)
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
		t.Fatalf("the session ended across the cutover: %+v", evs)
	}
	steps := hookSteps(t)
	ixFinish(t, fx, cli, box, 1)
	if s := steps(); len(s) != 1 || s[0].mode != cutoverOn || !s[0].judged || !s[0].own {
		t.Fatalf("the end's write steps %+v, want one judged unit of its own", s)
	}
}

func TestAnEndRefusedWhileDrainingIsFinishedByTheSweep(t *testing.T) {
	fx, clock := newIxLtFx(t, "code-ixb-lt-pending")
	h := fx.srv.interactive
	cli := ixStart(t, fx, fx.alice, ixOpenArgv())
	id, grant := ixSessionGrant(t, fx, ixHost)
	box, _ := boxAttach(t, fx, id, boxHeader(grant.Token))
	held, ok, _ := fx.srv.lifetimesAdmit(context.Background(), true)
	if !ok || held.mode != cutoverBefore {
		t.Fatal("the test's legacy unit was not admitted")
	}
	released := false
	t.Cleanup(func() {
		if !released {
			held.done()
		}
	})
	ixCutover(t, fx)
	boxEnd(t, box, interactive.End{Reason: interactive.EndExited})
	if e := endOf(t, boxWant(t, cli, interactive.KindEnd)); e.Reason != interactive.EndExited || e.Exit != 0 {
		t.Fatalf("CLI end %+v, want exited 0 at once", e)
	}
	ixWaitHub(t, h, id, "pending")
	key := interactive.GrantKey(fx.acct, "shop", id)
	stays := func(what string) {
		t.Helper()
		if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive == nil || rec.Interactive.ID != id {
			t.Fatalf("%s: marker %+v, want %s kept", what, rec.Interactive, id)
		}
		if _, _, err := fx.rel.Get(context.Background(), key); err != nil {
			t.Fatalf("%s: the grant: %v", what, err)
		}
		if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 0 {
			t.Fatalf("%s: end rows %+v", what, evs)
		}
	}
	stays("while draining")
	if ixSweep(fx) {
		t.Fatal("a sweep pass was admitted while draining")
	}
	stays("after a refused sweep pass")
	held.done()
	released = true
	ixActivate(t, fx, clock)
	if !ixSweep(fx) {
		t.Fatal("the sweep pass was not admitted after activation")
	}
	if rec, _ := ixRecord(t, fx, ixHost); rec.Interactive != nil {
		t.Fatalf("marker %+v left after the sweep", rec.Interactive)
	}
	if gs := ixGrants(t, fx); len(gs) != 0 {
		t.Fatalf("grants %v left after the sweep", gs)
	}
	evs := ixEvents(t, fx, "interactive-end")
	if len(evs) != 1 || ixEndRow(t, evs[0]).Reason != interactive.EndExited || ixEndRow(t, evs[0]).ID != id || ixEndRow(t, evs[0]).Box != "box-1" {
		t.Fatalf("end rows %+v, want one exited from box-1 (not lost)", evs)
	}
	if !ixSweep(fx) {
		t.Fatal("the second sweep pass was not admitted")
	}
	if evs := ixEvents(t, fx, "interactive-end"); len(evs) != 1 {
		t.Fatalf("a second pass wrote again: %+v", evs)
	}
}

// ---- the request budget (PF-22) -------------------------------------------

// ixBudgetClass names the object a store request touched.
func ixBudgetClass(path string) string {
	switch {
	case strings.HasSuffix(path, "/"+release.ChangeIndexKey):
		return "index"
	case strings.HasSuffix(path, "/"+release.SerialKey):
		return "serial"
	case strings.Contains(path, "/control/host-incarnations/"):
		return "slot"
	case strings.Contains(path, "/instances/"):
		return "record"
	case strings.Contains(path, "/interactive/"):
		return "grant"
	case strings.HasSuffix(path, "/config.json"):
		return "config"
	case strings.Contains(path, "/channels/"):
		return "channel"
	case strings.HasSuffix(path, "/manifest.json"):
		return "manifest"
	}
	return "other " + path
}

// TestInteractiveRequestBudget counts, at the production deployment store's
// wire (an s3fake behind NewDeploymentS3Store, change index on), every store
// request one ordinary session makes: admitted, attached, ended by its box.
// Judged is lifetimes on (the record read is the record GET and the slot
// GET), legacy is the gate before. carlos console adds the channel pointer
// and the manifest. Any request beyond these is a defect.
//
// The box's attach (Task 11) adds no store request: the box door reads the
// hub, the token and, for a fleet box, the registry (SQLite, no bucket),
// and writes nothing; the splice moves frames only. The fleet case proves
// it on a fleet box's credential.
func TestInteractiveRequestBudget(t *testing.T) {
	type counts map[string]int
	legacy := counts{
		"GET record": 3, "PUT record": 2, "GET config": 1,
		"PUT grant": 1, "DELETE grant": 1,
		"GET index": 4, "PUT index": 4,
		"GET serial": 1, "PUT serial": 1,
	}
	plus := func(base counts, more counts) counts {
		out := counts{}
		for k, v := range base {
			out[k] += v
		}
		for k, v := range more {
			out[k] += v
		}
		return out
	}
	judged := plus(legacy, counts{"GET slot": 3})
	console := counts{"GET channel": 1, "GET manifest": 1}
	for _, c := range []struct {
		name    string
		judged  bool
		console bool
		fleet   bool
		want    counts
		total   int
	}{
		{"legacy", false, false, false, legacy, 18},
		{"legacy console", false, true, false, plus(legacy, console), 20},
		{"judged", true, false, false, judged, 21},
		{"judged console", true, true, false, plus(judged, console), 23},
		{"judged fleet", true, false, true, judged, 21},
	} {
		t.Run(c.name, func(t *testing.T) {
			clock := useLifetimesClock(t)
			lat := &perfLatency{}
			fx := newInteractiveFxWith(t, 7, "code-ix-budget", consoleFixtureOptions{WithKey: true, S3: lat})
			ixWorld(t, fx)
			o := ixOpenArgv()
			var fleetBearer string
			if c.fleet {
				fleetBearer, _, _ = ixFleetWorld(t, fx, fx.acct)
			}
			if c.console {
				no := false
				ixPutRecord(t, fx, provision.Record{Host: ixHost, Channel: "stable", Runtime: provision.RuntimeRootfsV1, Hibernate: &no, Region: "uk"})
				shipShopRootfs(t, fx, "r1", []string{"bin/rails", "console"})
				o = interactive.Open{Schema: 1, Process: release.ProcessConsole}
			}
			if c.judged {
				turnLifetimesOn(t, fx.srv, clock)
			} else if st := fx.srv.cutover.status().State; st != "before" {
				t.Fatalf("the gate is %s, want before", st)
			}
			if on, err := appconfig.GetInteractive(context.Background(), fx.rel, fx.acct, "shop"); err != nil || !on {
				t.Fatalf("setting %v %v", on, err)
			}
			var mu sync.Mutex
			var log []string
			lat.Fake().OnRequest(func(r *http.Request) (int, <-chan struct{}) {
				mu.Lock()
				log = append(log, r.Method+" "+r.URL.Path)
				mu.Unlock()
				return 0, nil
			})
			ws := ixStart(t, fx, fx.alice, o)
			// The test's own reads go to the seeded DirStore, not the wire.
			id, g := ixSessionGrant(t, fx, ixHost)
			hdr := boxHeader(g.Token)
			if c.fleet {
				hdr = fleetHeader(g.Token, "home/b1", fleetBearer)
			}
			mu.Lock()
			before := len(log)
			mu.Unlock()
			box, _ := boxAttach(t, fx, id, hdr)
			ixPingPong(t, ws, box, "budget")
			mu.Lock()
			attached := len(log) - before
			mu.Unlock()
			if attached != 0 {
				t.Fatalf("the attach and the splice made %d store requests, want none", attached)
			}
			ixFinish(t, fx, ws, box, 1)
			lat.Fake().OnRequest(nil)
			mu.Lock()
			defer mu.Unlock()
			got := counts{}
			for _, l := range log {
				method, path, _ := strings.Cut(l, " ")
				got[method+" "+ixBudgetClass(path)]++
			}
			if len(log) != c.total || !equalCounts(got, c.want) {
				sort.Strings(log)
				t.Fatalf("%d store requests, want %d:\n got %v\nwant %v\n%s", len(log), c.total, got, c.want, strings.Join(log, "\n"))
			}
		})
	}
}

func equalCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
