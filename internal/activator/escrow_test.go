package activator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// Durability 3a, Task 4: the sealed escrow of every other activator host.
// Every witness here runs through the production backend: the real
// ExecBackend with a files store and an escrow key, the real launch
// preparation (prepareKeyedAt) or the real Service wake, and the real
// sweep.

const escrowHost = "shop.example.com"

// escrowBackend is a production-shaped ExecBackend for a host that is not
// HA, on the nested layout: haBackendEmptyIndex's wiring (a DirStore files
// store, an escrow key, the registry holding the row), with the record and
// the lifetime index saying the host is not HA, a run directory short
// enough for the launch path's unix sockets, and the host's instance lease
// held through the production Acquire, as a wake holds it before it
// prepares.
func escrowBackend(t *testing.T, host string) (*ExecBackend, registry.Route) {
	t.Helper()
	b, rt := haBackendEmptyIndex(t, host)
	notHA(b, host)
	run, err := os.MkdirTemp("", "esc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(run) })
	b.RunDirOverride = run
	rt.Socket = nestedRoute(b, host).Socket
	if err := b.Registry.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	holdLease(t, b, rt)
	return b, rt
}

// notHA makes the deployment store's record and the lifetime index say
// host is not HA.
func notHA(b *ExecBackend, host string) {
	h := haFixOf(b)
	h.mu.Lock()
	h.records[host] = haRecord(host, false)
	h.mu.Unlock()
	b.Lifetimes.Merge(map[string]provision.Record{host: haRecord(host, false)})
}

// escrowService is haService for a host that is not HA: the real Service
// wake through the legacy lease, the nested start and the files store the
// lease shares.
func escrowService(t *testing.T, host string) *haSvc {
	t.Helper()
	s := haService(t, host)
	s.b.Lifetimes = &provision.LifetimeIndex{}
	notHA(s.b, host)
	return s
}

// restartEscrow is the agent restarted on the same box: the old agent's
// leases end, and a new backend over the same data directory, files store,
// key, registry and index has no memory of the old one (and holds no
// lease until it acquires one).
func restartEscrow(t *testing.T, b *ExecBackend) *ExecBackend {
	t.Helper()
	var held []*execLease
	b.escrow.with(func() {
		for _, l := range b.escrow.leases {
			held = append(held, l)
		}
	})
	for _, l := range held {
		_ = l.Release(context.Background())
	}
	return backendLike(t, b)
}

// backendLike is a second backend over b's data, store, key, registry and
// index.
func backendLike(t *testing.T, b *ExecBackend) *ExecBackend {
	t.Helper()
	nb := testExecBackend(t)
	nb.Cfg = b.Cfg
	nb.OptDir, nb.DataDir, nb.RunDirOverride = b.OptDir, b.DataDir, b.RunDirOverride
	nb.FilesStore, nb.EscrowKeys, nb.Registry, nb.Lifetimes = b.FilesStore, b.EscrowKeys, b.Registry, b.Lifetimes
	nb.Control, nb.StartupSwept = b.Control, b.StartupSwept
	haFixtures.Store(nb, haFixOf(b))
	t.Cleanup(func() { haFixtures.Delete(nb) })
	return nb
}

// otherBox is a second box of the same deployment publishing the same
// host: its own data directory, the same files store and key.
func otherBox(t *testing.T, b *ExecBackend, rt registry.Route) (*ExecBackend, registry.Route) {
	t.Helper()
	ob := backendLike(t, b)
	ob.DataDir = filepath.Join(t.TempDir(), "data")
	if err := os.MkdirAll(ob.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ort := rt
	ort.DBPath = provision.NestedDBPath(ob.DataDir, rt.Host)
	return ob, ort
}

func envFileBytes(t *testing.T, b *ExecBackend, rt registry.Route) string {
	t.Helper()
	raw, err := os.ReadFile(b.pathsFor(rt).envFile)
	if errors.Is(err, os.ErrNotExist) {
		return ""
	}
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// sealedItem is the plaintext of the host's sealed item in the bucket, ""
// when the manifest holds none.
func sealedItem(t *testing.T, b *ExecBackend, rt registry.Route, item string) string {
	t.Helper()
	ctx := context.Background()
	m := loadManifest(t, b, rt)
	if _, ok := m.Platform[item]; !ok {
		return ""
	}
	plain, err := hostfiles.ReadSealed(ctx, b.FilesStore, b.filesPrefix(rt.Host), m, item, nil, sealerOf(t, b, rt))
	if err != nil {
		t.Fatal(err)
	}
	return string(plain)
}

func mustPublish(t *testing.T, b *ExecBackend, rt registry.Route) {
	t.Helper()
	exists, err := b.publishEscrow(context.Background(), rt, nil)
	if err != nil || !exists {
		t.Fatalf("publish: exists %v, %v", exists, err)
	}
}

// launchToken is the CARLOS_ADMIN_TOKEN of the launch file root was last
// handed for rt's run role.
func launchToken(t *testing.T, b *ExecBackend, rt registry.Route) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(b.pathsFor(rt).dataDir, instancectl.LaunchFileName(instancectl.RoleRun)))
	if err != nil {
		t.Fatal(err)
	}
	var l instancectl.Launch
	if err := json.Unmarshal(raw, &l); err != nil {
		t.Fatal(err)
	}
	for _, kv := range l.Env {
		if v, ok := strings.CutPrefix(kv, "CARLOS_ADMIN_TOKEN="); ok {
			return v
		}
	}
	return ""
}

// escrowCountingStore counts every request a files store is asked.
type escrowCountingStore struct {
	release.Store
	gets, puts, others atomic.Int64
}

func (s *escrowCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets.Add(1)
	return s.Store.Get(ctx, key)
}

func (s *escrowCountingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.puts.Add(1)
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *escrowCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.others.Add(1)
	return s.Store.List(ctx, prefix)
}

// switchingPuts is a files store that refuses every write while failing
// is set.
type switchingPuts struct {
	release.Store
	failing atomic.Bool
}

func (s *switchingPuts) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if s.failing.Load() {
		return "", errors.New("store unavailable")
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

const (
	envA = "CARLOS_ADMIN_TOKEN=tok-a\nCARLOS_INSTANCE_KEY=key-a\n"
	// envB is A edited: the same minted secrets (write-once against the
	// escrow, fix round 3) and an editable line of its own.
	envB = envA + "SHOP_MODE=b\n"
)

// The escrow publishes the env and the trio sealed, in both layouts, and
// no object under the prefix holds a secret's bytes.
func TestEscrowPublishesSealedEnvAndTrio(t *testing.T) {
	for _, layout := range []string{"nested", "flat"} {
		t.Run(layout, func(t *testing.T) {
			b, rt := escrowBackend(t, escrowHost)
			if layout == "flat" {
				flattenRoute(t, b, &rt)
				if err := b.Registry.Upsert(rt); err != nil {
					t.Fatal(err)
				}
			}
			if !b.escrowEligible(rt) {
				t.Fatal("the fixture's row is not eligible")
			}
			writeEnv(t, b, rt, envA)
			writeFiles(t, b, rt, map[string]string{"instance.key": "ik-secret", "report.token": "rt-secret", "a.txt": "app"})
			mustPublish(t, b, rt)
			m := loadManifest(t, b, rt)
			for item, want := range map[string]string{hostfiles.SealedEnvItem: envA, "instance.key.sealed": "ik-secret", "report.token.sealed": "rt-secret"} {
				if got := sealedItem(t, b, rt, item); got != want {
					t.Errorf("%s: %q, want %q", item, got, want)
				}
			}
			if _, ok := m.Platform[hostfiles.CutoverItem]; !ok {
				t.Error("no cutover marker beside the first sealed item")
			}
			if _, ok := m.Platform[hostfiles.EnvItem]; ok || len(liveEntries(m)) != 0 {
				t.Errorf("raw items published: platform %v, entries %v", m.Platform, liveEntries(m))
			}
			for key, body := range prefixObjects(t, b, rt) {
				for _, secret := range []string{"tok-a", "key-a", "ik-secret", "rt-secret"} {
					if bytes.Contains(body, []byte(secret)) {
						t.Errorf("%s holds %s in plain", key, secret)
					}
				}
			}
			if _, err := os.Stat(escrowLedgerPath(b.DataDir, rt.Host)); err != nil {
				t.Errorf("no ledger after the commit: %v", err)
			}
		})
	}
}

// An unchanged host costs nothing, across a restart too: the new agent's
// first sweep reads the ledger and the local files, and makes no request.
func TestUnchangedEscrowMakesNoRequestAfterARestart(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik"})
	if rep := b.EscrowSweep(context.Background(), []registry.Route{rt}); rep.Published != 1 || len(rep.Failing) != 0 {
		t.Fatalf("the first sweep: %+v", rep)
	}
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	cs := &escrowCountingStore{Store: b.FilesStore}
	nb.FilesStore = cs
	for i := 0; i < 2; i++ {
		rep := nb.EscrowSweep(context.Background(), []registry.Route{rt})
		if rep.Unchanged != 1 || rep.Published != 0 || len(rep.Failing) != 0 {
			t.Fatalf("sweep %d after the restart: %+v", i, rep)
		}
	}
	if g, p, o := cs.gets.Load(), cs.puts.Load(), cs.others.Load(); g != 0 || p != 0 || o != 0 {
		t.Fatalf("unchanged sweeps made %d GETs, %d PUTs, %d other requests", g, p, o)
	}
}

// Eligibility is the row's and the box's layout facts': an HA row, a
// replica, a sidecar, a held row, a fenced or unit-backed row is never
// escrowed, and the sweep publishes nothing for any of them.
func TestEscrowEligibilitySkipsWhatItMustNot(t *testing.T) {
	b, base := escrowBackend(t, escrowHost)
	if !b.escrowEligible(base) {
		t.Fatal("the base row is not eligible")
	}
	writeEnv(t, b, base, envA)
	for _, tc := range []struct {
		name   string
		change func(rt *registry.Route)
		fence  bool
	}{
		{name: "ha", change: func(rt *registry.Route) { rt.HA = true }},
		{name: "replica", change: func(rt *registry.Route) { rt.Replica = true }},
		{name: "sidecar", change: func(rt *registry.Route) { rt.Kind = "sidecar" }},
		{name: "hold", change: func(rt *registry.Route) { rt.Status, rt.HoldOp = "moving", "move" }},
		{name: "unit", change: func(rt *registry.Route) { rt.Backing = registry.BackingUnit }},
		{name: "fenced", fence: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rt := base
			if tc.change != nil {
				tc.change(&rt)
			}
			if tc.fence {
				b.LayoutFacts.Journal = func(string) bool { return true }
				t.Cleanup(func() { b.LayoutFacts.Journal = nil })
			}
			if b.escrowEligible(rt) {
				t.Fatal("eligible")
			}
			if rep := b.EscrowSweep(context.Background(), []registry.Route{rt}); rep.Published+rep.Unchanged+rep.Deferred != 0 || len(rep.Failing) != 0 {
				t.Fatalf("the sweep visited it: %+v", rep)
			}
			if objs := prefixObjects(t, b, rt); len(objs) != 0 {
				t.Fatalf("published %d objects", len(objs))
			}
		})
	}
}

// A box with a files store and no sealing key, whose bucket holds an
// escrow for the host (P1-1's rebuilt box): it never restores, never mints
// and never makes the host's first launch, through the real wake and the
// backfill. With a ledger and a complete local env it launches.
func TestNotReadyRefusesRestoreMintAndFirstLaunch(t *testing.T) {
	ctx := context.Background()
	s := escrowService(t, escrowHost)
	writeEnv(t, s.b, s.rt, envA)
	holdLease(t, s.b, s.rt)
	mustPublish(t, s.b, s.rt)
	ledger := escrowLedgerPath(s.b.DataDir, s.rt.Host)
	kept, err := os.ReadFile(ledger)
	if err != nil {
		t.Fatal(err)
	}
	nb := restartEscrow(t, s.b)
	s.b = nb
	s.wire(nb)
	s.a = newTrackedService(t, Config{Bucket: nb.Cfg.Bucket, Idle: time.Hour}, nb, nb.Registry)
	t.Cleanup(s.abandon)
	nb.EscrowKeys = appconfig.Keys{}
	if nb.escrowModeOf(s.rt) != escrowNoKey {
		t.Fatalf("mode %v", nb.escrowModeOf(s.rt))
	}
	if ok, err := s.a.SecretsEscrowed(ctx, s.rt); !ok || err != nil {
		t.Fatalf("SecretsEscrowed %v, %v", ok, err)
	}

	// The env is gone and the escrow is in the bucket: no restore, no
	// mint, no launch.
	if err := os.Remove(nb.pathsFor(s.rt).envFile); err != nil {
		t.Fatal(err)
	}
	if _, err := s.wakeForTest(ctx); !errors.Is(err, ErrEscrowNotReady) {
		t.Fatalf("wake with the env gone: %v", err)
	}
	if exists(nb.pathsFor(s.rt).envFile) || spawns(nb) != 0 {
		t.Fatalf("env written %v, spawns %d", exists(nb.pathsFor(s.rt).envFile), spawns(nb))
	}

	// No ledger: a complete env is not enough for the host's first launch
	// from this box while the bucket holds an escrow.
	if err := os.Remove(ledger); err != nil {
		t.Fatal(err)
	}
	writeEnv(t, nb, s.rt, envA)
	if _, err := s.wakeForTest(ctx); !errors.Is(err, ErrEscrowNotReady) {
		t.Fatalf("wake with no ledger: %v", err)
	}

	// A mint is refused: the backfill writes nothing.
	writeEnv(t, nb, s.rt, "CARLOS_ADMIN_TOKEN=tok-a\n")
	if _, err := nb.BackfillInstanceKey(ctx, s.rt); !errors.Is(err, ErrEscrowNotReady) {
		t.Fatalf("backfill: %v", err)
	}
	if got := envFileBytes(t, nb, s.rt); got != "CARLOS_ADMIN_TOKEN=tok-a\n" {
		t.Fatalf("the backfill changed the env: %q", got)
	}

	// A ledger and a complete env: the launch goes ahead.
	if err := os.WriteFile(ledger, kept, 0o600); err != nil {
		t.Fatal(err)
	}
	writeEnv(t, nb, s.rt, envA)
	if e, err := s.wakeForTest(ctx); err != nil || e == nil {
		t.Fatalf("wake with a ledger and a complete env: %v", err)
	}
	if got := envFileBytes(t, nb, s.rt); got != envA {
		t.Fatalf("env %q", got)
	}
}

// A box with a files store and no sealing key, whose bucket holds no
// escrow for the host: the host launches and mints exactly as before 3a,
// nothing is published, and a launch of a host already minted costs one
// manifest GET.
func TestNoKeyAndNoEscrowLaunchesAsBefore(t *testing.T) {
	ctx := context.Background()
	s := escrowService(t, escrowHost)
	store := s.b.FilesStore
	cs := &escrowCountingStore{Store: store}
	s.b.FilesStore, s.b.EscrowKeys = cs, appconfig.Keys{}
	e, err := s.wakeForTest(ctx)
	if err != nil {
		t.Fatalf("wake: %v\n%s", err, s.ctl.joined())
	}
	if v := envValues(t, s.b, s.rt, "CARLOS_ADMIN_TOKEN", InstanceKeyVar); v[0] == "" || v[1] == "" || launchToken(t, s.b, s.rt) != v[0] {
		t.Fatalf("the launch did not mint as before: %v, launch token %q", v, launchToken(t, s.b, s.rt))
	}
	if cs.puts.Load() != 0 || len(prefixObjects(t, s.b, s.rt)) != 0 {
		t.Fatalf("published: %d PUTs, objects %v", cs.puts.Load(), prefixObjects(t, s.b, s.rt))
	}
	if _, err := os.Stat(escrowLedgerPath(s.b.DataDir, s.rt.Host)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a ledger was written: %v", err)
	}
	if rep := s.b.EscrowSweep(ctx, []registry.Route{s.rt}); rep.Published+rep.Unchanged+rep.Deferred != 0 || len(rep.Failing) != 0 {
		t.Fatalf("the sweep ran: %+v", rep)
	}
	s.stopForTest(e)
	// The next launch, with both secrets on disk: one GET, and the token
	// is the first launch's.
	tok := launchToken(t, s.b, s.rt)
	before := cs.gets.Load()
	if _, err := s.wakeForTest(ctx); err != nil {
		t.Fatalf("the second wake: %v", err)
	}
	if got := cs.gets.Load() - before; got != 1 {
		t.Fatalf("the second launch read the bucket %d times, want 1", got)
	}
	if launchToken(t, s.b, s.rt) != tok || cs.puts.Load() != 0 {
		t.Fatalf("token %q, want %q; %d PUTs", launchToken(t, s.b, s.rt), tok, cs.puts.Load())
	}
	// The backfill mints as before.
	writeEnv(t, s.b, s.rt, "CARLOS_ADMIN_TOKEN="+tok+"\n")
	if got, err := s.b.BackfillInstanceKey(ctx, s.rt); err != nil || got != InstanceKeyMinted {
		t.Fatalf("backfill: %v, %v", got, err)
	}
	if ok, err := s.a.SecretsEscrowed(ctx, s.rt); !ok || err != nil {
		t.Fatalf("SecretsEscrowed %v, %v: scheduled ticks must stay read-only", ok, err)
	}
}

// A box with no files store has no bucket to ask: the host launches and
// mints exactly as before 3a.
func TestNoFilesStoreLaunchesAsBefore(t *testing.T) {
	ctx := context.Background()
	s := escrowService(t, escrowHost)
	store := s.b.FilesStore
	s.b.FilesStore = nil
	if s.b.escrowModeOf(s.rt) != escrowNoStore {
		t.Fatalf("mode %v", s.b.escrowModeOf(s.rt))
	}
	if _, err := s.wakeForTest(ctx); err != nil {
		t.Fatalf("wake: %v\n%s", err, s.ctl.joined())
	}
	if v := envValues(t, s.b, s.rt, "CARLOS_ADMIN_TOKEN", InstanceKeyVar); v[0] == "" || v[1] == "" {
		t.Fatalf("the launch did not mint as before: %v", v)
	}
	s.b.FilesStore = store
	if objs := prefixObjects(t, s.b, s.rt); len(objs) != 0 {
		t.Fatalf("published %d objects", len(objs))
	}
	if ok, err := s.a.SecretsEscrowed(ctx, s.rt); !ok || err != nil {
		t.Fatalf("SecretsEscrowed %v, %v: scheduled ticks must stay read-only", ok, err)
	}
}

// The production wake mints and escrows; with <host>.env and
// <host>/instance.key deleted, the next wake brings both back byte for
// byte and launches with the first token.
func TestEscrowSurvivesALostEnvAcrossWakes(t *testing.T) {
	ctx := context.Background()
	s := escrowService(t, escrowHost)
	e, err := s.wakeForTest(ctx)
	if err != nil {
		t.Fatalf("wake: %v\n%s", err, s.ctl.joined())
	}
	env := envFileBytes(t, s.b, s.rt)
	tok := launchToken(t, s.b, s.rt)
	if tok == "" || !strings.Contains(env, "CARLOS_ADMIN_TOKEN="+tok) || !strings.Contains(env, InstanceKeyVar+"=") {
		t.Fatalf("the first wake: env %q, launch token %q", env, tok)
	}
	if got := sealedItem(t, s.b, s.rt, hostfiles.SealedEnvItem); got != env {
		t.Fatalf("escrow %q, want the launch's env %q", got, env)
	}
	// The app writes its instance.key; the sweep escrows it.
	writeFiles(t, s.b, s.rt, map[string]string{"instance.key": "ik-1"})
	if rep := s.b.EscrowSweep(ctx, []registry.Route{s.rt}); rep.Published != 1 {
		t.Fatalf("sweep: %+v", rep)
	}
	s.stopForTest(e)
	// Asleep, the host's lease is no longer this box's: the sweep leaves it.
	if s.b.holdsLease(s.rt.Host) {
		t.Fatal("the lease is still held after the stop")
	}

	if err := os.Remove(s.b.pathsFor(s.rt).envFile); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(filesDirOf(s.b, s.rt), "instance.key")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.wakeForTest(ctx); err != nil {
		t.Fatalf("the second wake: %v\n%s", err, s.ctl.joined())
	}
	if got := envFileBytes(t, s.b, s.rt); got != env {
		t.Fatalf("restored env %q, want %q", got, env)
	}
	if got := restoredSecret(t, filepath.Join(filesDirOf(s.b, s.rt), "instance.key")); got != "ik-1" {
		t.Fatalf("restored instance.key %q", got)
	}
	if got := launchToken(t, s.b, s.rt); got != tok {
		t.Fatalf("the second launch's token %q, want the first's %q", got, tok)
	}
}

// A crash between the commit and the ledger write: the ledger still says
// A, the bucket says B. A lost env comes back as B, the bucket's.
func TestCrashBetweenCommitAndLedgerRestoresTheBucketVersion(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	ledgerA, err := os.ReadFile(escrowLedgerPath(b.DataDir, rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	writeEnv(t, b, rt, envB)
	// The crash: the agent dies after the commit and before it rewrites or
	// removes the ledger.
	oldW, oldR := writeEscrowLedger, removeEscrowLedger
	writeEscrowLedger = func(string, string, hostfiles.Baseline) error { return errors.New("crashed") }
	removeEscrowLedger = func(string, string) error { return errors.New("crashed") }
	mustPublish(t, b, rt)
	writeEscrowLedger, removeEscrowLedger = oldW, oldR
	if got, _ := os.ReadFile(escrowLedgerPath(b.DataDir, rt.Host)); !bytes.Equal(got, ledgerA) {
		t.Fatal("the fixture's ledger moved past A")
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envB {
		t.Fatalf("bucket %q, want B", got)
	}
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	if err := os.Remove(nb.pathsFor(rt).envFile); err != nil {
		t.Fatal(err)
	}
	env, err := nb.launchEnvForTest(rt)
	if err != nil {
		t.Fatal(err)
	}
	if got := envFileBytes(t, nb, rt); got != envB || env["SHOP_MODE"] != "b" {
		t.Fatalf("restored %q (launch SHOP_MODE %q), want B", got, env["SHOP_MODE"])
	}
}

// The ledger says the escrow holds no key, the bucket says it does: a
// local env without one is never minted one.
func TestStaleLedgerNeverAuthorizesAMint(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=tok-a\n")
	mustPublish(t, b, rt)
	writeEnv(t, b, rt, envB)
	old := writeEscrowLedger
	writeEscrowLedger = func(string, string, hostfiles.Baseline) error { return errors.New("disk full") }
	mustPublish(t, b, rt)
	writeEscrowLedger = old
	// The new agent's ledger is A's, which holds no key.
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	writeEnv(t, nb, rt, "CARLOS_ADMIN_TOKEN=tok-a\n")
	if _, err := nb.ensureInstanceKeyFor(ctx, rt, nb.pathsFor(rt)); !errors.Is(err, ErrInstanceKeyDeferred) {
		t.Fatalf("ensure: %v", err)
	}
	if got := envFileBytes(t, nb, rt); got != "CARLOS_ADMIN_TOKEN=tok-a\n" {
		t.Fatalf("env %q: something was minted", got)
	}
}

// The launch publishes and acknowledges the bytes it captured, and is
// handed those: a replacement after the capture is the next sweep's.
func TestLaunchPublishesItsOwnCapture(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	escrowHooks.afterCapture = func(host string) {
		if host == rt.Host {
			writeEnv(t, b, rt, envB)
		}
	}
	t.Cleanup(func() { escrowHooks.afterCapture = nil })
	env, err := b.launchEnvForTest(rt)
	escrowHooks.afterCapture = nil
	if err != nil {
		t.Fatal(err)
	}
	if env["CARLOS_ADMIN_TOKEN"] != "tok-a" {
		t.Fatalf("the launch was handed %q", env["CARLOS_ADMIN_TOKEN"])
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA {
		t.Fatalf("escrow %q, want the capture", got)
	}
	if rep := b.EscrowSweep(context.Background(), []registry.Route{rt}); rep.Published != 1 {
		t.Fatalf("sweep: %+v", rep)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envB {
		t.Fatalf("after the sweep the escrow is %q, want B", got)
	}
}

// A restore writes only into a missing file: a local env and a local
// instance.key are left as they are; a missing report.token comes back.
func TestRestoreNeverOverwritesALocalEnv(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-a", "report.token": "rt-a"})
	mustPublish(t, b, rt)
	writeEnv(t, b, rt, envB)
	if err := os.Remove(filepath.Join(filesDirOf(b, rt), "report.token")); err != nil {
		t.Fatal(err)
	}
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	if _, err := nb.launchEnvForTest(rt); err != nil {
		t.Fatal(err)
	}
	if got := envFileBytes(t, nb, rt); got != envB {
		t.Fatalf("env %q, want the local B", got)
	}
	if got := readFile(t, nb, rt, "instance.key"); got != "ik-a" {
		t.Fatalf("instance.key %q, want the local one", got)
	}
	if got := readFile(t, nb, rt, "report.token"); got != "rt-a" {
		t.Fatalf("report.token %q, want the escrow's", got)
	}
	// A local instance.key that differs from the escrow's is never
	// overwritten either: the launch is refused (write-once) and the file
	// is left for an operator.
	writeFiles(t, nb, rt, map[string]string{"instance.key": "ik-b"})
	if _, err := nb.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), "ALERT: ") {
		t.Fatalf("the launch with a differing key: %v", err)
	}
	if got := readFile(t, nb, rt, "instance.key"); got != "ik-b" {
		t.Fatalf("instance.key %q, want the local one left", got)
	}
}

// The escrow holds both secrets and the local env lacks them: nothing is
// minted, by the launch or by the backfill.
func TestNoMintWhileTheEscrowHoldsTheSecret(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	writeEnv(t, b, rt, "OTHER=1\n")
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	if _, err := nb.launchEnvForTest(rt); !errors.Is(err, ErrInstanceKeyDeferred) {
		t.Fatalf("launch: %v", err)
	}
	writeEnv(t, nb, rt, "CARLOS_ADMIN_TOKEN=tok-a\n")
	if _, err := nb.BackfillInstanceKey(context.Background(), rt); !errors.Is(err, ErrInstanceKeyDeferred) {
		t.Fatalf("backfill: %v", err)
	}
	if got := envFileBytes(t, nb, rt); got != "CARLOS_ADMIN_TOKEN=tok-a\n" {
		t.Fatalf("env %q: something was minted", got)
	}
}

// The escrow lacks the key: it is minted, and the launch escrows it.
func TestMintAllowedWhenTheEscrowLacksTheSecret(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=tok-a\n")
	mustPublish(t, b, rt)
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	env, err := nb.launchEnvForTest(rt)
	if err != nil {
		t.Fatal(err)
	}
	key := env[InstanceKeyVar]
	if key == "" || env["CARLOS_ADMIN_TOKEN"] != "tok-a" {
		t.Fatalf("launch env %v", env)
	}
	if got := sealedItem(t, nb, rt, hostfiles.SealedEnvItem); !strings.Contains(got, InstanceKeyVar+"="+key) {
		t.Fatalf("escrow %q lacks the minted key", got)
	}
}

// A failed escrow write holds the first launch only: with no ledger the
// launch fails; with one it goes ahead.
func TestFirstLaunchHeldWhenTheEscrowCannotBeWritten(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	store := &switchingPuts{Store: b.FilesStore}
	b.FilesStore = store
	store.failing.Store(true)
	if _, err := b.launchEnvForTest(rt); err == nil {
		t.Fatal("the first launch went ahead with no escrow")
	}
	if objs := prefixObjects(t, b, rt); len(objs) != 0 {
		t.Fatalf("published %d objects", len(objs))
	}
	store.failing.Store(false)
	if _, err := b.launchEnvForTest(rt); err != nil {
		t.Fatalf("a launch with the store back: %v", err)
	}
	store.failing.Store(true)
	writeEnv(t, b, rt, envFileBytes(t, b, rt)+"FOO=2\n")
	if _, err := b.launchEnvForTest(rt); err != nil {
		t.Fatalf("a later launch was held: %v", err)
	}
	// And after a restart, from the ledger alone.
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	writeEnv(t, nb, rt, envFileBytes(t, nb, rt)+"FOO=3\n")
	if _, err := nb.launchEnvForTest(rt); err != nil {
		t.Fatalf("a later launch after a restart was held: %v", err)
	}
}

// An edited env is escrowed, and a launch after it keeps the edit.
func TestEditedEnvIsEscrowedNotReverted(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	edited := envA + "FOO=1\n"
	writeEnv(t, b, rt, edited)
	if rep := b.EscrowSweep(context.Background(), []registry.Route{rt}); rep.Published != 1 {
		t.Fatalf("sweep: %+v", rep)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != edited {
		t.Fatalf("escrow %q", got)
	}
	if _, err := b.launchEnvForTest(rt); err != nil {
		t.Fatal(err)
	}
	if got := envFileBytes(t, b, rt); got != edited {
		t.Fatalf("env reverted to %q", got)
	}
}

// Absence never deletes an escrow: the env and the trio missing (a layout
// migration mid-move, say) leave every sealed item in place.
func TestAbsentEnvNeverDeletesTheEscrow(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik"})
	mustPublish(t, b, rt)
	if err := os.Remove(b.pathsFor(rt).envFile); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filesDirOf(b, rt)); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		if rep := b.EscrowSweep(context.Background(), []registry.Route{rt}); rep.Published != 0 || len(rep.Failing) != 0 {
			t.Fatalf("sweep %d: %+v", i, rep)
		}
	}
	if sealedItem(t, b, rt, hostfiles.SealedEnvItem) != envA || sealedItem(t, b, rt, "instance.key.sealed") != "ik" {
		t.Fatal("an absent file deleted its escrow")
	}
}

// foreignCommit is another writer committing env as the host's sealed env
// item, straight through the files publisher (a box that does not hold the
// lease, or an older binary): what this box's compare-and-swap meets.
func foreignCommit(ctx context.Context, b *ExecBackend, rt registry.Route, env string) error {
	return foreignCommitItem(ctx, b, rt, rt.Host+".env", env)
}

// foreignCommitItem is foreignCommit for any sealed path (rel, relative to
// the inventory root).
func foreignCommitItem(ctx context.Context, b *ExecBackend, rt registry.Route, rel, body string) error {
	pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		return err
	}
	seal, err := b.sealerFor(rt)
	if err != nil {
		return err
	}
	r, ok := pubclass.SealedPath(pubclass.Nested, rt.Host, rel)
	if !ok {
		return errors.New("no sealed path for " + rel)
	}
	if err := pub.StageSealed(ctx, r, []byte(body), seal); err != nil {
		return err
	}
	_, err = pub.Commit(ctx)
	return err
}

// P1-2: the lease is the authority. A box that does not hold the host's
// lease never replaces its escrow with its own local bytes, in the sweep
// or by a publish; the holder's do.
func TestNonHolderNeverReplacesTheEscrow(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	// b's lease ends; another box takes it, serves the host and escrows B.
	b2 := restartEscrow(t, b)
	ob, ort := otherBox(t, b2, rt)
	holdLease(t, ob, ort)
	writeEnv(t, ob, ort, envB)
	mustPublish(t, ob, ort)

	// b still has its old local copy, and edits it: neither its sweep nor
	// a publish of it replaces the escrow.
	writeEnv(t, b2, rt, envA+"FOO=1\n")
	if rep := b2.EscrowSweep(ctx, []registry.Route{rt}); rep.Published+rep.Unchanged+rep.Deferred != 0 || len(rep.Failing) != 0 {
		t.Fatalf("the non-holder's sweep visited the host: %+v", rep)
	}
	if _, err := b2.publishEscrow(ctx, rt, nil); !errors.Is(err, errEscrowNoLease) {
		t.Fatalf("the non-holder's publish: %v", err)
	}
	if got := sealedItem(t, ob, ort, hostfiles.SealedEnvItem); got != envB {
		t.Fatalf("escrow %q, want the holder's B", got)
	}
	// A mint by the non-holder is refused too, and nothing is written.
	writeEnv(t, b2, rt, "OTHER=1\n")
	if _, err := b2.BackfillInstanceKey(ctx, rt); !errors.Is(err, ErrInstanceKeyDeferred) || !errors.Is(err, errEscrowNoLease) {
		t.Fatalf("the non-holder's backfill: %v", err)
	}
	if got := envFileBytes(t, b2, rt); got != "OTHER=1\n" {
		t.Fatalf("env %q: the non-holder minted", got)
	}
}

// Under the lease, a publisher whose baseline is stale (another writer
// committed since) re-reads the bucket, decides again and commits once; a
// second conflict in the same pass fails, named.
func TestSupersededEscrowReopensOnce(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	if err := foreignCommit(ctx, b, rt, envB); err != nil {
		t.Fatal(err)
	}
	writeEnv(t, b, rt, envA+"FOO=1\n")
	if rep := b.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 1 || len(rep.Failing) != 0 {
		t.Fatalf("the holder's sweep: %+v", rep)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA+"FOO=1\n" {
		t.Fatalf("escrow %q", got)
	}

	// Another writer commits again, and again while this one re-reads.
	if err := foreignCommit(ctx, b, rt, envB+"BAR=1\n"); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	escrowHooks.afterReread = func(host string) {
		once.Do(func() {
			if err := foreignCommit(ctx, b, rt, envB+"BAR=2\n"); err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(func() { escrowHooks.afterReread = nil })
	writeEnv(t, b, rt, envA+"FOO=2\n")
	rep := b.EscrowSweep(ctx, []registry.Route{rt})
	if rep.Published != 0 || len(rep.Failing) != 1 || rep.Failing[0] != rt.Host {
		t.Fatalf("a second conflict: %+v", rep)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envB+"BAR=2\n" {
		t.Fatalf("escrow %q, want the other writer's", got)
	}
}

// P1-1: the app wrote instance.key A, and before this box escrowed it
// another writer escrowed key B. The launch is refused with an alert and a
// conflict marker; a second wake is refused, and so is a launch after a
// restart, and the escrow keeps B, until an operator settles the file and
// removes the marker.
func TestCompetingMintStaysRefusedAcrossWakesAndRestarts(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-a"})
	escrowHooks.afterCapture = func(host string) {
		escrowHooks.afterCapture = nil
		if err := foreignCommitItem(ctx, b, rt, rt.Host+"/instance.key", "ik-b"); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { escrowHooks.afterCapture = nil })
	_, err := b.launchEnvForTest(rt)
	marker := escrowConflictPath(b.DataDir, rt.Host)
	if err == nil || !strings.Contains(err.Error(), "ALERT: ") || !strings.Contains(err.Error(), marker) || !exists(marker) {
		t.Fatalf("the first launch: %v (marker %v)", err, exists(marker))
	}
	if got := readFile(t, b, rt, "instance.key"); got != "ik-a" {
		t.Fatalf("local key %q, want A left for the operator", got)
	}
	if got := sealedItem(t, b, rt, "instance.key.sealed"); got != "ik-b" {
		t.Fatalf("escrow %q, want the bucket's B kept", got)
	}
	// A second wake: refused.
	if _, err := b.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), marker) {
		t.Fatalf("the second launch: %v", err)
	}
	if rep := b.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 0 || len(rep.Failing) != 1 {
		t.Fatalf("the sweep: %+v", rep)
	}
	// A restart: refused.
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	if _, err := nb.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), marker) {
		t.Fatalf("the launch after a restart: %v", err)
	}
	if got := sealedItem(t, nb, rt, "instance.key.sealed"); got != "ik-b" {
		t.Fatalf("escrow %q, want B", got)
	}
	// The operator settles the file on the escrow's key and removes the
	// marker: the launch goes ahead.
	writeFiles(t, nb, rt, map[string]string{"instance.key": "ik-b"})
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if _, err := nb.launchEnvForTest(rt); err != nil {
		t.Fatalf("after the operator: %v", err)
	}
}

// P2-6 (§9): through the real wake, a host's first launch, which mints both
// secrets, reads the bucket's manifest exactly once, and a later launch
// with nothing changed makes no request at all.
func TestEscrowRequestBudget(t *testing.T) {
	ctx := context.Background()
	s := escrowService(t, escrowHost)
	cs := &escrowCountingStore{Store: s.b.FilesStore}
	s.b.FilesStore = cs
	e, err := s.wakeForTest(ctx)
	if err != nil {
		t.Fatalf("the first wake: %v\n%s", err, s.ctl.joined())
	}
	if v := envValues(t, s.b, s.rt, "CARLOS_ADMIN_TOKEN", InstanceKeyVar); v[0] == "" || v[1] == "" {
		t.Fatalf("the first wake minted %v", v)
	}
	if g := cs.gets.Load(); g != 1 {
		t.Fatalf("the first mint read the bucket %d times, want 1", g)
	}
	s.stopForTest(e)
	gets, puts := cs.gets.Load(), cs.puts.Load()
	if _, err := s.wakeForTest(ctx); err != nil {
		t.Fatalf("the second wake: %v", err)
	}
	if g, p := cs.gets.Load()-gets, cs.puts.Load()-puts; g != 0 || p != 0 {
		t.Fatalf("an unchanged wake made %d GETs and %d PUTs, want none", g, p)
	}
}

// latencyStore answers every request after d, and records how many were
// in flight at once.
type latencyStore struct {
	release.Store
	d              time.Duration
	inflight, peak atomic.Int64
	requests       atomic.Int64
}

func (s *latencyStore) wait() func() {
	s.requests.Add(1)
	n := s.inflight.Add(1)
	for {
		p := s.peak.Load()
		if n <= p || s.peak.CompareAndSwap(p, n) {
			break
		}
	}
	time.Sleep(s.d)
	return func() { s.inflight.Add(-1) }
}

func (s *latencyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	defer s.wait()()
	return s.Store.Get(ctx, key)
}

func (s *latencyStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	defer s.wait()()
	return s.Store.Put(ctx, key, body, ifMatch)
}

// sweepRows is n eligible rows on b, each with an env file, in the
// lifetime index as not HA, each with its lease held by b.
func sweepRows(t *testing.T, b *ExecBackend, n int) []registry.Route {
	t.Helper()
	var rows []registry.Route
	recs := map[string]provision.Record{}
	for i := 0; i < n; i++ {
		host := fmt.Sprintf("h%03d.example.com", i)
		rt := nestedRoute(b, host)
		rt.Provisioned, rt.App, rt.Account, rt.Status = true, "shop", domains.Sqid(2), "ready"
		rows = append(rows, rt)
		recs[host] = haRecord(host, false)
		writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t"+host+"\n")
	}
	b.Lifetimes.Merge(recs)
	for _, rt := range rows {
		holdLease(t, b, rt)
	}
	return rows
}

// The first sweep after a roll, every one of 252 hosts changed, against a
// store answering in 50 ms: all 252 are published inside one 30 s sweep
// period, 8 at a time. Time is scaled: the store sleeps 5 ms for each
// 50 ms it stands for.
func TestSweepBurstOf252MeetsTheDeadline(t *testing.T) {
	const scale = 10
	b, _ := escrowBackend(t, escrowHost)
	rows := sweepRows(t, b, 252)
	ls := &latencyStore{Store: b.FilesStore, d: 50 * time.Millisecond / scale}
	b.FilesStore = ls
	start := time.Now()
	rep := b.EscrowSweep(context.Background(), rows)
	elapsed := time.Since(start) * scale
	if rep.Published != 252 || rep.Deferred != 0 || len(rep.Failing) != 0 {
		t.Fatalf("sweep: %+v", rep)
	}
	if !raceBuild && elapsed >= EscrowEvery {
		t.Fatalf("252 publishes took %v of store time, past the %v sweep period", elapsed, EscrowEvery)
	}
	if p := ls.peak.Load(); p > escrowSweepWorkers || p < 2 {
		t.Fatalf("%d requests in flight at most, want 2 to %d", p, escrowSweepWorkers)
	}
	t.Logf("252 publishes, %d requests, %v of store time, %d in flight at most", ls.requests.Load(), elapsed, ls.peak.Load())
}

// Hosts that change before every sweep never starve the rest: with a cap
// of 4, hosts 5 to 8, changed once, are all published within two sweeps.
func TestSweepNeverStarvesLaterHosts(t *testing.T) {
	ctx := context.Background()
	b, _ := escrowBackend(t, escrowHost)
	rows := sweepRows(t, b, 8)
	if rep := b.EscrowSweep(ctx, rows); rep.Published != 8 {
		t.Fatalf("the first sweep: %+v", rep)
	}
	b.escrow.capOverride = 4
	for _, rt := range rows[4:] {
		writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=t"+rt.Host+"\nCHANGED=once\n")
	}
	for sweep := 0; sweep < 2; sweep++ {
		for i, rt := range rows[:4] {
			writeEnv(t, b, rt, fmt.Sprintf("CARLOS_ADMIN_TOKEN=t%s\nCHANGED=%d-%d\n", rt.Host, sweep, i))
		}
		if rep := b.EscrowSweep(ctx, rows); rep.Published != 4 || rep.Deferred != 4 {
			t.Fatalf("sweep %d: %+v", sweep, rep)
		}
	}
	for _, rt := range rows[4:] {
		if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != "CARLOS_ADMIN_TOKEN=t"+rt.Host+"\nCHANGED=once\n" {
			t.Fatalf("%s starved: escrow %q", rt.Host, got)
		}
	}
}

// A fleet box seals to its own CARLOS_SECRETS_KEY (the fleet's): its
// escrow opens with that key and not with another deployment's.
func TestAFleetBoxSealsToItsOwnKey(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	fleetKey, deploymentKey := testEscrowKeys(t), testEscrowKeys(t)
	b.EscrowKeys = fleetKey
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	m := loadManifest(t, b, rt)
	prefix := b.filesPrefix(rt.Host)
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA {
		t.Fatalf("the fleet key opens %q", got)
	}
	other := restartEscrow(t, b)
	holdLease(t, other, rt)
	other.EscrowKeys = deploymentKey
	if _, err := hostfiles.ReadSealed(ctx, b.FilesStore, prefix, m, hostfiles.SealedEnvItem, nil, sealerOf(t, other, rt)); err == nil {
		t.Fatal("another key opened the fleet box's escrow")
	}
	// A box with the other key never restores it, and refuses the launch.
	if err := os.Remove(other.pathsFor(rt).envFile); err != nil {
		t.Fatal(err)
	}
	if _, err := other.launchEnvForTest(rt); !errors.Is(err, ErrEscrowNotReady) || exists(other.pathsFor(rt).envFile) {
		t.Fatalf("launch with another key: %v; env written %v", err, exists(other.pathsFor(rt).envFile))
	}
}

// A key change in host.env takes effect after a restart. The new process
// cannot check the old escrow's write-once secrets, so it never reseals
// them. Even with all local files present, the launch refuses to proceed
// without checking the escrow. The operator must put the old key back
// and settle any conflict marker before trying again.
func TestABoxThatChangesKeyFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name             string
		missingEnv, trio bool
	}{
		{name: "local-env-present"},
		{name: "env-missing", missingEnv: true},
		{name: "all-local-files-present", trio: true},
		{name: "env-missing-trio-present", missingEnv: true, trio: true},
	} {
		missingEnv := tc.missingEnv
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := escrowService(t, escrowHost)
			b, rt := s.b, s.rt
			keyA, keyB := testEscrowKeys(t), testEscrowKeys(t)
			b.EscrowKeys = keyA
			writeEnv(t, b, rt, envA)
			trio := map[string]string{}
			if tc.trio {
				trio = map[string]string{"instance.key": "ik-a", "report.token": "rt-a"}
			}
			writeFiles(t, b, rt, trio)
			holdLease(t, b, rt)
			mustPublish(t, b, rt)
			sealA := sealerOf(t, b, rt)
			before := prefixObjects(t, b, rt)
			ledger, err := os.ReadFile(escrowLedgerPath(b.DataDir, rt.Host))
			if err != nil {
				t.Fatal(err)
			}
			if missingEnv {
				if err := os.Remove(b.pathsFor(rt).envFile); err != nil {
					t.Fatal(err)
				}
			}

			// Keep the bucket, ledger and local files, but none of A's
			// in-memory escrow or publisher state, as on an agent restart.
			nb := restartEscrow(t, b)
			nb.EscrowKeys = keyB
			cs := &escrowCountingStore{Store: nb.FilesStore}
			nb.FilesStore = cs
			s.b = nb
			s.wire(nb)
			s.a = newTrackedService(t, Config{Bucket: nb.Cfg.Bucket, Idle: time.Hour}, nb, nb.Registry)
			sealB := sealerOf(t, nb, rt)
			release := holdLease(t, nb, rt)
			rep := nb.EscrowSweep(ctx, []registry.Route{rt})
			if missingEnv && !tc.trio {
				if rep.Published != 0 || rep.Unchanged != 1 || len(rep.Failing) != 0 {
					t.Errorf("sweep with no local secrets = %+v, want unchanged", rep)
				}
			} else if rep.Published != 0 || len(rep.Failing) != 1 || rep.Failing[0] != rt.Host {
				t.Errorf("key-change sweep = %+v, want this host refused without publication", rep)
			}
			release()

			_, err = s.wakeForTest(ctx)
			wantErr := errEscrowUnreadable
			if missingEnv {
				wantErr = ErrEscrowNotReady
			}
			if tc.trio || !missingEnv {
				// A keyed trio digest mismatch or an env envelope that
				// cannot open under B leaves a persistent marker. The
				// wake refuses on that marker before restore or mint.
				marker := escrowConflictPath(nb.DataDir, rt.Host)
				if err == nil || !strings.Contains(err.Error(), "ALERT: ") || !strings.Contains(err.Error(), marker) || !exists(marker) {
					t.Errorf("wake with trio after key change = %v; marker present %v", err, exists(marker))
				}
			} else if !errors.Is(err, wantErr) {
				t.Errorf("wake after key change = %v, want %v", err, wantErr)
			}
			if spawns(nb) != 0 {
				t.Errorf("wake spawned %d processes", spawns(nb))
			}
			if got := envFileBytes(t, nb, rt); missingEnv && exists(nb.pathsFor(rt).envFile) || !missingEnv && got != envA {
				t.Errorf("wake changed or minted the env: %q (missing before wake: %v)", got, missingEnv)
			}
			for item, want := range trio {
				if got := restoredSecret(t, filepath.Join(filesDirOf(nb, rt), item)); got != want {
					t.Errorf("local %s = %q, want unchanged %q", item, got, want)
				}
			}
			if cs.puts.Load() != 0 {
				t.Errorf("new-key sweep/wake made %d PUTs", cs.puts.Load())
			}
			after := prefixObjects(t, nb, rt)
			if len(after) != len(before) {
				t.Errorf("bucket object count changed: %d -> %d", len(before), len(after))
			}
			for key, body := range before {
				if !bytes.Equal(after[key], body) {
					t.Errorf("bucket object %s changed", key)
				}
			}
			if got, err := os.ReadFile(escrowLedgerPath(nb.DataDir, rt.Host)); err != nil || !bytes.Equal(got, ledger) {
				t.Errorf("ledger changed: %v", err)
			}
			m := loadManifest(t, nb, rt)
			sealed := map[string]string{hostfiles.SealedEnvItem: envA}
			for item, plain := range trio {
				sealed[item+".sealed"] = plain
			}
			for item, want := range sealed {
				if plain, err := hostfiles.ReadSealed(ctx, nb.FilesStore, nb.filesPrefix(rt.Host), m, item, nil, sealA); err != nil || string(plain) != want {
					t.Errorf("escrow %s with A = %q, %v", item, plain, err)
				}
				if _, err := hostfiles.ReadSealed(ctx, nb.FilesStore, nb.filesPrefix(rt.Host), m, item, nil, sealB); err == nil {
					t.Errorf("key B opened %s", item)
				}
			}
		})
	}
}

