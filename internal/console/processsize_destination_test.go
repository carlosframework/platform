package console

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/execsandbox"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The destination gate for process sizes (#1743, plan 2026-12-07 Task 13;
// spec 2026-12-06-process-formation-design.md §6.1): one requirement
// predicate, web's fleet size or any process size, asked at every door,
// lock and barrier, and every destination judged against each worker's
// size.

// pzC19 is PZ-19 for worker of shop at size.
func pzC19(worker, size string) string {
	return worker + " of shop has process size " + size + ", which needs a box of your own fleet with room for it and without host claims or gVisor. choose a fleet whose every box has that, or clear the process size first"
}

// pzSystemd is a layout report naming the systemd sandbox, the one a
// capped worker runs in.
func pzSystemd() *status.LayoutReport {
	return &status.LayoutReport{Mode: "nested", ExecSandbox: &status.ExecSandbox{Configured: "systemd", Effective: string(execsandbox.EffectiveSystemd), Ready: true}}
}

// pzBeatAt writes box's heartbeat on fleet, generated at: rootfs-ready, at
// release.ProcessSizesFloor with no rollback binary, on the systemd
// sandbox, with mib of memory, following the stable channel; mut, when not
// nil, edits the metrics. The pi boxes report shop's hosts as the copies
// fixtures do, so placement finds them serving.
func pzBeatAt(t *testing.T, fx *consoleFixture, fleet, box string, mib int64, at time.Time, mut func(*status.BoxMetrics)) {
	t.Helper()
	total, avail := mib<<20, (mib/2)<<20
	m := &status.BoxMetrics{Layout: pzSystemd(), RootfsReady: true, Release: release.ProcessSizesFloor, PrevRelease: "none",
		MemTotalBytes: &total, MemAvailBytes: &avail}
	if fleet == "pi" && (box == "pi-1" || box == "pi-2") {
		host, ver := "a.example.com", "v1"
		if box == "pi-2" {
			host, ver = "b.example.com", "v2"
		}
		m.Rollout = &status.RolloutReport{Hosts: map[string]status.HostRollout{host: {Account: fx.sqid, App: "shop", Serving: ver, Installed: ver, Awake: true}}}
	}
	if mut != nil {
		mut(m)
	}
	b := status.Box{Label: box, GeneratedAt: at, Metrics: m}
	if err := status.WriteBox(context.Background(), release.NewPrefixStore(fx.rel, "fleets/"+fleet+"/"), b); err != nil {
		t.Fatal(err)
	}
}

// pzBeat is pzBeatAt now.
func pzBeat(t *testing.T, fx *consoleFixture, fleet, box string, mib int64, mut func(*status.BoxMetrics)) {
	t.Helper()
	pzBeatAt(t, fx, fleet, box, mib, time.Now(), mut)
}

// pzConsole puts fx's console at release.ProcessSizesFloor with the system
// signing key.
func pzConsole(fx *consoleFixture) {
	fx.srv.consoleBuild = release.ProcessSizesFloor
	fx.srv.cfg.Key = fx.priv
}

// pzSet gives shop process size worker=size in the console's table; ""
// clears it.
func pzSet(t *testing.T, fx *consoleFixture, worker, size string) {
	t.Helper()
	mustSetProcessSize(t, fx.st, mustLife(t, fx.st, OpsAccountID, "shop").Lifetime, worker, size)
}

func pzAccount(t *testing.T, fx *consoleFixture) *Account {
	t.Helper()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %v, %v", fx.sqid, acct, err)
	}
	return acct
}

// pzAppLockHeld reports whether shop's app lock (lockApp) is held.
func pzAppLockHeld(fx *consoleFixture) bool {
	l := &fx.srv.appLocks
	l.mu.Lock()
	e := l.m[fx.sqid+"/shop"]
	l.mu.Unlock()
	return e != nil && fpHeld(&e.mu)
}

// pzNameLockHeld reports whether shop's name (policy) lock is held.
func pzNameLockHeld(fx *consoleFixture) bool {
	return fpHeld(fx.st.AppPolicyLock(OpsAccountID, "shop"))
}

// pzLockProbe records the order the place door takes its locks in, and at
// each step which of the three are held: the app lock, then the app's name
// lock, then the fleet lock (replicaFloorMu). It returns the events seen.
func pzLockProbe(t *testing.T, fx *consoleFixture) *[]string {
	t.Helper()
	var events []string
	s := fx.srv
	held := func() string {
		return fmt.Sprintf("app=%t name=%t fleet=%t", pzAppLockHeld(fx), pzNameLockHeld(fx), fpHeld(&s.replicaFloorMu))
	}
	fx.st.setAppNameWaiting(func(_ int64, app string) {
		if app == "shop" {
			events = append(events, "name lock wanted: "+held())
		}
	})
	s.replicaFloorHooks.placeNameLocked = func(string, string) { events = append(events, "name lock taken: "+held()) }
	s.replicaFloorHooks.sizeBeforeLock = func() { events = append(events, "fleet lock wanted: "+held()) }
	s.replicaFloorHooks.placeAfterCheck = func(string, string) { events = append(events, "checked: "+held()) }
	t.Cleanup(func() {
		fx.st.setAppNameWaiting(nil)
		s.replicaFloorHooks = replicaFloorHooks{}
	})
	return &events
}

// pzLockOrder is the place door's order for an app with a requirement
// moving to a fleet; the last entry is seen only when the checks pass.
var pzLockOrder = []string{
	"name lock wanted: app=true name=false fleet=false",
	"name lock taken: app=true name=true fleet=false",
	"fleet lock wanted: app=true name=true fleet=false",
	"checked: app=true name=true fleet=true",
}

