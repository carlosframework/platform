//go:build linux

package host

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/managedboot"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// TestManagedJoinRootFirst (Astra R1 P1-1): a ready.json GET happens only
// in a tick where root has just answered managed and not admitted. A lost
// relay reply, a lost follow-up query and a root door down at arming all
// end in admission discovered from root, with the ready object then gone
// or mismatched, and zero further ready reads.
func TestManagedJoinRootFirst(t *testing.T) {
	ctx := context.Background()
	t0 := time.Date(2026, 11, 9, 12, 0, 0, 0, time.UTC)
	spoil := map[string]func(t *testing.T, f *joinFixture){
		"deleted":     func(t *testing.T, f *joinFixture) { _ = f.store.Store.Delete(ctx, managedReadyKeyFor(f.m.ID)) },
		"mismatched":  func(t *testing.T, f *joinFixture) { f.publish(t, []byte(`{"fleet":"other"}`)) },
		"unreachable": func(t *testing.T, f *joinFixture) { f.store.fail = true },
	}
	for name, after := range spoil {
		t.Run("lost relay reply/"+name, func(t *testing.T) {
			f := newJoinFixture(t)
			f.publish(t, f.m.Wire(t))
			f.door.loseReply, f.door.failAsksAfterCommit = true, 1
			j := f.join(t)
			if j.readyLeg(ctx, f.store, t0, 1, true) || !j.Joining() {
				t.Fatal("flipped on a lost reply")
			}
			reads := f.store.readyGets.Load()
			after(t, f)
			// Not due by serial or backstop: root's owed answer comes first.
			if !j.readyLeg(ctx, f.store, t0.Add(2*time.Second), 1, true) || j.Joining() {
				t.Fatal("admission not discovered from root")
			}
			for i := 0; i < 50; i++ {
				j.readyLeg(ctx, f.store, t0.Add(time.Duration(i)*time.Minute), int64(i+2), true)
			}
			if got := f.store.readyGets.Load(); got != reads || reads != 1 {
				t.Fatalf("ready reads %d after discovery (want 1 in all)", got)
			}
		})
		t.Run("lost follow-up query/"+name, func(t *testing.T) {
			f := newJoinFixture(t)
			f.publish(t, f.m.Wire(t))
			f.door.failAsksAfterCommit = 2
			j := f.join(t)
			if j.readyLeg(ctx, f.store, t0, 1, true) || !j.Joining() {
				t.Fatal("flipped without root's answer")
			}
			after(t, f)
			// Root still down: no remote read in that tick.
			if j.readyLeg(ctx, f.store, t0.Add(61*time.Second), 2, true) || f.store.readyGets.Load() != 1 {
				t.Fatalf("read ready.json while root's answer was owed: %d", f.store.readyGets.Load())
			}
			if !j.readyLeg(ctx, f.store, t0.Add(63*time.Second), 3, true) || j.Joining() || f.store.readyGets.Load() != 1 {
				t.Fatalf("admission not discovered from root without a read: %d reads", f.store.readyGets.Load())
			}
		})
		t.Run("root down at arming/"+name, func(t *testing.T) {
			f := newJoinFixture(t)
			if err := f.m.Commit(f.m.Wire(t)); err != nil {
				t.Fatal(err)
			}
			after(t, f)
			f.door.failAsks = 3
			j := newManagedJoinAt(context.Background(), f.m.Root, f.door, f.logf)
			if !j.Joining() {
				t.Fatal("admitted without root's answer")
			}
			for i := 0; i < 2; i++ {
				if j.readyLeg(ctx, f.store, t0.Add(time.Duration(i)*time.Minute), int64(i), true) {
					t.Fatal("flipped while root was down")
				}
			}
			if !j.readyLeg(ctx, f.store, t0.Add(2*time.Minute), 2, true) || j.Joining() {
				t.Fatal("admission not discovered from root")
			}
			if f.store.readyGets.Load() != 0 {
				t.Fatalf("%d ready reads on an admitted box", f.store.readyGets.Load())
			}
		})
	}
}