// holdLease takes rt's instance lease on b through the production Acquire,
// as a wake does before it prepares, and gives it back when the test ends
// or when the returned func is called.
func holdLease(t *testing.T, b *ExecBackend, rt registry.Route) func() {
	t.Helper()
	l, err := b.Acquire(context.Background(), rt)
	if err != nil {
		t.Fatalf("acquire %s: %v", rt.Host, err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = l.Release(context.Background()) }) }
	t.Cleanup(release)
	return release
}

// P1-4: the sweep's reads of a host's state and its report run beside a
// launch's publish of the same host and beside its own workers, with no
// data race (run under -race).
func TestSweepRacesNoLaunchOrWorker(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	rows := sweepRows(t, b, 8)
	for _, r := range rows[4:] {
		if err := os.Remove(b.pathsFor(r).envFile); err != nil {
			t.Fatal(err)
		}
	}
	rows = append(rows, rt)
	done := make(chan struct{})
	goTracked(func() {
		defer close(done)
		for i := 0; i < 20; i++ {
			if _, err := b.publishEscrow(ctx, rt, []byte(fmt.Sprintf("%sN=%d\n", envA, i))); err != nil {
				t.Errorf("publish %d: %v", i, err)
			}
		}
	})
	for i := 0; i < 20; i++ {
		rep := b.EscrowSweep(ctx, rows)
		if len(rep.Failing) != 0 {
			t.Fatalf("sweep %d: %+v", i, rep)
		}
	}
	<-done
}