func pzPlace(t *testing.T, fx *consoleFixture, token, target string) (int, string) {
	t.Helper()
	code, _, out := rawReq(t, http.MethodPost, placeURL(fx, "shop"), token, `{"target":"`+target+`"}`)
	return code, out
}

// pzMoveWorld is shop on fleet pi (pi-1, 32 GiB) with one record, web at
// standard, and two more fleets of the account: small (sm-1, 8 GiB) and
// big (bg-1, 32 GiB). Every box is at the process sizes floor on systemd.
func pzMoveWorld(t *testing.T, code string) (*consoleFixture, string) {
	t.Helper()
	fx, token, _ := fleetBoxWorld(t, code, "pi-1")
	pzConsole(fx)
	pzBeat(t, fx, "pi", "pi-1", 32768, nil)
	sizeFleet(t, fx, "small", fx.sqid, "sm-1")
	pzBeat(t, fx, "small", "sm-1", 8192, nil)
	sizeFleet(t, fx, "big", fx.sqid, "bg-1")
	pzBeat(t, fx, "big", "bg-1", 32768, nil)
	putFleetRecord(t, fx, "shop", "a.example.com", nil)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
	return fx, token
}

// TestWorkerOnlyAppMoveIsGated: web at standard, sidekiq at 12g. The real
// move handler refuses a fleet whose box has 8 GiB, and the platform, with
// PZ-19, and it takes the fleet lock for this app, after the app lock and
// the name lock.
func TestWorkerOnlyAppMoveIsGated(t *testing.T) {
	fx, token := pzMoveWorld(t, "code-pz-move")
	pzSet(t, fx, "sidekiq", "12g")
	events := pzLockProbe(t, fx)
	for _, target := range []string{"fleet/small", ""} {
		*events = nil
		code, out := pzPlace(t, fx, token, target)
		fsWant(t, "move of a worker-only app to "+target, code, out, http.StatusConflict, pzC19("sidekiq", "12g"))
		if r := shopRec(t, fx, "a.example.com"); r.Region != "fleet/pi" {
			t.Fatalf("a refused move changed the record's region to %q", r.Region)
		}
		// The platform is not a fleet: no fleet lock, as for a fleet size.
		want := pzLockOrder[:3]
		if target == "" {
			want = pzLockOrder[:2]
		}
		if !slices.Equal(*events, want) {
			t.Fatalf("locks on the refused move to %q:\n%s\nwant\n%s", target, strings.Join(*events, "\n"), strings.Join(want, "\n"))
		}
	}
	*events = nil
	if code, out := pzPlace(t, fx, token, "fleet/big"); code != http.StatusOK {
		t.Fatalf("move to a 32 GiB fleet = %d %s", code, out)
	}
	if !slices.Equal(*events, pzLockOrder) {
		t.Fatalf("locks on the move to big:\n%s\nwant\n%s", strings.Join(*events, "\n"), strings.Join(pzLockOrder, "\n"))
	}
	if pzAppLockHeld(fx) || pzNameLockHeld(fx) || fpHeld(&fx.srv.replicaFloorMu) {
		t.Fatal("a lock is still held after the move")
	}
	if r := shopRec(t, fx, "a.example.com"); r.Region != "fleet/big" {
		t.Fatalf("the move left the record at %q", r.Region)
	}
}

// TestWorkerOnlyAppCreateIsGated: the same app through the create door
// (copiesCreateCheck): a fleet with an 8 GiB box refuses with PZ-19 and
// writes no record; the fleet lock is taken under the app lock and held
// through the write; and a followed channel below the floor refuses with
// PZ-12.
func TestWorkerOnlyAppCreateIsGated(t *testing.T) {
	fx, token, _ := fleetBoxWorld(t, "code-pz-create", "pi-1", "pi-2")
	pzConsole(fx)
	pzBeat(t, fx, "pi", "pi-1", 32768, nil)
	pzBeat(t, fx, "pi", "pi-2", 8192, nil)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
	pzSet(t, fx, "sidekiq", "12g")
	s := fx.srv
	var wanted, locked []string
	s.replicaFloorHooks.sizeBeforeLock = func() {
		wanted = append(wanted, fmt.Sprintf("app=%t fleet=%t", pzAppLockHeld(fx), fpHeld(&s.replicaFloorMu)))
	}
	s.replicaFloorHooks.sizeLocked = func() {
		locked = append(locked, fmt.Sprintf("app=%t fleet=%t", pzAppLockHeld(fx), fpHeld(&s.replicaFloorMu)))
	}
	noRecord := func(host string) {
		t.Helper()
		if _, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "shop", host); err == nil {
			t.Fatal("a refused create wrote its record")
		}
	}
	code, out := createShop(t, fx, token, `{"host":"c.example.com"}`)
	fsWant(t, "create with an 8 GiB box", code, out, http.StatusConflict, pzC19("sidekiq", "12g"))
	noRecord("c.example.com")
	if !slices.Equal(wanted, []string{"app=true fleet=false"}) || len(locked) != 0 {
		t.Fatalf("the refused create: fleet lock wanted %v, barrier passed %v; want it taken once under the app lock", wanted, locked)
	}
	if fpHeld(&s.replicaFloorMu) {
		t.Fatal("the fleet lock is still held after the refused create")
	}

	pzBeat(t, fx, "pi", "pi-2", 32768, nil)
	rfPublish(t, fx, "stable", "v0.51.0")
	code, out = createShop(t, fx, token, `{"host":"c.example.com"}`)
	fsWant(t, "create with stable at v0.51.0", code, out, http.StatusConflict, psfC12)
	noRecord("c.example.com")

	rfPublish(t, fx, "stable", release.ProcessSizesFloor)
	wanted, locked = nil, nil
	createShopAt(t, fx, token, "c.example.com")
	if !slices.Equal(wanted, []string{"app=true fleet=false"}) || !slices.Equal(locked, []string{"app=true fleet=true"}) {
		t.Fatalf("the create: fleet lock wanted %v, barrier passed %v", wanted, locked)
	}
	if fpHeld(&s.replicaFloorMu) || pzAppLockHeld(fx) {
		t.Fatal("a lock is still held after the create")
	}
}

