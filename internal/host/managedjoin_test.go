//go:build linux

package host

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/managedboot/roottest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// fakeRootDoor is the root door over a fake managed root: real
// CommitAdmission and RootAdmission semantics, counted, with failures
// injectable.
type fakeRootDoor struct {
	m            *roottest.ManagedRoot
	admits, asks atomic.Int64
	failAdmit    bool
	// crashBeforeCommit loses the relay before root commits; loseReply
	// commits, then loses the reply.
	crashBeforeCommit, loseReply bool
	// failAsks fails the next n root queries; failAsksAfterCommit arms
	// failAsks with n once a relay commits.
	failAsks, failAsksAfterCommit int
}

func (d *fakeRootDoor) ManagedAdmit(_ context.Context, wire []byte) error {
	d.admits.Add(1)
	if d.failAdmit || d.crashBeforeCommit {
		return errors.New("instance control socket: connection reset")
	}
	if err := d.m.Commit(wire); err != nil {
		return err
	}
	if d.failAsksAfterCommit > 0 {
		d.failAsks, d.failAsksAfterCommit = d.failAsksAfterCommit, 0
	}
	if d.loseReply {
		return errors.New("instance control socket: reply lost")
	}
	return nil
}

func (d *fakeRootDoor) ManagedAdmission(context.Context) (bool, bool, error) {
	d.asks.Add(1)
	if d.failAsks > 0 {
		d.failAsks--
		return false, false, errors.New("instance control socket: connection refused")
	}
	return d.m.Admission()
}

// readyCountStore counts the ready object's reads.
type readyCountStore struct {
	release.Store
	readyGets atomic.Int64
	fail      bool
}

func (s *readyCountStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if strings.HasSuffix(key, "/ready.json") {
		s.readyGets.Add(1)
		if s.fail {
			return nil, "", errors.New("store door unavailable")
		}
	}
	return s.Store.Get(ctx, key)
}

type joinFixture struct {
	m     *roottest.ManagedRoot
	door  *fakeRootDoor
	store *readyCountStore
	logs  *strings.Builder
	mu    *sync.Mutex
}

func newJoinFixture(t *testing.T) *joinFixture {
	t.Helper()
	m := roottest.NewManagedRoot(t)
	prev := managedIdentityAt
	managedIdentityAt = func(r string) (managedboot.Identity, bool, error) {
		if r == m.Root {
			return m.ID, true, nil
		}
		return prev(r)
	}
	t.Cleanup(func() { managedIdentityAt = prev })
	return &joinFixture{m: m, door: &fakeRootDoor{m: m}, store: &readyCountStore{Store: release.NewDirStore(t.TempDir())}, logs: &strings.Builder{}, mu: &sync.Mutex{}}
}

func (f *joinFixture) logf(format string, args ...any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fmt.Fprintf(f.logs, format+"\n", args...)
}

func (f *joinFixture) join(t *testing.T) *managedJoin {
	t.Helper()
	j := newManagedJoinAt(context.Background(), f.m.Root, f.door, f.logf)
	if j == nil || j.refused {
		t.Fatalf("newManagedJoinAt: %+v", j)
	}
	return j
}

func (f *joinFixture) publish(t *testing.T, wire []byte) {
	t.Helper()
	key := managedReadyKeyFor(f.m.ID)
	_, etag, _ := f.store.Store.Get(context.Background(), key)
	if _, err := f.store.Store.Put(context.Background(), key, wire, etag); err != nil {
		t.Fatal(err)
	}
}

func (f *joinFixture) admissionFiles(t *testing.T) int {
	t.Helper()
	e, err := os.ReadDir(f.m.Path(managedboot.RootAdmissionDir))
	if err != nil {
		t.Fatal(err)
	}
	return len(e)
}