// writeFailingMarker makes every conflict-marker write fail for the test.
func writeFailingMarker(t *testing.T) {
	t.Helper()
	setKnob(t, &writeEscrowMarker, func(string, string, []byte) error { return errors.New("disk full") })
}

// P1-1 (round 2): an escrowed instance.key is write-once. A local key that
// differs from the escrow's refuses the launch with an alert even when the
// marker cannot be written, and a restart (no memory, no marker) refuses
// again: the divergence itself is the evidence.
func TestDivergentTrioRefusedWithoutAMarker(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-1"})
	mustPublish(t, b, rt)
	writeFailingMarker(t)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-2"})
	marker := escrowConflictPath(b.DataDir, rt.Host)
	if _, err := b.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), "ALERT: ") {
		t.Fatalf("the launch with a divergent key: %v", err)
	}
	if exists(marker) {
		t.Fatal("fixture: the marker was written")
	}
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	if _, err := nb.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), "ALERT: ") {
		t.Fatalf("the launch after a restart: %v", err)
	}
	if rep := nb.EscrowSweep(context.Background(), []registry.Route{rt}); rep.Published != 0 || len(rep.Failing) != 1 {
		t.Fatalf("the sweep: %+v", rep)
	}
	if got := sealedItem(t, nb, rt, "instance.key.sealed"); got != "ik-1" {
		t.Fatalf("escrowed key %q, want the first", got)
	}
}