// TestWorkerOnlyMoveAndPromotionNeverBothPass: a worker-only app moving
// to fleet big, whose box follows canary, and a publication of v0.51.0 to
// canary. They serialize on the fleet lock, in both orders, and exactly
// one succeeds.
func TestWorkerOnlyMoveAndPromotionNeverBothPass(t *testing.T) {
	setup := func(t *testing.T, code string) (*consoleFixture, string) {
		fx, token := pzMoveWorld(t, code)
		pzBeat(t, fx, "big", "bg-1", 32768, func(m *status.BoxMetrics) { m.SystemChannel = "canary" })
		pzSet(t, fx, "sidekiq", "12g")
		return fx, token
	}
	publish := func(fx *consoleFixture) error {
		_, err := fx.srv.promoteHostUpdate(context.Background(), fcRelease("v0.51.0"), "router", "canary", release.SystemPromoteOptions{})
		return err
	}
	type result struct {
		code int
		out  string
	}

	t.Run("move first", func(t *testing.T) {
		fx, token := setup(t, "code-pz-race-move")
		s := fx.srv
		checked, resume := make(chan struct{}), make(chan struct{})
		s.replicaFloorHooks.placeAfterCheck = func(string, string) {
			if !fpHeld(&s.replicaFloorMu) {
				t.Error("the move passed its barrier without the fleet lock")
			}
			close(checked)
			<-resume
		}
		moved := make(chan result, 1)
		go func() { c, o := pzPlace(t, fx, token, "fleet/big"); moved <- result{c, o} }()
		select {
		case <-checked: // the move holds the fleet lock, its barrier passed
		case r := <-moved:
			t.Fatalf("the move never passed its barrier: %d %s", r.code, r.out)
		}
		reached := make(chan struct{})
		s.replicaFloorHooks.beforeLock = func() { close(reached) }
		pubDone := make(chan error, 1)
		go func() { pubDone <- publish(fx) }()
		select {
		case <-reached: // the publication waits for the fleet lock
		case err := <-pubDone:
			close(resume)
			t.Fatalf("the publication never reached the fleet lock: %v", err)
		}
		close(resume)
		if r := <-moved; r.code != http.StatusOK {
			t.Fatalf("move = %d %s", r.code, r.out)
		}
		if err := <-pubDone; !errors.Is(err, errReplicaFloorPromotion) || err.Error() != psfC18 {
			t.Fatalf("publication after the move = %v; want PZ-18", err)
		}
		if v, r := rfPointer(t, fx, "canary"), shopRec(t, fx, "a.example.com"); v != "" || r.Region != "fleet/big" {
			t.Fatalf("pointer %q, record at %q; want none and fleet/big", v, r.Region)
		}
	})
	t.Run("publication first", func(t *testing.T) {
		fx, token := setup(t, "code-pz-race-pub")
		s := fx.srv
		ran := false
		moved := make(chan result, 1)
		s.replicaFloorHooks.locked = func() {
			if ran {
				return
			}
			ran = true
			// The publication holds the fleet lock, judged with shop on pi:
			// the move reaches the lock, under its name lock, and waits.
			reached := make(chan struct{})
			s.replicaFloorHooks.sizeBeforeLock = func() {
				if !pzAppLockHeld(fx) || !pzNameLockHeld(fx) {
					t.Error("the move wants the fleet lock without its app and name locks")
				}
				close(reached)
			}
			go func() { c, o := pzPlace(t, fx, token, "fleet/big"); moved <- result{c, o} }()
			select {
			case <-reached:
			case r := <-moved:
				// It finished while the publication holds the lock: it never
				// asked for it.
				t.Errorf("the move did not wait for the fleet lock: %d %s", r.code, r.out)
				moved <- r
			}
		}
		if err := publish(fx); err != nil {
			t.Fatalf("publication with shop on pi = %v", err)
		}
		if !ran {
			t.Fatal("the publication's locked hook never ran")
		}
		r := <-moved
		fsWant(t, "move after the publication", r.code, r.out, http.StatusConflict, psfC12)
		if v, rec := rfPointer(t, fx, "canary"), shopRec(t, fx, "a.example.com"); v != "v0.51.0" || rec.Region != "fleet/pi" {
			t.Fatalf("pointer %q, record at %q; want v0.51.0 and fleet/pi", v, rec.Region)
		}
	})
}