// TestManagedJoinRefused (ruling T3-Q2 restated): an identity that fails
// its checks and group admission on a managed box take one refused path,
// decided before admission is armed: every predicate closed, even over an
// already-admitted root; nothing read, relayed or asked after arming.
func TestManagedJoinRefused(t *testing.T) {
	ctx := context.Background()
	check := func(t *testing.T, j *managedJoin, f *joinFixture) {
		t.Helper()
		if j == nil || !j.refused {
			t.Fatalf("not refused: %+v", j)
		}
		svc, eb := &activator.Service{}, &activator.ExecBackend{}
		j.bind(svc, eb)
		rt := registry.Route{Host: "shop.example.com", Platform: true}
		if !j.Joining() || j.TenantAdmitted() || j.TenantAdmissionExempt(rt) || svc.TenantAdmitted() || svc.TenantAdmissionExempt(rt) || eb.TenantStartAllowed(rt) {
			t.Fatal("a refused join opened a predicate")
		}
		var cfg provision.ReconcileConfig
		managedJoinProvision(j, nil)(&cfg)
		if !cfg.Joining() {
			t.Fatal("reconcile not joining")
		}
		ran := false
		j.whenAdmitted(func() { ran = true })
		if f != nil {
			asks, admits := f.door.asks.Load(), f.door.admits.Load()
			for i := 0; i < 5; i++ {
				j.readyLeg(ctx, f.store, time.Now().Add(time.Duration(i)*time.Hour), int64(i), true)
			}
			if f.store.readyGets.Load() != 0 || f.door.admits.Load() != admits || f.door.asks.Load() != asks {
				t.Fatal("a refused join read, relayed or asked")
			}
		}
		if ran {
			t.Fatal("a refused join ran the admit callback")
		}
	}
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	absent := func(t *testing.T) string { return filepath.Join(t.TempDir(), "group.json") }
	invalid := func(t *testing.T) string {
		p := filepath.Join(t.TempDir(), "group.json")
		writeFileT(t, p, "{not a group marker")
		return p
	}
	// Through the production entry decision (decideAgentStartup), never an
	// error and never a group read on a managed box.
	cases := map[string]struct {
		getenv func(string) string
		marker func(t *testing.T) string
	}{
		"group admission":                     {env("CARLOS_GROUP_ADMISSION", "1"), absent},
		"group reference with missing marker": {env("CARLOS_BOX_REFERENCE", "group"), absent},
		"invalid marker":                      {env(), invalid},
		"group reference with invalid marker": {env("CARLOS_BOX_REFERENCE", "group", "CARLOS_GROUP_ADMISSION", "1"), invalid},
	}
	for name, tc := range cases {
		t.Run(name+" over an admitted root", func(t *testing.T) {
			f := newJoinFixture(t)
			f.publish(t, f.m.Wire(t))
			if err := f.m.Commit(f.m.Wire(t)); err != nil {
				t.Fatal(err)
			}
			st, err := decideAgentStartup(context.Background(), f.m.Root, tc.marker(t), tc.getenv, f.door, f.logf)
			if err != nil || st.groupBoot != nil {
				t.Fatalf("managed box: startup error %v group %v (the agent would exit)", err, st.groupBoot)
			}
			check(t, st.join, f)
			if !strings.Contains(f.logs.String(), "admission refused") {
				t.Fatalf("refusal not logged: %s", f.logs)
			}
		})
	}
	t.Run("identity with an error", func(t *testing.T) {
		root := t.TempDir()
		prev := managedIdentityAt
		managedIdentityAt = func(string) (managedboot.Identity, bool, error) {
			return managedboot.Identity{}, true, errors.New("managedboot: invalid managed box identity")
		}
		defer func() { managedIdentityAt = prev }()
		// A nil door: a refused join never asks root.
		st, err := decideAgentStartup(context.Background(), root, invalid(t), env("CARLOS_BOX_REFERENCE", "group"), nil, t.Logf)
		if err != nil {
			t.Fatal(err)
		}
		check(t, st.join, nil)
	})
	t.Run("managed without group configuration is not refused", func(t *testing.T) {
		f := newJoinFixture(t)
		st, err := decideAgentStartup(context.Background(), f.m.Root, absent(t), env(), f.door, f.logf)
		if err != nil || st.join == nil || st.join.refused || st.groupBoot != nil {
			t.Fatalf("%+v %v", st, err)
		}
	})
	t.Run("the managed entry never waits for a group reference", func(t *testing.T) {
		if managedEntryEnv(env("CARLOS_BOX_REFERENCE", "group"))("CARLOS_BOX_REFERENCE") != "" || groupReferenced(managedEntryEnv(env("CARLOS_BOX_REFERENCE", "group"))) {
			t.Fatal("the managed entry still sees the group reference")
		}
	})
}