// A stale local key found after a restart, with no marker ever written: the
// launch is refused and the escrow keeps its key.
func TestStaleDifferingKeyAfterARestartRefused(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-1"})
	mustPublish(t, b, rt)
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	writeFiles(t, nb, rt, map[string]string{"instance.key": "ik-stale"})
	if _, err := nb.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), "ALERT: ") {
		t.Fatalf("the launch with a stale key: %v", err)
	}
	if got := sealedItem(t, nb, rt, "instance.key.sealed"); got != "ik-1" {
		t.Fatalf("escrowed key %q, want the first", got)
	}
}

// P1-2 (round 2): the lease is lost after the publish opened its baseline
// and before it commits. Nothing is committed, and the new holder's
// manifest is untouched.
func TestLeaseLostBeforeCommitCommitsNothing(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	ob, ort := otherBox(t, b, rt)
	var held hostfiles.Manifest
	escrowHooks.beforeCommit = func(host string) {
		escrowHooks.beforeCommit = nil
		var l *execLease
		b.escrow.with(func() { l = b.escrow.leases[host] })
		_ = l.Release(ctx)
		holdLease(t, ob, ort)
		writeEnv(t, ob, ort, envB)
		mustPublish(t, ob, ort)
		held = loadManifest(t, ob, ort)
	}
	t.Cleanup(func() { escrowHooks.beforeCommit = nil })
	writeEnv(t, b, rt, envA+"FOO=1\n")
	if _, err := b.publishEscrow(ctx, rt, nil); !errors.Is(err, errEscrowNoLease) {
		t.Fatalf("the publish that lost its lease: %v", err)
	}
	if got := loadManifest(t, ob, ort); got.Seq != held.Seq || sealedItem(t, ob, ort, hostfiles.SealedEnvItem) != envB {
		t.Fatalf("the new holder's manifest moved: seq %d, want %d", got.Seq, held.Seq)
	}
}