// TestMoveRefusedOntoABoxTooSmallForTheWorker: every box of the target
// fleet must hold each worker's size on its own. One small box among
// large ones refuses the move; a box that holds web and each worker alone
// admits it, whatever they add up to (over-commit is a warning).
func TestMoveRefusedOntoABoxTooSmallForTheWorker(t *testing.T) {
	fx, token := pzMoveWorld(t, "code-pz-small")
	sizeFleet(t, fx, "mixed", fx.sqid, "mx-1", "mx-2")
	pzBeat(t, fx, "mixed", "mx-1", 32768, nil)
	pzBeat(t, fx, "mixed", "mx-2", 8192, nil)
	sizeFleet(t, fx, "mid", fx.sqid, "md-1")
	pzBeat(t, fx, "mid", "md-1", 16384, nil)
	pzSet(t, fx, "sidekiq", "12g")
	code, out := pzPlace(t, fx, token, "fleet/mixed")
	fsWant(t, "move to a fleet with one 8 GiB box", code, out, http.StatusConflict, pzC19("sidekiq", "12g"))
	// A 16 GiB box gives 14336 MiB: 16g does not fit, and the refusal
	// names the worker that does not.
	pzSet(t, fx, "mail-jobs", "16g")
	code, out = pzPlace(t, fx, token, "fleet/mid")
	fsWant(t, "move to a 16 GiB box with mail-jobs at 16g", code, out, http.StatusConflict, pzC19("mail-jobs", "16g"))
	if r := shopRec(t, fx, "a.example.com"); r.Region != "fleet/pi" {
		t.Fatalf("a refused move changed the record's region to %q", r.Region)
	}
	// Web at 6g, sidekiq at 12g, mail-jobs at 8g: each fits 14336 MiB on
	// its own, and together they do not. The move is admitted.
	pzSet(t, fx, "mail-jobs", "8g")
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "6g"})
	if code, out := pzPlace(t, fx, token, "fleet/mid"); code != http.StatusOK {
		t.Fatalf("move to a 16 GiB box with 6g, 12g and 8g = %d %s", code, out)
	}
	// Web's own fleet size is still judged, with its own line.
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "16g"})
	code, out = pzPlace(t, fx, token, "fleet/pi")
	fsWant(t, "move back, web at 16g", code, out, http.StatusOK, "")
	code, out = pzPlace(t, fx, token, "fleet/mid")
	fsWant(t, "move to a 16 GiB box with web at 16g", code, out, http.StatusConflict,
		"shop uses size 16g, which needs a fleet of your own whose every box has room for it. choose such a fleet, or set a size of xlarge or smaller first")
}

// TestReplicaReplacementSkipsABoxTooSmallForTheWorker: copies 2 on pi-1
// and pi-2, sidekiq at 12g, and a spare pi-3 with 8 GiB. pi-3 is not a
// candidate (replicaCandidates), and when pi-2 is lost the real placement
// pass leaves a shortfall rather than put a copy there. With room on pi-3
// the same pass takes it.
func TestReplicaReplacementSkipsABoxTooSmallForTheWorker(t *testing.T) {
	fx, _, reg := replicaPlacementWorld(t)
	relabelPass(t, fx)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		wantReplicaBoxes(t, fx, h, []string{"pi-1", "pi-2"}, nil)
	}
	pzConsole(fx)
	registerFleetBox(t, reg, "pi", "pi-3")
	pzBeat(t, fx, "pi", "pi-1", 32768, nil)
	pzBeat(t, fx, "pi", "pi-2", 32768, nil)
	pzBeat(t, fx, "pi", "pi-3", 8192, nil)
	pzSet(t, fx, "sidekiq", "12g")

	// The existing candidates predicate, at web's own size (standard,
	// which an 8 GiB box holds): the worker's size keeps pi-3 out.
	ctx := context.Background()
	acct := pzAccount(t, fx)
	v, err := fx.srv.loadFleetView(ctx, "pi")
	if err != nil {
		t.Fatal(err)
	}
	v.DestRefused = fx.srv.appDestinationsRefused(fx.srv.withAppPolicyPublished(ctx, acct, "shop", nil), acct, "shop", "pi", v.Boxes)
	if !maps.Equal(v.DestRefused, map[string]bool{"pi-3": true}) {
		t.Fatalf("DestRefused = %v; want pi-3 alone", v.DestRefused)
	}
	cands, err := replicaCandidates(*shopRec(t, fx, "a.example.com"), v, 2, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range cands {
		if c.Eligible != (c.Label != "pi-3") {
			t.Fatalf("candidates %+v; want pi-1 and pi-2, never the 8 GiB pi-3", cands)
		}
	}
	v.DestRefused = nil
	if cands, _ = replicaCandidates(*shopRec(t, fx, "a.example.com"), v, 2, ""); len(cands) != 3 || !cands[2].Eligible {
		t.Fatalf("candidates with no gate %+v; want pi-3 eligible at standard", cands)
	}

	pzBeatAt(t, fx, "pi", "pi-2", 32768, time.Now().Add(-time.Hour), nil) // lost
	relabelPass(t, fx)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		wantReplicaBoxes(t, fx, h, []string{"pi-1"}, []string{"pi-2"})
	}
	pzBeat(t, fx, "pi", "pi-3", 32768, nil)
	relabelPass(t, fx)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		wantReplicaBoxes(t, fx, h, []string{"pi-1", "pi-3"}, []string{"pi-2"})
	}
}