// TestAgentStartupBYOUnchanged (Astra R2 P2-2 guard): a BYO box's startup
// decision is the existing group preflight exactly: the same errors (which
// RunAgent treats as fatal) and the same configuration, and no join.
func TestAgentStartupBYOUnchanged(t *testing.T) {
	root := t.TempDir() // no identity: BYO
	env := func(kv ...string) func(string) string {
		return func(k string) string {
			for i := 0; i+1 < len(kv); i += 2 {
				if kv[i] == k {
					return kv[i+1]
				}
			}
			return ""
		}
	}
	missing := filepath.Join(t.TempDir(), "group.json")
	bad := filepath.Join(t.TempDir(), "group.json")
	writeFileT(t, bad, "{not a group marker")
	for name, tc := range map[string]struct {
		getenv func(string) string
		marker string
	}{
		"group reference, missing marker": {env("CARLOS_BOX_REFERENCE", "group"), missing},
		"invalid marker":                  {env(), bad},
		"group admission without HA":      {env("CARLOS_BOX_REFERENCE", "group", "CARLOS_GROUP_ADMISSION", "1"), missing},
		"no group configuration":          {env(), missing},
	} {
		t.Run(name, func(t *testing.T) {
			door := &fakeRootDoor{}
			st, err := decideAgentStartup(context.Background(), root, tc.marker, tc.getenv, door, t.Logf)
			g, want := loadGroupConfigurationAt(tc.getenv, tc.marker)
			if st.join != nil || door.asks.Load() != 0 {
				t.Fatal("a BYO box got a managed join")
			}
			if (err == nil) != (want == nil) || (err != nil && err.Error() != want.Error()) {
				t.Fatalf("BYO preflight changed: got %v, main's %v", err, want)
			}
			if err == nil && (st.groupBoot == nil) != (g == nil) {
				t.Fatalf("BYO group configuration changed: %v vs %v", st.groupBoot, g)
			}
		})
	}
}

// TestManagedJoinWhenAdmittedOnce (Astra R1 P3-1): the boot-pass callback
// runs exactly once, whether admission lands before or after it is
// registered, or races the registration.
func TestManagedJoinWhenAdmittedOnce(t *testing.T) {
	ctx := context.Background()
	for _, order := range []string{"register first", "admit first", "both"} {
		t.Run(order, func(t *testing.T) {
			f := newJoinFixture(t)
			f.publish(t, f.m.Wire(t))
			j := f.join(t)
			runs := 0
			if order != "admit first" {
				j.whenAdmitted(func() { runs++ })
			}
			j.readyLeg(ctx, f.store, time.Now(), 1, true)
			j.markAdmitted()
			if order != "register first" {
				j.whenAdmitted(func() { runs++ })
			}
			want := 1
			if order == "both" {
				want = 2 // two registrations, one each
			}
			if runs != want {
				t.Fatalf("callbacks ran %d times, want %d", runs, want)
			}
		})
	}
}