func TestManagedJoinReadyLeg(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	t.Run("read cadence", func(t *testing.T) {
		f := newJoinFixture(t)
		j := f.join(t)
		reads := func() int64 { return f.store.readyGets.Load() }
		steps := []struct {
			at     time.Duration
			serial int64
			ok     bool
			want   int64
		}{
			{0, 1, true, 1},                 // arming
			{2 * time.Second, 1, true, 1},   // same serial
			{30 * time.Second, 1, true, 1},  // still inside the backstop
			{32 * time.Second, 2, true, 2},  // changed serial
			{34 * time.Second, 2, true, 2},  // same again
			{60 * time.Second, 9, false, 2}, // serial read failed: backstop only
			{92 * time.Second, 9, false, 3}, // backstop
			{94 * time.Second, 2, true, 3},  // first good read after errors is the same serial
			{96 * time.Second, 3, true, 4},  // changed
		}
		for _, s := range steps {
			if j.readyLeg(ctx, f.store, t0.Add(s.at), s.serial, s.ok) {
				t.Fatal("flipped with no ready object")
			}
			if reads() != s.want {
				t.Fatalf("at %v: %d reads, want %d", s.at, reads(), s.want)
			}
		}
		if !j.Joining() || f.door.admits.Load() != 0 {
			t.Fatal("absent object relayed or flipped")
		}
	})
	t.Run("refused objects stay joining", func(t *testing.T) {
		f := newJoinFixture(t)
		_, foreign, _ := ed25519.GenerateKey(nil)
		other := func(mut func(*managedboot.ReadyRecord), key ed25519.PrivateKey) []byte {
			r := f.m.Ready
			mut(&r)
			w, err := managedboot.SignReady(key, r)
			if err != nil {
				t.Fatal(err)
			}
			return w
		}
		cases := map[string][]byte{
			"malformed":   []byte("{"),
			"unsigned":    []byte(`{"fleet":"shop","label":"box-1","op":"0123456789abcdef0123456789abcdef","ready_at":"2026-11-09T12:00:00Z"}`),
			"wrong key":   other(func(*managedboot.ReadyRecord) {}, foreign),
			"wrong fleet": other(func(r *managedboot.ReadyRecord) { r.Fleet = "other" }, f.m.Key),
			"wrong label": other(func(r *managedboot.ReadyRecord) { r.Label = "box-2" }, f.m.Key),
			"wrong op":    other(func(r *managedboot.ReadyRecord) { r.Op = strings.Repeat("a", 32) }, f.m.Key),
		}
		n := 0
		for name, wire := range cases {
			f.publish(t, wire)
			j := f.join(t)
			if j.readyLeg(ctx, f.store, t0.Add(time.Duration(n)*time.Hour), 1, true) || !j.Joining() {
				t.Fatalf("%s flipped", name)
			}
			n++
		}
		if f.door.admits.Load() != 0 || f.admissionFiles(t) != 0 {
			t.Fatalf("refused objects relayed %d times, %d files", f.door.admits.Load(), f.admissionFiles(t))
		}
		f.store.fail = true
		j := f.join(t)
		if j.readyLeg(ctx, f.store, t0, 1, true) || !j.Joining() {
			t.Fatal("5xx flipped")
		}
	})
	t.Run("root refusal and socket errors retry next due", func(t *testing.T) {
		f := newJoinFixture(t)
		f.publish(t, f.m.Wire(t))
		f.door.failAdmit = true
		j := f.join(t)
		admitted := 0
		j.whenAdmitted(func() { admitted++ })
		if j.readyLeg(ctx, f.store, t0, 1, true) || !j.Joining() || f.door.admits.Load() != 1 {
			t.Fatal("root refusal flipped or did not relay")
		}
		if j.readyLeg(ctx, f.store, t0.Add(10*time.Second), 1, true) || f.door.admits.Load() != 1 {
			t.Fatal("retried before due")
		}
		f.door.failAdmit = false
		f.door.failAsks = 1
		reads := f.store.readyGets.Load()
		if j.readyLeg(ctx, f.store, t0.Add(61*time.Second), 1, true) || !j.Joining() || f.store.readyGets.Load() != reads {
			t.Fatal("flipped, or read ready.json, without root's answer")
		}
		if !j.readyLeg(ctx, f.store, t0.Add(122*time.Second), 1, true) || j.Joining() || admitted != 1 {
			t.Fatalf("valid relay did not flip once: joining=%v onAdmit=%d", j.Joining(), admitted)
		}
		if f.admissionFiles(t) != 2 {
			t.Fatal("root did not commit")
		}
		if j.readyLeg(ctx, f.store, t0.Add(time.Hour), 2, true) || admitted != 1 {
			t.Fatal("admitted box read again or re-ran onAdmit")
		}
	})
	t.Run("only root's 200 flips the agent", func(t *testing.T) {
		f := newJoinFixture(t)
		f.publish(t, f.m.Wire(t))
		f.door.crashBeforeCommit = true
		j := f.join(t)
		if j.readyLeg(ctx, f.store, t0, 1, true) || !j.Joining() {
			t.Fatal("agent flipped before root committed")
		}
		if f.admissionFiles(t) != 0 {
			t.Fatal("files written")
		}
	})
}