// TestJoiningBoxWithLabelledRecords: pi-3 joins a fleet whose records of
// shop are labelled to pi-1 and pi-2, and it cannot take a capped worker:
// it is below the floor, under host claims, on gVisor, did not name its
// sandbox, or is too small. It is refused at relabel and drain
// (recordDestinationsRefused) and at replica placement
// (withAppPolicyPublished), and neither the real drain nor the real
// relabel pass puts a record on it, although it is the least loaded box.
func TestJoiningBoxWithLabelledRecords(t *testing.T) {
	kinds := []struct {
		name string
		mib  int64
		mut  func(*status.BoxMetrics)
	}{
		{"below the floor", 32768, func(m *status.BoxMetrics) { m.Release = psfBelow }},
		{"host claims", 32768, func(m *status.BoxMetrics) { m.HostClaimEnabled = true }},
		{"gVisor", 32768, func(m *status.BoxMetrics) {
			m.Layout.ExecSandbox = &status.ExecSandbox{Configured: "gvisor", Effective: string(execsandbox.EffectiveGVisor), Ready: true}
		}},
		{"sandbox not named", 32768, func(m *status.BoxMetrics) { m.Layout.ExecSandbox = nil }},
		{"too small", 8192, nil},
	}
	world := func(t *testing.T, code string, mib int64, mut func(*status.BoxMetrics)) *consoleFixture {
		t.Helper()
		fx, _, reg := fleetBoxWorld(t, code, "pi-1", "pi-2")
		pzConsole(fx)
		registerFleetBox(t, reg, "pi", "pi-3")
		pzBeat(t, fx, "pi", "pi-1", 32768, nil)
		pzBeat(t, fx, "pi", "pi-2", 32768, nil)
		pzBeat(t, fx, "pi", "pi-3", mib, mut) // joined late, holds nothing
		placeBlog(t, fx)
		putFleetRecord(t, fx, "blog", "c.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
		putFleetRecord(t, fx, "shop", "a.example.com", func(r *provision.Record) { r.FleetBox = "pi-1" })
		putFleetRecord(t, fx, "shop", "b.example.com", func(r *provision.Record) { r.FleetBox = "pi-2" })
		putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
		pzSet(t, fx, "sidekiq", "12g")
		return fx
	}
	notOnPi3 := func(t *testing.T, fx *consoleFixture) {
		t.Helper()
		for _, h := range []string{"a.example.com", "b.example.com"} {
			rec := shopRec(t, fx, h)
			if rec.FleetBox == "pi-3" || (rec.ReplicaAssignment != nil && rec.ReplicaAssignment.Contains("pi-3")) {
				t.Fatalf("%s names pi-3: label %q, assignment %+v", h, rec.FleetBox, rec.ReplicaAssignment)
			}
		}
	}
	for i, k := range kinds {
		t.Run(k.name, func(t *testing.T) {
			t.Run("refused", func(t *testing.T) {
				fx := world(t, fmt.Sprintf("code-pz-join-%d-view", i), k.mib, k.mut)
				ctx := context.Background()
				acct := pzAccount(t, fx)
				v, err := fx.srv.loadFleetView(ctx, "pi")
				if err != nil {
					t.Fatal(err)
				}
				want := map[string]bool{"pi-3": true}
				if got := fx.srv.recordDestinationsRefused(ctx, *shopRec(t, fx, "b.example.com"), "pi", v.Boxes); !maps.Equal(got, want) {
					t.Fatalf("relabel and drain refuse %v; want pi-3 alone", got)
				}
				policy, _, err := apppolicy.Get(ctx, fx.rel, fx.pub, fx.sqid, "shop", time.Now())
				if err != nil {
					t.Fatal(err)
				}
				if got := fx.srv.appDestinationsRefused(fx.srv.withAppPolicyPublished(ctx, acct, "shop", policy), acct, "shop", "pi", v.Boxes); !maps.Equal(got, want) {
					t.Fatalf("replica placement refuses %v; want pi-3 alone", got)
				}
			})
			t.Run("drain", func(t *testing.T) {
				fx := world(t, fmt.Sprintf("code-pz-join-%d-drain", i), k.mib, k.mut)
				if stuck, err := fx.srv.drainBox(context.Background(), "pi", "pi-2", nil); err != nil || len(stuck) != 0 {
					t.Fatalf("drain = %v, %v", stuck, err)
				}
				if b := shopRec(t, fx, "b.example.com"); b.FleetBox != "pi-1" {
					t.Fatalf("b drained to %q; want pi-1, never pi-3", b.FleetBox)
				}
				notOnPi3(t, fx)
			})
			t.Run("relabel", func(t *testing.T) {
				fx := world(t, fmt.Sprintf("code-pz-join-%d-relabel", i), k.mib, k.mut)
				pzBeatAt(t, fx, "pi", "pi-2", 32768, time.Now().Add(-2*time.Hour), nil) // lost
				relabelPass(t, fx)
				if b := shopRec(t, fx, "b.example.com"); b.FleetBox != "pi-1" {
					t.Fatalf("b relabelled to %q; want pi-1, never pi-3", b.FleetBox)
				}
				notOnPi3(t, fx)
			})
		})
	}
}

// TestDestinationUsesTheLargestOfWantedPublishedRecorded: each worker's
// requirement is the largest of the console's table, the bucket's policy
// and the console's recorded policy row, at both readers of it
// (appFleetRequirement and withAppPolicyPublished).
func TestDestinationUsesTheLargestOfWantedPublishedRecorded(t *testing.T) {
	sized := func(sizes map[string]string) apppolicy.Policy {
		return apppolicy.Policy{DefaultSize: "standard", ProcessSizes: sizes}
	}
	names := func(workers map[string]cgroup.Size) map[string]string {
		out := map[string]string{}
		for w, sz := range workers {
			out[w] = sz.Name
		}
		return out
	}
	for _, tc := range []struct {
		name                       string
		wanted, recorded, bucketed string
		want                       string
	}{
		{"wanted alone", "12g", "", "", "12g"},
		{"published alone", "", "", "12g", "12g"},
		{"recorded alone", "", "16g", "", "16g"},
		{"wanted largest", "24g", "12g", "8g", "24g"},
		{"published largest", "8g", "12g", "24g", "24g"},
		{"recorded largest", "8g", "24g", "12g", "24g"},
		{"none", "", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fx := newPolicyFx(t, "code-pz-max-"+strings.ReplaceAll(tc.name, " ", "-"))
			ctx := context.Background()
			acct := pzAccount(t, fx.consoleFixture)
			of := func(size string) map[string]string {
				if size == "" {
					return nil
				}
				return map[string]string{"sidekiq": size}
			}
			// Revision 1 is what the bucket keeps. Revision 2 is recorded by
			// the console (a door write that builds on it, so the row is this
			// holding's own), then its publication is undone, as a failed
			// publish leaves it. A policy write carries the table's sizes
			// (Task 14), so the table holds the recorded value while the
			// door writes, and the wanted one after.
			putShopPolicy(t, fx.consoleFixture, sized(of(tc.bucketed)))
			rev1, _, _ := fx.stored(t, "shop")
			putShopPolicy(t, fx.consoleFixture, sized(of(tc.recorded)))
			_, _, etag := fx.stored(t, "shop")
			pzSet(t, fx.consoleFixture, "sidekiq", tc.recorded)
			fx.mustPut(t, "shop", `{"default_size":"small"}`, policyIfMatch(etag))
			recorded, _, _ := fx.stored(t, "shop")
			if got := recorded.ProcessSizes["sidekiq"]; got != tc.recorded {
				t.Fatalf("the door's write carries sidekiq=%q; want the base's %q", got, tc.recorded)
			}
			_, cur, _ := fx.rel.Get(ctx, apppolicy.Key(fx.sqid, "shop"))
			if _, err := apppolicy.PutIfMatchETag(ctx, fx.rel, fx.priv, rev1, cur); err != nil {
				t.Fatal(err)
			}
			if row := fx.row(t, "shop"); row.Revision <= rev1.Revision {
				t.Fatalf("recorded revision %d; want it ahead of the bucket's %d", row.Revision, rev1.Revision)
			}
			pzSet(t, fx.consoleFixture, "sidekiq", tc.wanted)

			want := map[string]string{}
			if tc.want != "" {
				want["sidekiq"] = tc.want
			}
			a, ref := fx.srv.appFleetRequirement(ctx, acct, "shop")
			if ref != nil || !maps.Equal(names(a.workers), want) || a.required() != (tc.want != "") || a.ok {
				t.Fatalf("appFleetRequirement = %+v, %+v; want workers %v and no web fleet size", a, ref, want)
			}
			memo := fx.srv.withAppPolicyPublished(ctx, acct, "shop", &rev1)
			b, ref := fx.srv.appFleetRequirement(memo, acct, "shop")
			if ref != nil || !maps.Equal(names(b.workers), want) || b.required() != (tc.want != "") || b.ok {
				t.Fatalf("withAppPolicyPublished = %+v, %+v; want workers %v and no web fleet size", b, ref, want)
			}
			// The floor each asks: the process sizes floor with a worker, the
			// fleet sizes floor without.
			wantFloor := release.FleetSizesFloor
			if tc.want != "" {
				wantFloor = release.ProcessSizesFloor
			}
			if floor, _ := a.floor(); floor != wantFloor {
				t.Fatalf("floor = %s; want %s", floor, wantFloor)
			}
		})
	}

	// A table value that is not a fleet size is not skipped: the gate
	// refuses (fail closed).
	t.Run("unreadable", func(t *testing.T) {
		fx := newPolicyFx(t, "code-pz-max-unreadable")
		pzSet(t, fx.consoleFixture, "sidekiq", "enormous")
		a, ref := fx.srv.appFleetRequirement(context.Background(), pzAccount(t, fx.consoleFixture), "shop")
		if ref == nil || ref.Status != http.StatusServiceUnavailable || ref.Msg != policyReadFailedMsg || a.required() {
			t.Fatalf("a table size that is no fleet size = %+v, %+v; want 503 %q", a, ref, policyReadFailedMsg)
		}
	})
}