// TestManagedJoinDrivesSurfaces (Fable R1 P2-3): the bound join refuses the
// real activator surfaces, not just their hooks: a request through the edge
// (503 starting), a worker wake, a scheduled delivery, and the exec
// backend's acquire and one-shot start; after admission the same hooks
// open.
func TestManagedJoinDrivesSurfaces(t *testing.T) {
	f := newJoinFixture(t)
	j := f.join(t)
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	rt := registry.Route{Host: "shop.example.com", Kind: "instance", App: "shop", Account: "bab", Status: "ready", Hibernate: true, Socket: "/run/carlos/shop.example.com.sock"}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	eb := &activator.ExecBackend{}
	svc := activator.New(activator.Config{}, eb, reg)
	opt := j.bind(svc, eb)
	e, err := edge.New(reg, svc)
	if err != nil {
		t.Fatal(err)
	}
	opt(e)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "https://"+rt.Host+"/", nil))
	if w.Code != 503 || w.Body.String() != "This service is starting. Try again later.\n" {
		t.Fatalf("edge while joining: %d %q", w.Code, w.Body.String())
	}
	worker := rt
	worker.Kind = "worker"
	if err := svc.WakeWorker(worker); !errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatalf("worker wake: %v", err)
	}
	w = httptest.NewRecorder()
	svc.ServeScheduled(w, httptest.NewRequest("POST", "https://"+rt.Host+"/", nil), rt, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("scheduled delivery proxied") }))
	if w.Code != 503 {
		t.Fatalf("scheduled delivery: %d", w.Code)
	}
	if _, err := eb.Acquire(context.Background(), rt); !errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatalf("exec acquire: %v", err)
	}
	if _, err := eb.StartCmd(context.Background(), rt, activator.CmdSpec{}); !errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatalf("exec one-shot start: %v", err)
	}
	f.publish(t, f.m.Wire(t))
	if !j.readyLeg(context.Background(), f.store, time.Now(), 1, true) {
		t.Fatal("no flip")
	}
	if !svc.TenantAdmitted() || !eb.TenantStartAllowed(rt) {
		t.Fatal("hooks still closed after admission")
	}
	if _, err := eb.Acquire(context.Background(), rt); errors.Is(err, activator.ErrTenantAdmission) {
		t.Fatal("exec acquire still refused for admission after the flip")
	}
}

// TestManagedNamedRecoveryGate (Fable R1 P2-3): the root pass's named-unit
// recovery asks root's gate first and recovers nothing while the managed
// box is joining; once admitted, recovery proceeds; ungated (BYO) as main.
func TestManagedNamedRecoveryGate(t *testing.T) {
	f := newJoinFixture(t)
	rt := registry.Route{Host: "api.shop.example.com", Unit: "shop-api.service"}
	n := namedUnitRecovery{gate: managedRootGateWith(f.m.Admission)}
	if !n.refusedByGate(rt) {
		t.Fatal("joining box: named-unit recovery not refused")
	}
	if err := f.m.Commit(f.m.Wire(t)); err != nil {
		t.Fatal(err)
	}
	if n.refusedByGate(rt) {
		t.Fatal("admitted box: named-unit recovery still refused")
	}
	if (namedUnitRecovery{}).refusedByGate(rt) {
		t.Fatal("ungated recovery refused")
	}
	// A root that cannot answer refuses too.
	doubt := namedUnitRecovery{gate: managedRootGateWith(func() (bool, bool, error) { return true, false, errors.New("doubt") })}
	if !doubt.refusedByGate(rt) {
		t.Fatal("root doubt did not refuse")
	}
}

// TestManagedNamedRecoveryPassOption (Astra R2 P2-3): the root pass's
// named-unit recovery, driven through passOption inside release.Pass, does
// no recovery work while the managed box is joining and repairs the unit
// once root has admitted it.
func TestManagedNamedRecoveryPassOption(t *testing.T) {
	e, u, c, source, pub := signedRecoveryFixture(t)
	rt, err := e.root.reg.Get(observedHost)
	if err != nil {
		t.Fatal(err)
	}
	c.history = func() (*release.RootHistoryPass, error) { return nil, os.ErrPermission }
	f := newJoinFixture(t)
	n := namedUnitRecovery{source: source, pub: pub, readLive: os.Readlink, gate: managedRootGateWith(f.m.Admission)}
	pass := func() error {
		return release.Pass(t.Context(), e.root.reg, e.store, pub, u.opt, nil,
			release.WithRootHistory(nil), n.passOption(e.root.reg, c, func(string) string { return "5s" }))
	}
	_ = pass()
	if len(u.effects) != 0 {
		t.Fatalf("joining box: named-unit recovery ran: %v", u.effects)
	}
	if live, err := release.LiveVersion(u.opt, rt.Host); err != nil || live != "v1" {
		t.Fatalf("joining box: live link moved to %s (%v)", live, err)
	}
	if err := f.m.Commit(f.m.Wire(t)); err != nil {
		t.Fatal(err)
	}
	if err := pass(); err != nil || len(u.effects) != 1 || u.exe != release.VersionPath(u.opt, rt.Account, "v2", rt.App) {
		t.Fatalf("admitted box: recovery did not repair the unit: effects=%v exe=%s err=%v", u.effects, u.exe, err)
	}
}