func TestManagedAdmissionOneWay(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	f := newJoinFixture(t)
	f.publish(t, f.m.Wire(t))
	j := f.join(t)
	if !j.readyLeg(ctx, f.store, t0, 1, true) {
		t.Fatal("not admitted")
	}
	reads := f.store.readyGets.Load()
	for i := 0; i < 1000; i++ {
		j.readyLeg(ctx, f.store, t0.Add(time.Duration(i)*2*time.Second), int64(i+2), i%7 != 0)
	}
	if f.store.readyGets.Load() != reads {
		t.Fatalf("admitted box read ready.json %d more times", f.store.readyGets.Load()-reads)
	}
	// The ready object later deleted, rewritten, or the store gone: root's
	// record is the authority.
	_ = f.store.Store.Delete(ctx, managedReadyKeyFor(f.m.ID))
	f.publish(t, []byte(`{"fleet":"shop"}`))
	f.store.fail = true
	if j.Joining() {
		t.Fatal("box returned to joining")
	}
	if managed, admitted, err := f.m.Admission(); !managed || !admitted || err != nil {
		t.Fatalf("root record changed: %v %v %v", managed, admitted, err)
	}
	// Agent restart (and reboot: the same files): root's answer, no reads.
	asks := f.door.asks.Load()
	j2 := f.join(t)
	if j2.Joining() || f.door.asks.Load() != asks+1 {
		t.Fatal("restart did not take root's answer")
	}
	for i := 0; i < 100; i++ {
		j2.readyLeg(ctx, f.store, t0.Add(time.Duration(i)*time.Minute), int64(i), true)
	}
	if f.store.readyGets.Load() != reads {
		t.Fatal("restarted admitted agent read ready.json")
	}
	// Root-level tampering removes the record: joining again, reported.
	_ = os.Remove(f.m.Path(managedboot.AdmittedMarker))
	_ = os.Remove(f.m.Path(managedboot.AdmissionPath))
	j3 := f.join(t)
	if !j3.Joining() || !strings.Contains(f.logs.String(), "joining its fleet") {
		t.Fatalf("tampered box: joining=%v logs=%s", j3.Joining(), f.logs)
	}
	if managed, admitted, _ := f.m.Admission(); !managed || admitted {
		t.Fatal("root reports a tampered box admitted")
	}
}