// TestDestinationRefusalNamesTheWorker (Review Focus 3): a size entry
// counts whether or not a release still declares its worker (no release of
// shop declares sidekiq or mail-jobs here), and each refusal names the
// worker it is about. The order of the box's facts: a platform box, then
// the floor (PZ-12), then host claims, gVisor and an unknown sandbox, then
// room.
func TestDestinationRefusalNamesTheWorker(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-pz-names", "pi-1")
	pzConsole(fx)
	acct := pzAccount(t, fx)
	putShopPolicy(t, fx, apppolicy.Policy{DefaultSize: "standard"})
	pzSet(t, fx, "sidekiq", "12g")
	pzSet(t, fx, "mail-jobs", "8g")
	box := func(mib int64, mut func(*sizeBox)) sizeBox {
		b := sizeBox{Box: "pi-9", TotalMiB: mib, fleet: "pi", atFleetFloor: true, atProcessFloor: true, sandboxKnown: true}
		if mut != nil {
			mut(&b)
		}
		return b
	}
	c12 := psfC12
	for _, tc := range []struct {
		name string
		dest sizeBox
		want string // "" admits
	}{
		{"room for both", box(32768, nil), ""},
		{"16 GiB holds each alone", box(16384, nil), ""},
		{"12 GiB holds mail-jobs, not sidekiq", box(12288, nil), pzC19("sidekiq", "12g")},
		{"8 GiB holds neither: the largest is named", box(8192, nil), pzC19("sidekiq", "12g")},
		{"no memory total", box(0, nil), pzC19("sidekiq", "12g")},
		{"a platform box", sizeBox{Box: "annie", TotalMiB: 65536, atFleetFloor: true, atProcessFloor: true, sandboxKnown: true}, pzC19("sidekiq", "12g")},
		{"below the floor", box(32768, func(b *sizeBox) { b.atProcessFloor = false }), c12},
		{"below the floor and too small", box(8192, func(b *sizeBox) { b.atProcessFloor = false }), c12},
		{"below the floor, its other facts unreported", box(32768, func(b *sizeBox) { b.atProcessFloor, b.sandboxKnown = false, false }), c12},
		{"host claims", box(32768, func(b *sizeBox) { b.hostClaims = true }), pzC19("sidekiq", "12g")},
		{"gVisor", box(32768, func(b *sizeBox) { b.gvisor = true }), pzC19("sidekiq", "12g")},
		{"sandbox not named", box(32768, func(b *sizeBox) { b.sandboxKnown = false }), pzC19("sidekiq", "12g")},
		// Below the fleet sizes floor matters only to web's fleet size.
		{"below the fleet sizes floor only", box(32768, func(b *sizeBox) { b.atFleetFloor = false }), ""},
	} {
		got := fx.srv.appDestinationRefusal(context.Background(), acct, "shop", tc.dest)
		if tc.want == "" {
			if got != nil {
				t.Errorf("%s = %d %q; want admitted", tc.name, got.Status, got.Msg)
			}
			continue
		}
		if got == nil || got.Status != http.StatusConflict || got.Msg != tc.want {
			t.Errorf("%s = %+v; want 409 %q", tc.name, got, tc.want)
		}
	}

	// The worker that does not fit is the one named, whichever is larger.
	pzSet(t, fx, "mail-jobs", "16g")
	if got := fx.srv.appDestinationRefusal(context.Background(), acct, "shop", box(16384, nil)); got == nil || got.Msg != pzC19("mail-jobs", "16g") {
		t.Fatalf("16 GiB with mail-jobs at 16g = %+v; want PZ-19 naming mail-jobs", got)
	}
	// Two of one size: the name decides, not map order.
	pzSet(t, fx, "mail-jobs", "12g")
	for range 20 {
		if got := fx.srv.appDestinationRefusal(context.Background(), acct, "shop", box(8192, nil)); got == nil || got.Msg != pzC19("mail-jobs", "12g") {
			t.Fatalf("8 GiB with two workers at 12g = %+v; want PZ-19 naming mail-jobs, the first by name", got)
		}
	}
	// A console below the floor refuses every box with PZ-12.
	fx.srv.consoleBuild = psfBelow
	if got := fx.srv.appDestinationRefusal(context.Background(), acct, "shop", box(32768, nil)); got == nil || got.Status != http.StatusConflict || got.Msg != c12 {
		t.Fatalf("a console at %s = %+v; want 409 PZ-12", psfBelow, got)
	}
	fx.srv.consoleBuild = release.ProcessSizesFloor

	// Through the real fleet read: a fleet whose one box is under host
	// claims, on gVisor or silent about its sandbox refuses the app.
	for name, mut := range map[string]func(*status.BoxMetrics){
		"host claims": func(m *status.BoxMetrics) { m.HostClaimEnabled = true },
		"gVisor": func(m *status.BoxMetrics) {
			m.Layout.ExecSandbox = &status.ExecSandbox{Configured: "gvisor", Effective: string(execsandbox.EffectiveGVisor), Ready: true}
		},
		"sandbox not named": func(m *status.BoxMetrics) { m.Layout.ExecSandbox = nil },
	} {
		pzBeat(t, fx, "pi", "pi-1", 32768, mut)
		got := fx.srv.appTargetRefusal(context.Background(), acct, "shop", registry.PlacementTarget("pi"))
		if got == nil || got.Status != http.StatusConflict || got.Msg != pzC19("mail-jobs", "12g") {
			t.Errorf("fleet pi with its box under %s = %+v; want 409 PZ-19", name, got)
		}
	}
	pzBeat(t, fx, "pi", "pi-1", 32768, func(m *status.BoxMetrics) { m.Release = psfBelow })
	if got := fx.srv.appTargetRefusal(context.Background(), acct, "shop", registry.PlacementTarget("pi")); got == nil || got.Msg != c12 {
		t.Errorf("fleet pi with its box at %s = %+v; want PZ-12", psfBelow, got)
	}
	pzBeat(t, fx, "pi", "pi-1", 32768, nil)
	if got := fx.srv.appTargetRefusal(context.Background(), acct, "shop", registry.PlacementTarget("pi")); got != nil {
		t.Errorf("fleet pi with a fit box = %+v; want admitted", got)
	}
	// A fleet of another account, and one with no box, cannot take it.
	sizeFleet(t, fx, "empty", fx.sqid)
	if got := fx.srv.appTargetRefusal(context.Background(), acct, "shop", registry.PlacementTarget("empty")); got == nil || got.Msg != pzC19("mail-jobs", "12g") {
		t.Errorf("a fleet with no box = %+v; want PZ-19", got)
	}
}