// Stale ledger (rounds 2 and 3): ledger A lacks instance.key; a later
// commit escrows the key and its ledger write fails. The key, then missing
// with the env intact, is restored: after a restart when the stale ledger
// could not be removed (its absence of the key is never trusted across a
// process boundary), and in the same process when it was removed.
func TestStaleLedgerNeverSuppressesARestore(t *testing.T) {
	for _, tc := range []struct {
		name    string
		removal bool
		restart bool
	}{{"removal fails, then a restart", false, true}, {"removed, same process", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			b, rt := escrowBackend(t, escrowHost)
			writeEnv(t, b, rt, envA)
			mustPublish(t, b, rt)
			writeFiles(t, b, rt, map[string]string{"instance.key": "ik-1"})
			oldW, oldR := writeEscrowLedger, removeEscrowLedger
			writeEscrowLedger = func(string, string, hostfiles.Baseline) error { return errors.New("disk full") }
			if !tc.removal {
				removeEscrowLedger = func(string, string) error { return errors.New("read-only") }
			}
			mustPublish(t, b, rt)
			writeEscrowLedger, removeEscrowLedger = oldW, oldR
			if got := sealedItem(t, b, rt, "instance.key.sealed"); got != "ik-1" {
				t.Fatalf("fixture: escrowed key %q", got)
			}
			if _, ok := readEscrowLedger(b.DataDir, rt.Host); ok == tc.removal {
				t.Fatalf("fixture: a ledger on disk %v, want %v", ok, !tc.removal)
			}
			nb := b
			if tc.restart {
				nb = restartEscrow(t, b)
				holdLease(t, nb, rt)
			}
			if err := os.Remove(filepath.Join(filesDirOf(nb, rt), "instance.key")); err != nil {
				t.Fatal(err)
			}
			if _, err := nb.launchEnvForTest(rt); err != nil {
				t.Fatalf("launch: %v", err)
			}
			if got := readFile(t, nb, rt, "instance.key"); got != "ik-1" {
				t.Fatalf("instance.key %q, want the escrowed one", got)
			}
		})
	}
}