func TestManagedJoinRebootMatrix(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	startRefused := func(t *testing.T, f *joinFixture) bool {
		t.Helper()
		s := &instancectl.Server{ManagedAdmission: f.m.Admission, ManagedAdmit: f.m.Commit}
		w := httptest.NewRecorder()
		s.Handler().ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/start?host=shop.example.com", nil))
		gate := managedRootGateWith(f.m.Admission)
		return w.Code == http.StatusConflict && gate() != nil
	}
	for _, boundary := range []string{"before ready", "after ready read, before relay", "after root commit, before flip", "after flip, before reconcile"} {
		t.Run(boundary, func(t *testing.T) {
			f := newJoinFixture(t)
			j := f.join(t)
			switch boundary {
			case "before ready":
			case "after ready read, before relay":
				f.publish(t, f.m.Wire(t))
				f.door.crashBeforeCommit = true
				j.readyLeg(ctx, f.store, t0, 1, true)
				f.door.crashBeforeCommit = false
			case "after root commit, before flip":
				f.publish(t, f.m.Wire(t))
				if err := f.m.Commit(f.m.Wire(t)); err != nil {
					t.Fatal(err)
				}
			case "after flip, before reconcile":
				f.publish(t, f.m.Wire(t))
				if !j.readyLeg(ctx, f.store, t0, 1, true) {
					t.Fatal("no flip")
				}
			}
			committed := f.admissionFiles(t) == 2
			if !committed && !startRefused(t, f) {
				t.Fatal("a start was allowed before root's durable record")
			}
			// The restart: a fresh agent over the same root.
			reads := f.store.readyGets.Load()
			r := f.join(t)
			var cfg provision.ReconcileConfig
			managedJoinProvision(r, nil)(&cfg)
			if committed {
				if r.Joining() || cfg.Joining() || f.store.readyGets.Load() != reads || startRefused(t, f) {
					t.Fatal("admission lost across the restart")
				}
				return
			}
			if !r.Joining() || !cfg.Joining() {
				t.Fatal("restart before root's record is not joining")
			}
			if boundary == "before ready" {
				f.publish(t, f.m.Wire(t))
			}
			if !r.readyLeg(ctx, f.store, t0.Add(time.Hour), 1, true) || r.Joining() || cfg.Joining() || startRefused(t, f) {
				t.Fatal("restarted agent did not reach admission")
			}
		})
	}
}

func TestManagedJoinBYOUnchanged(t *testing.T) {
	prev := managedIdentityAt
	managedIdentityAt = func(string) (managedboot.Identity, bool, error) { return managedboot.Identity{}, false, nil }
	defer func() { managedIdentityAt = prev }()
	door := &fakeRootDoor{}
	j := newManagedJoinAt(context.Background(), t.TempDir(), door, t.Logf)
	if j != nil || door.asks.Load() != 0 {
		t.Fatalf("byo: %v asks %d", j, door.asks.Load())
	}
	if j.Joining() || j.bind(&activator.Service{}, &activator.ExecBackend{}) != nil {
		t.Fatal("a nil join gates or binds")
	}
	svc, eb := &activator.Service{}, &activator.ExecBackend{}
	j.bind(svc, eb)
	if svc.TenantAdmittedFunc != nil || svc.TenantExempt != nil || eb.TenantStartAllowed != nil {
		t.Fatal("a nil join replaced the admission hooks")
	}
	called := false
	inner := func(*provision.ReconcileConfig) { called = true }
	var cfg provision.ReconcileConfig
	managedJoinProvision(nil, inner)(&cfg)
	if !called || cfg.Joining != nil {
		t.Fatal("byo provisioning changed")
	}
	if err := managedRootGateWith(func() (bool, bool, error) { return false, true, nil })(); err != nil {
		t.Fatal(err)
	}
	if err := managedGateStart(func(string) error { return nil })("shop.example.com"); err != nil {
		t.Fatal(err)
	}
	// The refused path (ruling T3-Q2 restated) is TestManagedJoinRefused.
}