// TestAppWithNoRequirementPassesAsBefore: an app with no fleet size and no
// process size is not gated at all. It moves to the platform and to a
// fleet whose box is small, below every floor and silent about its
// sandbox, with no fleet lock taken; a cleared process size leaves nothing
// behind.
func TestAppWithNoRequirementPassesAsBefore(t *testing.T) {
	fx, token := pzMoveWorld(t, "code-pz-plain")
	acct := pzAccount(t, fx)
	// An old box: 4 GiB, at the record label floor, no sandbox report.
	sizeFleet(t, fx, "old", fx.sqid, "ol-1")
	writeFleetBoxOn(t, fx, "old", "ol-1", "", true, time.Now(), release.FleetRecordLabelFloor)
	pzSet(t, fx, "sidekiq", "12g")
	pzSet(t, fx, "sidekiq", "")
	fleetLock := 0
	fx.srv.replicaFloorHooks.sizeBeforeLock = func() { fleetLock++ }

	a, ref := fx.srv.appFleetRequirement(context.Background(), acct, "shop")
	if ref != nil || a.required() || a.ok || a.workers != nil {
		t.Fatalf("requirement = %+v, %+v; want none", a, ref)
	}
	for _, dest := range []sizeBox{{Box: "annie"}, {Box: "ol-1", fleet: "old", TotalMiB: 4096}} {
		if got := fx.srv.appDestinationRefusal(context.Background(), acct, "shop", dest); got != nil {
			t.Fatalf("destination %s = %+v; want admitted", dest.Box, got)
		}
	}
	for _, target := range []string{"fleet/old", "", "fleet/small"} {
		if code, out := pzPlace(t, fx, token, target); code != http.StatusOK {
			t.Fatalf("move to %q = %d %s", target, code, out)
		}
		if r := shopRec(t, fx, "a.example.com"); r.Region != target {
			t.Fatalf("the move to %q left the record at %q", target, r.Region)
		}
	}
	if ref := fx.srv.copiesFleetSizesBarrier(context.Background(), acct, "shop"); ref != nil {
		t.Fatalf("the copies barrier = %+v; want none", ref)
	}
	if fleetLock != 0 {
		t.Fatalf("the fleet lock was taken %d times for an app with no requirement", fleetLock)
	}
}