// Commit-time lease loss, through the launch (escrowedLaunchEnv): the
// launch is refused with an error saying the lease was lost, never the
// later-launch fallback, and nothing is committed.
func TestLeaseLostBeforeCommitRefusesTheLaunch(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	ob, ort := otherBox(t, b, rt)
	escrowHooks.beforeCommit = func(host string) {
		escrowHooks.beforeCommit = nil
		var l *execLease
		b.escrow.with(func() { l = b.escrow.leases[host] })
		_ = l.Release(ctx)
		holdLease(t, ob, ort)
	}
	t.Cleanup(func() { escrowHooks.beforeCommit = nil })
	writeEnv(t, b, rt, envA+"FOO=1\n")
	before := loadManifest(t, b, rt)
	_, err := b.launchEnvForTest(rt)
	if !errors.Is(err, errEscrowNoLease) || !strings.Contains(err.Error(), "lease was lost") {
		t.Fatalf("the launch that lost its lease: %v", err)
	}
	if got := loadManifest(t, b, rt); got.Seq != before.Seq {
		t.Fatalf("committed: seq %d, want %d", got.Seq, before.Seq)
	}
}

// P1-1 (round 3), the env's minted secrets: the guard read no key,
// another writer escrowed key B in the env, and this box minted key A.
// The bucket re-read finds the conflict before the preparation runs
// again: refused with an alert and a marker; a second wake and a launch
// after a restart are refused, the escrow keeps B, until an operator
// settles the env and removes the marker.
func TestCompetingEnvMintStaysRefusedAcrossWakesAndRestarts(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=tok-a\n")
	mustPublish(t, b, rt)
	competing := "CARLOS_ADMIN_TOKEN=tok-a\n" + InstanceKeyVar + "=key-b\n"
	escrowHooks.afterCapture = func(host string) {
		escrowHooks.afterCapture = nil
		if err := foreignCommit(ctx, b, rt, competing); err != nil {
			t.Error(err)
		}
	}
	t.Cleanup(func() { escrowHooks.afterCapture = nil })
	_, err := b.launchEnvForTest(rt)
	marker := escrowConflictPath(b.DataDir, rt.Host)
	if err == nil || !strings.Contains(err.Error(), "ALERT: ") || !strings.Contains(err.Error(), InstanceKeyVar) || !exists(marker) {
		t.Fatalf("the first launch: %v (marker %v)", err, exists(marker))
	}
	minted := envValues(t, b, rt, InstanceKeyVar)[0]
	if minted == "" || minted == "key-b" {
		t.Fatalf("local key %q, want this box's own mint left for the operator", minted)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != competing {
		t.Fatalf("escrow %q, want the bucket's B kept", got)
	}
	if _, err := b.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), marker) {
		t.Fatalf("the second launch: %v", err)
	}
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	if _, err := nb.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), marker) {
		t.Fatalf("the launch after a restart: %v", err)
	}
	if got := sealedItem(t, nb, rt, hostfiles.SealedEnvItem); got != competing {
		t.Fatalf("escrow %q, want B", got)
	}
	writeEnv(t, nb, rt, competing)
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	env, err := nb.launchEnvForTest(rt)
	if err != nil || env[InstanceKeyVar] != "key-b" {
		t.Fatalf("after the operator: %v, key %q", err, env[InstanceKeyVar])
	}
}