func TestManagedJoinStartSurfaces(t *testing.T) {
	f := newJoinFixture(t)
	j := f.join(t)
	armedManagedJoin.Store(j)
	defer armedManagedJoin.Store(nil)
	svc, eb := &activator.Service{}, &activator.ExecBackend{}
	opt := j.bind(svc, eb)
	if opt == nil {
		t.Fatal("no edge admission option")
	}
	routes := []registry.Route{
		{Host: "shop.example.com", Kind: "instance"},
		{Host: "rootfs.shop.example.com", Kind: "instance", Runtime: registry.RuntimeRootfsV1},
		{Host: "side.shop.example.com", Kind: "sidecar"},
		{Host: "api.shop.example.com", Unit: "shop-api.service", Backing: registry.BackingUnit},
		{Host: "static.shop.example.com", Kind: "static"},
		{Host: "console.example.com", Platform: true},
	}
	starts := 0
	start := makeStartRoute(nil, func(string) error { starts++; return nil })
	gateErr := managedRootGateWith(f.m.Admission)
	unitOps := managedGatedUnitOps(gateErr, &appconfig.UnitOps{Restart: func(string) error { starts++; return nil }})
	selected := managedGateCallback(gateErr, func(context.Context, hostwrite.Selection) error { starts++; return nil })
	rootStart := managedGateErr(gateErr, func(string) error { starts++; return nil })
	bounceHost := managedGateStart(func(string) error { starts++; return nil })
	var cfg provision.ReconcileConfig
	managedJoinProvision(j, nil)(&cfg)
	check := func(open bool) {
		t.Helper()
		for _, rt := range routes {
			if svc.TenantAdmitted() != open || svc.TenantAdmissionExempt(rt) || eb.TenantStartAllowed(rt) != open {
				t.Errorf("%s: activator admitted=%v exempt=%v exec=%v, want open=%v", rt.Host, svc.TenantAdmitted(), svc.TenantAdmissionExempt(rt), eb.TenantStartAllowed(rt), open)
			}
		}
		// The edge's three questions: admitted, exempt, starting.
		if j.TenantAdmitted() != open || !j.TenantAdmissionStarting() {
			t.Error("edge would not answer 503 starting while joining")
		}
		if cfg.Joining() == open {
			t.Error("reconcile Joining wrong")
		}
		errs := []error{bounceHost("shop.example.com"), rootStart("console.service"), selected(context.Background(), hostwrite.Selection{}), unitOps.Restart("shop-api.service")}
		for i, err := range errs {
			if (err == nil) != open {
				t.Errorf("surface %d: err %v, want open=%v", i, err, open)
			}
		}
		if !open {
			if err := start("shop.example.com"); !errors.Is(err, errManagedJoining) {
				t.Errorf("makeStartRoute while joining: %v", err)
			}
		}
	}
	check(false)
	if starts != 0 {
		t.Fatalf("%d starts while joining", starts)
	}
	f.publish(t, f.m.Wire(t))
	if !j.readyLeg(context.Background(), f.store, time.Now(), 1, true) {
		t.Fatal("no flip")
	}
	check(true)
	if starts != 4 {
		t.Fatalf("%d starts after admission, want 4", starts)
	}
}

// conditionedUnits is plan14's fake systemd with the unit condition
// applied from a real installed unit tree: a start or restart job of a
// unit whose ConditionPathExists= is unmet is skipped, as systemd does it
// (exit 0, the unit left inactive, nothing runs).
type conditionedUnits struct {
	*plan14RestartUnits
	tree    unitTree
	t       *testing.T
	skipped []string
}

func (c *conditionedUnits) Restart(unit string) error {
	if !c.tree.conditionMet(c.t, unit) {
		c.skipped = append(c.skipped, unit)
		c.props.ActiveState, c.props.SubState, c.props.MainPID = "inactive", "dead", 0
		return nil
	}
	return c.plan14RestartUnits.Restart(unit)
}

func (c *conditionedUnits) TryRestart(unit string) error { return c.Restart(unit) }

// conditionTree is the managed unit tree, published by bootstrap's gated
// install plan, with a named unit unit declared.
func conditionTree(t *testing.T, unit string) unitTree {
	t.Helper()
	root := t.TempDir()
	stubManagedIdentity(t, root)
	writeFileT(t, filepath.Join(root, "etc/carlos/named-units.json"), `{"schema":1,"units":[{"host":"`+observedHost+`","account":"bab","app":"console","unit":"`+unit+`"}]}`)
	if err := bootstrap(root, nil); err != nil {
		t.Fatal(err)
	}
	writeFileT(t, filepath.Join(root, "etc/systemd/system", unit), "[Service]\nExecStart=/opt/carlos/live/console\n")
	return unitTree{root: root}
}