// TestOverCommitFigures: fleetSizeWarnings with process sizes counts one
// web overlap of a deploy, web twice and each worker once, and says so
// (PZ-17). With no process size the figure and the line are today's.
func TestOverCommitFigures(t *testing.T) {
	committed := int64(0)
	beat := status.Box{Label: "box-a", Metrics: &status.BoxMetrics{SizeCommittedMiB: &committed}}
	other := status.Box{Label: "box-b", Metrics: &status.BoxMetrics{SizeCommittedMiB: &committed}}
	// One 32 GiB box (budget 28672 MiB) holding shop's one copy, and a
	// second that holds none.
	boxes := []sizeBox{{Box: "box-a", TotalMiB: 32768, fleet: "pi", report: &beat}, {Box: "box-b", TotalMiB: 32768, fleet: "pi", report: &other}}
	recs := []provision.Record{{Host: "shop-a.example.com", App: "shop", Region: registry.PlacementTarget("pi"), FleetBox: "box-a", CreatedAt: time.Unix(1, 0)}}
	pz17 := func(figure int) []string {
		return []string{fmt.Sprintf("warning: during a deploy, web twice and the process sizes on box-a may add up to %d MiB, more than the 28672 MiB it can give. a process there may run out of memory", figure)}
	}
	for _, tc := range []struct {
		name      string
		web       string
		workers   map[string]string
		committed int64
		want      []string
	}{
		{"web 12g, sidekiq 12g", "12g", map[string]string{"sidekiq": "12g"}, 0, pz17(36864)},
		{"web 12g, sidekiq 8g", "12g", map[string]string{"sidekiq": "8g"}, 0, pz17(32768)},
		{"web 4g, sidekiq 4g", "4g", map[string]string{"sidekiq": "4g"}, 0, nil},
		{"web 4g, two workers", "4g", map[string]string{"sidekiq": "12g", "mail-jobs": "12g"}, 0, pz17(32768)},
		{"what else the box holds", "4g", map[string]string{"sidekiq": "4g"}, 20480, pz17(32768)},
		{"web standard, sidekiq 24g", "", map[string]string{"sidekiq": "24g"}, 0, nil},
		{"web standard, sidekiq 24g, a full box", "", map[string]string{"sidekiq": "24g"}, 4096, pz17(4096 + 2*512 + 24576)},
		// No process size: today's figure (web once) and today's line.
		{"no process size, over", "12g", nil, 20480, []string{"warning: sizes on box-a may now add up to 32768 MiB, more than the 28672 MiB it can give. an instance there may run out of memory"}},
		{"no process size, under", "12g", nil, 4096, nil},
		{"no process size, 12g alone", "12g", nil, 0, nil},
	} {
		committed = tc.committed
		got := fleetSizeWarnings(boxes, recs, apppolicy.Policy{DefaultSize: tc.web, ProcessSizes: tc.workers})
		if !slices.Equal(got, tc.want) {
			t.Errorf("%s: warnings %q; want %q", tc.name, got, tc.want)
		}
	}
	if std, _ := cgroup.SizeByName("standard"); std.Limit.MemoryMax>>20 != 512 {
		t.Fatalf("standard is %d MiB; the figures above assume 512", std.Limit.MemoryMax>>20)
	}
}