// A stale minted variable in the local env, with the marker write
// failing: refused, and refused again after a restart (no memory, no
// marker), and the escrowed env is kept. Other env lines stay editable.
func TestDivergentEnvMintRefusedWithoutAMarker(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	writeFailingMarker(t)
	writeEnv(t, b, rt, "CARLOS_ADMIN_TOKEN=tok-a\n"+InstanceKeyVar+"=key-stale\n")
	if _, err := b.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), "ALERT: ") {
		t.Fatalf("the launch with a stale key: %v", err)
	}
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	if _, err := nb.launchEnvForTest(rt); err == nil || !strings.Contains(err.Error(), "ALERT: ") {
		t.Fatalf("the launch after a restart: %v", err)
	}
	if rep := nb.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 0 || len(rep.Failing) != 1 {
		t.Fatalf("the sweep: %+v", rep)
	}
	if got := sealedItem(t, nb, rt, hostfiles.SealedEnvItem); got != envA {
		t.Fatalf("escrowed env %q, want A", got)
	}
	// An editable line changes freely.
	writeEnv(t, nb, rt, envA+"SHOP_MODE=c\n")
	if _, err := nb.launchEnvForTest(rt); err != nil {
		t.Fatalf("an edited env: %v", err)
	}
	if got := sealedItem(t, nb, rt, hostfiles.SealedEnvItem); got != envA+"SHOP_MODE=c\n" {
		t.Fatalf("escrowed env %q", got)
	}
}