func admitTree(t *testing.T, tree unitTree) {
	t.Helper()
	writeFileT(t, filepath.Join(tree.root, managedboot.AdmittedMarker), "")
}

func TestManagedRestartOnlyPassUnmet(t *testing.T) {
	e, rt, u, c, _ := plan14AdoptionFixture(t)
	tree := conditionTree(t, rt.Unit)
	sys := &conditionedUnits{plan14RestartUnits: u, tree: tree, t: t}
	if err := release.PointLive(context.Background(), nil, u.opt, rt.Host, rt.Account, "v1", rt.App); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	marks := filepath.Join(t.TempDir(), "restart-marks.json")
	restart := rootRestartRouteWith(e.root.reg, sys, u.opt, func(string) string { return "5s" }, nil, c)
	// The real -restart-only composition: restart-mark selection over the
	// registry's routes, then rootRestartRouteWith's dispatch.
	pass := func() {
		routes, err := e.root.reg.List()
		if err != nil {
			t.Fatal(err)
		}
		restartPass(ctx, routes, e.store, marks, restart)
	}
	bump := func(n int) {
		key := release.RestartGenKey(rt.Account, rt.App)
		_, etag, _ := e.store.Get(ctx, key)
		if _, err := e.store.Put(ctx, key, []byte(fmt.Sprintf(`{"gen":%d}`, n)), etag); err != nil {
			t.Fatal(err)
		}
	}
	pass() // seeds the marks: cycles nothing
	initial := u.props
	bump(1)
	pass()
	if len(sys.skipped) == 0 || len(u.effects) != 0 || u.props.ActiveState == "active" {
		t.Fatalf("joining restart request ran a process: skipped=%v effects=%v state=%s", sys.skipped, u.effects, u.props.ActiveState)
	}
	// Admitted: the next restart request, through the same composition,
	// starts the unit (from the state the fixture left it in before the
	// skipped job stopped it).
	admitTree(t, tree)
	u.props = initial
	c.started = &sync.Map{}
	bump(2)
	pass()
	if u.props.ActiveState != "active" || u.props.MainPID <= 0 || len(u.effects) == 0 {
		t.Fatalf("admitted restart request did not start the unit: %+v %v", u.props, u.effects)
	}
}

func TestManagedRollbackRecoveryUnmet(t *testing.T) {
	e, rt, u, c, pub := plan14AdoptionFixture(t)
	u.crashNew = true
	forward := rootRestartRouteWith(e.root.reg, u, u.opt, func(string) string { return "5s" }, nil, c)
	crashed := errors.New("root process exited")
	func() {
		defer func() {
			if got := recover(); got != crashed {
				t.Fatalf("crash boundary: %v", got)
			}
		}()
		_ = release.Pass(t.Context(), e.root.reg, e.store, pub, u.opt, func(host string) error {
			_ = forward(host)
			panic(crashed)
		}, release.BakeDir(e.bake), release.WithRestartFailurePropagation())
	}()
	s, err := c.attempts()
	if err != nil {
		t.Fatal(err)
	}
	a, err := readRollbackAttempt(s, rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	a.Recovering = true
	if err := writeRollbackState(s, rollbackJournalKey(rt.Host), a); err != nil {
		t.Fatal(err)
	}
	if err := release.PointLive(context.Background(), nil, u.opt, rt.Host, rt.Account, "v1", rt.App); err != nil {
		t.Fatal(err)
	}
	tree := conditionTree(t, rt.Unit)
	sys := &conditionedUnits{plan14RestartUnits: u, tree: tree, t: t}
	before := len(u.effects)
	c.started = &sync.Map{}
	_ = recoverRootRestarts(context.Background(), sys, u.opt, func(string) string { return "5s" }, c, hostwrite.Config{})
	for _, eff := range u.effects[before:] {
		if strings.HasPrefix(eff, "restart ") {
			t.Fatalf("joining recovery restarted the unit: %v", u.effects[before:])
		}
	}
	if len(sys.skipped) == 0 || u.props.MainPID > 0 {
		t.Fatalf("joining recovery ran the unit: skipped=%v effects=%v pid=%d", sys.skipped, u.effects[before:], u.props.MainPID)
	}
	// The resume ends the attempt (settleRollbackAttempt runs on every
	// resume, as on main) without verifying anything: the unit never ran.
	if a, err = readRollbackAttempt(s, rt.Host); err != nil || a.Verified {
		t.Fatalf("joining recovery verified a unit that never ran: %+v %v", a, err)
	}
	// Admitted: the next production root pass (release.Pass with the root
	// pass's forward restart and rollback restart over the same systemd)
	// brings the unit up on the correct bound version: the crashing v2 is
	// rolled back and v1 runs.
	admitTree(t, tree)
	u.props.ActiveState, u.props.SubState = "failed", "failed"
	c.started = &sync.Map{}
	forward = rootRestartRouteWith(e.root.reg, sys, u.opt, func(string) string { return "5s" }, nil, c)
	rollback := rollbackUnitRestart(e.root.reg, sys, u.opt, func(string) string { return "5s" }, c)
	_ = release.Pass(context.Background(), e.root.reg, e.store, pub, u.opt, forward,
		release.BakeDir(e.bake), release.WithRestartFailurePropagation(), release.WithRollbackRestart(rollback))
	if u.props.MainPID <= 0 || u.props.ActiveState != "active" || u.exe != release.VersionPath(u.opt, "bab", "v1", "console") {
		t.Fatalf("admitted root pass did not run the bound version: %+v exe %s effects %v", u.props, u.exe, u.effects)
	}
}

// TestManagedJoinLiveServices: the join gates only the tenant start
// surfaces. The status heartbeat, tunnel dial, store-door reads, system
// pointer leg and probe paths never consult it, so they run while joining.
// A syntax witness over the package: every function that asks the join is
// one of the listed gates.
func TestManagedJoinLiveServices(t *testing.T) {
	allowed := map[string]bool{
		// agent.go
		"runAgent": true, "makeStartRoute": true, "syncExecSerializedFiltered": true, "fastConvergeLoop": true, "fastTick": false,
		// confignew.go: the config leg's own restart, for the routes the
		// pass set's reconcile just minted (#1653)
		"newConfigFirst": true,
		// managedjoin.go
		"managedJoiningNow": true, "managedGateStart": true, "newManagedJoin": true, "newManagedJoinAt": true,
	}
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = file
	}
	asks := regexp.MustCompile(`^(managedJoiningNow|armedManagedJoin|managedGateStart|newManagedJoin)$`)
	found := map[string]bool{}
	{
		for name, file := range files {
			for _, decl := range file.Decls {
				fn, ok := decl.(*ast.FuncDecl)
				if !ok || fn.Body == nil {
					continue
				}
				ast.Inspect(fn.Body, func(n ast.Node) bool {
					if id, ok := n.(*ast.Ident); ok && asks.MatchString(id.Name) {
						found[fn.Name.Name] = true
						if !allowed[fn.Name.Name] {
							t.Errorf("%s: %s asks the managed join (%s); only tenant start gates may", name, fn.Name.Name, id.Name)
						}
					}
					return true
				})
			}
		}
	}
	for _, want := range []string{"runAgent", "makeStartRoute", "syncExecSerializedFiltered", "fastConvergeLoop", "newConfigFirst"} {
		if !found[want] {
			t.Errorf("%s no longer asks the join", want)
		}
	}
	// fastTick asks only through d.managedReady, after the serial read, and
	// runs every other leg whatever it answers.
	d := newFastFixture(t).deps(nil)
	legs := 0
	d.managedReady = func(context.Context, time.Time, int64, bool) { legs++ }
	d.restartGain = func(context.Context, time.Time) { legs++ }
	fastTick(context.Background(), d, time.Now())
	if legs != 2 {
		t.Fatalf("fastTick ran %d of the 2 legs", legs)
	}
}