// Stale ledger, Astra's reproduction (round 3): both ledger operations
// fail, the agent restarts, and a sweep runs while the wake holds the
// host's lease and before its preparation restores (the sweep loop runs
// beside every wake). The sweep opens from the stale ledger, which lacks
// the key, and commits nothing: a no-op that must never become evidence
// about what the bucket holds. The preparation that follows, with the key
// missing, restores it from the bucket.
func TestStaleLedgerAndANoOpSweepNeverSuppressARestore(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-1"})
	oldW, oldR := writeEscrowLedger, removeEscrowLedger
	writeEscrowLedger = func(string, string, hostfiles.Baseline) error { return errors.New("disk full") }
	removeEscrowLedger = func(string, string) error { return errors.New("read-only") }
	mustPublish(t, b, rt)
	writeEscrowLedger, removeEscrowLedger = oldW, oldR
	if got := sealedItem(t, b, rt, "instance.key.sealed"); got != "ik-1" {
		t.Fatalf("fixture: escrowed key %q", got)
	}
	base, ok := readEscrowLedger(b.DataDir, rt.Host)
	if !ok {
		t.Fatal("fixture: the stale ledger is gone")
	}
	if m, err := baselineManifest(base); err != nil || m.Platform["instance.key.sealed"].Sealed != "" {
		t.Fatalf("fixture: the ledger holds the key (%v)", err)
	}
	nb := restartEscrow(t, b)
	holdLease(t, nb, rt)
	if err := os.Remove(filepath.Join(filesDirOf(nb, rt), "instance.key")); err != nil {
		t.Fatal(err)
	}
	store := &escrowCountingStore{Store: nb.FilesStore}
	nb.FilesStore = store
	if rep := nb.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 0 || len(rep.Failing) != 0 {
		t.Fatalf("the sweep: %+v", rep)
	}
	if store.gets.Load() != 0 {
		t.Fatalf("fixture: the sweep read the bucket (%d gets); it must open from the stale ledger", store.gets.Load())
	}
	if _, err := nb.launchEnvForTest(rt); err != nil {
		t.Fatalf("launch: %v", err)
	}
	if got := readFile(t, nb, rt, "instance.key"); got != "ik-1" {
		t.Fatalf("instance.key %q, want the escrowed one", got)
	}
}

// objectGetsFail is a files store whose object fetches fail while failing
// is set; the manifest still reads.
type objectGetsFail struct {
	release.Store
	failing atomic.Bool
}

func (s *objectGetsFail) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.failing.Load() && strings.Contains(key, "objects/") {
		return nil, "", errors.New("store unavailable")
	}
	return s.Store.Get(ctx, key)
}

// Round 4: an edited env beside a divergent instance.key, with the sealed
// env unreadable. The trio is held to the escrow first, with no env read,
// so the launch is refused as a conflict, marker and all, and the escrow
// keeps its key.
func TestDivergentTrioRefusedWhenTheSealedEnvCannotBeRead(t *testing.T) {
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-1"})
	mustPublish(t, b, rt)
	store := &objectGetsFail{Store: b.FilesStore}
	b.FilesStore = store
	store.failing.Store(true)
	writeEnv(t, b, rt, envA+"SHOP_MODE=x\n")
	writeFiles(t, b, rt, map[string]string{"instance.key": "ik-2"})
	marker := escrowConflictPath(b.DataDir, rt.Host)
	_, err := b.launchEnvForTest(rt)
	if err == nil || !strings.Contains(err.Error(), "ALERT: ") || !strings.Contains(err.Error(), "instance.key") || !exists(marker) {
		t.Fatalf("the launch with a divergent key and an unreadable sealed env: %v (marker %v)", err, exists(marker))
	}
	store.failing.Store(false)
	if got := sealedItem(t, b, rt, "instance.key.sealed"); got != "ik-1" {
		t.Fatalf("escrowed key %q, want the first", got)
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA {
		t.Fatalf("escrowed env %q, want A", got)
	}
}

// Round 4, fail closed: an escrowed host whose sealed env cannot be read
// when its publish needs it (an edited env) is refused, never launched on
// the later-launch fallback, and no conflict is recorded. Once the store
// answers again the launch goes ahead and the edit is escrowed.
func TestUnreadableEscrowRefusesTheLaunch(t *testing.T) {
	ctx := context.Background()
	b, rt := escrowBackend(t, escrowHost)
	writeEnv(t, b, rt, envA)
	mustPublish(t, b, rt)
	store := &objectGetsFail{Store: b.FilesStore}
	b.FilesStore = store
	store.failing.Store(true)
	writeEnv(t, b, rt, envA+"SHOP_MODE=x\n")
	marker := escrowConflictPath(b.DataDir, rt.Host)
	if _, err := b.launchEnvForTest(rt); !errors.Is(err, errEscrowUnreadable) || exists(marker) {
		t.Fatalf("the launch with an unreadable sealed env: %v (marker %v)", err, exists(marker))
	}
	if rep := b.EscrowSweep(ctx, []registry.Route{rt}); rep.Published != 0 || len(rep.Failing) != 1 {
		t.Fatalf("the sweep: %+v", rep)
	}
	store.failing.Store(false)
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA {
		t.Fatalf("escrowed env %q, want A untouched", got)
	}
	env, err := b.launchEnvForTest(rt)
	if err != nil || env["SHOP_MODE"] != "x" {
		t.Fatalf("the launch with the store back: %v, SHOP_MODE %q", err, env["SHOP_MODE"])
	}
	if got := sealedItem(t, b, rt, hostfiles.SealedEnvItem); got != envA+"SHOP_MODE=x\n" {
		t.Fatalf("escrowed env %q", got)
	}
}
