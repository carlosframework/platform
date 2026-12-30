package ops

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/benbjohnson/litestream"
	lsfile "github.com/benbjohnson/litestream/file"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbdoor/dbdoortest"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func at(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}

// The two passes must partition the fleet: every database is owned by exactly
// one of them. This test is the mirror of TestConfigGenSkipsHibernatingRoutes
// — what that one proves is EXCLUDED here must be INCLUDED, or it is drilled
// by nobody.
func TestHibernatingHostsIsTheComplementOfFleetDBs(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	unitDir := t.TempDir()

	awake := filepath.Join(dir, "a.example.com.db")
	asleep := filepath.Join(dir, "b.example.com.db")
	unitTenant := filepath.Join(unitDir, "state.db")
	for _, p := range []string{awake, asleep, unitTenant} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := reg.Upsert(registry.Route{Host: "a.example.com", DBPath: awake}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "b.example.com", DBPath: asleep, Hibernate: true}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "c.example.com", DBPath: unitTenant,
		Hibernate: true, Backing: registry.BackingUnit}); err != nil {
		t.Fatal(err)
	}

	hosts := hostsOf(mustHibernating(t, reg))
	if !slices.Contains(hosts, "b.example.com") {
		t.Fatalf("the hibernating exec route is drilled by nobody: %v", hosts)
	}
	if slices.Contains(hosts, "a.example.com") {
		t.Fatalf("an awake route is claimed by both passes: %v", hosts)
	}
	if slices.Contains(hosts, "c.example.com") {
		t.Fatalf("a unit tenant (box-wide replicator's job) is claimed by both passes: %v", hosts)
	}

	// And nothing this pass claims may appear in the box-wide config.
	dbs, err := FleetDBs(reg, dir)
	if err != nil {
		t.Fatal(err)
	}
	cfg := LitestreamConfig(dbs, "b", "p", "eu-west-1")
	for _, h := range hosts {
		if strings.Contains(cfg, h+".db") {
			t.Fatalf("%s is replicated by BOTH passes — two replicators on one WAL:\n%s", h, cfg)
		}
	}
}

// The drill binds each verdict to the instance its provision record names,
// so a route must carry the record's account and app: the account as the
// record files it (a route's "" is the ops account).
func TestHibernatingHostsCarryTheRecordsAccountAndApp(t *testing.T) {
	dir := t.TempDir()
	reg, err := registry.Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	db := filepath.Join(dir, "x.db")
	if err := reg.Upsert(registry.Route{Host: "a.example.com", DBPath: db, Hibernate: true, Account: "acme", App: "shop"}); err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(registry.Route{Host: "b.example.com", DBPath: db, Hibernate: true, App: "blog"}); err != nil {
		t.Fatal(err)
	}
	got := mustHibernating(t, reg)
	want := []HibernatingRoute{
		{Host: "a.example.com", DBPath: db, Account: "acme", App: "shop", Hibernate: true},
		{Host: "b.example.com", DBPath: db, Account: registry.EffectiveAccount(""), App: "blog", Hibernate: true},
	}
	if !slices.Equal(got, want) {
		t.Fatalf("HibernatingHosts = %+v, want %+v", got, want)
	}
}

func hostsOf(rs []HibernatingRoute) []string {
	out := make([]string, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.Host)
	}
	return out
}

func mustHibernating(t *testing.T, reg *registry.Registry) []HibernatingRoute {
	t.Helper()
	got, err := HibernatingHosts(reg)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// --- the drill fixture -------------------------------------------------------

const (
	fxAccount = "bab"
	fxApp     = "shop"
	fxRegion  = "uk"
	fxSelf    = "box-a"
)

// swap points a seam at v for the rest of the test.
func swap[T any](t *testing.T, p *T, v T) {
	t.Helper()
	old := *p
	*p = v
	t.Cleanup(func() { *p = old })
}

// fakeClock is the drill's now: tests move it, nothing else does.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// drillFx is a deployment store holding a provision record per host, one
// real litestream replica every host plans from (unless replicaFor says
// otherwise), and stubs for the restore, the lock read and the local
// comparison, so a test drives each outcome.
type drillFx struct {
	t       *testing.T
	store   release.Store
	replica string
	empty   string
	clock   *fakeClock
	cfg     *activator.Config
	tmp     string

	// staging is this box's data bucket as the staged-copy check reads
	// it: a move's staged copy lands under moves/<host>/ here.
	staging *release.DirStore

	mu          sync.Mutex
	stagingErr  error             // when set, every staged-copy listing fails with it
	stagingList []string          // the prefixes the staged-copy check listed, in order
	replicaFor  map[string]string // prefix -> replica dir
	onList      map[string]func() // prefix -> hook run when planning lists it
	verifies    []uint64          // the txids verifyAt was asked for
	localReads  atomic.Int32
}

var (
	sharedReplicaOnce sync.Once
	sharedReplicaDir  string
	sharedReplicaErr  error
)

// sharedReplica is one real replica the whole package's tests plan from:
// it is only ever read, so building it once keeps the tests quick.
func sharedReplica(t *testing.T) string {
	t.Helper()
	sharedReplicaOnce.Do(func() {
		dir, err := os.MkdirTemp("", "ops-drill-replica-")
		if err != nil {
			sharedReplicaErr = err
			return
		}
		sharedReplicaDir = dir
		dbdoortest.Replicate(t, dir, 3)
	})
	if sharedReplicaErr != nil {
		t.Fatal(sharedReplicaErr)
	}
	return sharedReplicaDir
}

func TestMain(m *testing.M) {
	switch os.Getenv("STAND_IN") {
	case "aws":
		os.Exit(standInAWS(os.Args[1:]))
	case "carlos":
		os.Exit(standInCarlos(os.Args[1:]))
	}
	code := m.Run()
	if sharedReplicaDir != "" {
		os.RemoveAll(sharedReplicaDir)
	}
	os.Exit(code)
}

func newDrillFx(t *testing.T, hosts ...string) *drillFx {
	t.Helper()
	fx := &drillFx{
		t:          t,
		store:      newVersionedStore(t.TempDir()), // versioned, as the deployment bucket is
		replica:    sharedReplica(t),
		empty:      t.TempDir(),
		clock:      &fakeClock{t: at("2026-11-12T03:00:00Z")},
		cfg:        &activator.Config{Bucket: "instances", Prefix: "hib", Region: "eu-west-1"},
		tmp:        t.TempDir(),
		replicaFor: map[string]string{},
		onList:     map[string]func(){},
		staging:    release.NewDirStore(t.TempDir()),
	}
	for _, h := range hosts {
		fx.putRecord(fxAccount, h, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), nil)
	}
	swap(t, &openReplica, func(_ context.Context, bucket, prefix, region string) (dbdoor.ReplicaReader, error) {
		if bucket != fx.cfg.Bucket || region != fx.cfg.Region {
			t.Errorf("replica opened in %s/%s, want %s/%s", bucket, region, fx.cfg.Bucket, fx.cfg.Region)
		}
		fx.mu.Lock()
		dir, ok := fx.replicaFor[prefix]
		hook := fx.onList[prefix]
		fx.mu.Unlock()
		if !ok {
			dir = fx.replica
		}
		return &hookReader{ReplicaReader: lsfile.NewReplicaClient(dir), hook: hook}, nil
	})
	swap(t, &verifyAt, func(context.Context, lease.ReplicaReader, string, string, uint64) (uint32, error) {
		return 1, nil
	})
	swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
		return false, "", time.Time{}, nil
	})
	swap(t, &openStaging, func(_ context.Context, bucket, region string) (release.PageLister, error) {
		if bucket != fx.cfg.Bucket || region != fx.cfg.Region {
			t.Errorf("staging opened in %s/%s, want %s/%s", bucket, region, fx.cfg.Bucket, fx.cfg.Region)
		}
		return stagingSpy{fx: fx}, nil
	})
	real := localFreshness
	swap(t, &localFreshness, func(dbPath string, counter uint32, counterErr error) (freshness, string) {
		fx.localReads.Add(1)
		return real(dbPath, counter, counterErr)
	})
	return fx
}

// stubVerify replaces the restore; it records the txid it was asked for.
func (fx *drillFx) stubVerify(fn func(ctx context.Context, prefix, dir string, txid uint64) (uint32, error)) {
	swap(fx.t, &verifyAt, func(ctx context.Context, rd lease.ReplicaReader, prefix, dir string, txid uint64) (uint32, error) {
		if rd == nil {
			fx.t.Error("restore with no reader: it must read the planner's listing")
		}
		fx.mu.Lock()
		fx.verifies = append(fx.verifies, txid)
		fx.mu.Unlock()
		return fn(ctx, prefix, dir, txid)
	})
}

func (fx *drillFx) prefix(host string) string { return activator.HibernatePrefix(fx.cfg.Prefix, host) }

func (fx *drillFx) putRecord(acct, host string, created time.Time, mutate func(*provision.Record)) {
	fx.t.Helper()
	yes := true
	rec := provision.Record{Account: acct, App: fxApp, Host: host, Region: fxRegion, CreatedAt: created, Hibernate: &yes}
	if mutate != nil {
		mutate(&rec)
	}
	body, err := json.Marshal(rec)
	if err != nil {
		fx.t.Fatal(err)
	}
	key := provision.RecordKey(acct, fxApp, host)
	if err := fx.store.Delete(context.Background(), key); err != nil {
		fx.t.Fatal(err)
	}
	if _, err := fx.store.Put(context.Background(), key, body, ""); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *drillFx) deleteRecord(acct, host string) {
	fx.t.Helper()
	if err := fx.store.Delete(context.Background(), provision.RecordKey(acct, fxApp, host)); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *drillFx) record(host string) provision.Record {
	fx.t.Helper()
	rec, err := provision.GetRecord(context.Background(), fx.store, fxAccount, fxApp, host)
	if err != nil {
		fx.t.Fatal(err)
	}
	return *rec
}

func (fx *drillFx) identity(host string) dbverify.Identity {
	fx.t.Helper()
	rec := fx.record(host)
	inc, err := provision.Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		fx.t.Fatal(err)
	}
	return dbverify.Identity{Account: fxAccount, App: fxApp, Host: host, Region: fxRegion, Incarnation: inc}
}

func (fx *drillFx) drill() Drill {
	return Drill{Cfg: fx.cfg, Store: fx.store, Region: fxRegion, SelfRef: fxSelf, TmpDir: fx.tmp}
}

func (fx *drillFx) routes(hosts ...string) []HibernatingRoute {
	out := make([]HibernatingRoute, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, HibernatingRoute{Host: h, Account: fxAccount, App: fxApp})
	}
	return out
}

func (fx *drillFx) run(ctx context.Context, d Drill, hosts []HibernatingRoute, publish func(RunResults) bool) map[string]dbverify.Verdict {
	return fx.runAll(ctx, d, hosts, publish).Verdicts
}

// runAll is run with the hosts left out too.
func (fx *drillFx) runAll(ctx context.Context, d Drill, hosts []HibernatingRoute, publish func(RunResults) bool) RunResults {
	return VerifyHibernating(ctx, d, hosts, fx.clock.Now, publish)
}

// plan is the plan the shared replica gives today.
func (fx *drillFx) plan() dbdoor.RestorePlan {
	fx.t.Helper()
	p, err := dbdoor.PlanFrom(context.Background(), lsfile.NewReplicaClient(fx.replica), time.Time{})
	if err != nil {
		fx.t.Fatal(err)
	}
	return p
}

// fullCopyAt is when the shared replica's first file was written.
func (fx *drillFx) fullCopyAt() time.Time {
	fx.t.Helper()
	raw, err := os.ReadFile(lsfile.NewReplicaClient(fx.replica).LTXFilePath(0, 1, 1))
	if err != nil {
		fx.t.Fatal(err)
	}
	var h ltx.Header
	if err := h.UnmarshalBinary(raw[:ltx.HeaderSize]); err != nil {
		fx.t.Fatal(err)
	}
	return time.UnixMilli(h.Timestamp).UTC()
}

func (fx *drillFx) scratchEmpty() {
	fx.t.Helper()
	ents, err := os.ReadDir(fx.tmp)
	if err != nil {
		fx.t.Fatal(err)
	}
	if len(ents) != 0 {
		var names []string
		for _, e := range ents {
			names = append(names, e.Name())
		}
		fx.t.Fatalf("scratch left behind in %s: %v", fx.tmp, names)
	}
}

// hookReader runs hook once, when the planner first lists the replica.
type hookReader struct {
	dbdoor.ReplicaReader
	hook func()
	once sync.Once
}

func (r *hookReader) LTXFiles(ctx context.Context, level int, seek ltx.TXID, useMetadata bool) (ltx.FileIterator, error) {
	if r.hook != nil {
		r.once.Do(r.hook)
	}
	return r.ReplicaReader.LTXFiles(ctx, level, seek, useMetadata)
}

// --- the verdicts --------------------------------------------------------------

// The three results, and that a never-woken instance is neither a pass nor
// a failure.
func TestVerifyHibernatingVerdicts(t *testing.T) {
	fx := newDrillFx(t, "good.example.com", "damaged.example.com", "new.example.com")
	fx.replicaFor[fx.prefix("new.example.com")] = fx.empty
	fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
		if strings.Contains(prefix, "damaged") {
			return 0, fmt.Errorf("%w: integrity_check: page 4 corrupt", lease.ErrCheckFailed)
		}
		return 1, nil
	})
	got := fx.run(context.Background(), fx.drill(),
		fx.routes("good.example.com", "damaged.example.com", "new.example.com"), nil)

	if v := got["good.example.com"]; !v.OK() {
		t.Fatalf("clean replica verdict = %+v", v)
	} else if made := fx.fullCopyAt(); !v.SnapshotAt.Equal(made) {
		t.Fatalf("the full copy it started from is dated %v, want %v", v.SnapshotAt, made)
	}
	if v := got["damaged.example.com"]; v.Result != dbverify.ResultFailed || v.Reason != ReasonRestoreError {
		t.Fatalf("damaged replica must be a failure, got %+v", v)
	}
	if v := got["new.example.com"]; !v.Unverified() || v.Reason != ReasonNothingReplicated {
		t.Fatalf("never-woken instance must be unverified, nothing_replicated, got %+v", v)
	}

	rec := dbverify.Merge(nil, fxSelf, fx.clock.Now(),
		[]string{"good.example.com", "damaged.example.com", "new.example.com"}, got)
	if rec.Failures() != 1 || rec.Unverified() != 1 {
		t.Fatalf("Failures() = %d, Unverified() = %d; want 1 and 1", rec.Failures(), rec.Unverified())
	}
	fx.scratchEmpty()
}

// TestVerifyHibernatingLeavesOutAHostWithNoDatabase: a host whose replica
// holds nothing and whose live database file is absent from this box has
// no database to back up (a static site, an instance that never opened
// one). It gets no verdict: the run leaves it out, with when and the
// incarnation. Only a proven absence counts: a file that is there, any
// other answer from the disk, a relative path, and a route with no
// database path keep nothing_replicated. Absence here proves nothing for
// an HA host unless this box holds its lease (the evidence freshness
// trusts); nor for a host whose prior verdict, for this incarnation,
// shows it once had data. And the leave-out comes last: a host the
// bracket refused, or whose bracket did not close clean, keeps the
// verdict that says so.
func TestVerifyHibernatingLeavesOutAHostWithNoDatabase(t *testing.T) {
	const host = "site.example.com"
	dir := t.TempDir()
	absent := filepath.Join(dir, "absent.db")
	present := filepath.Join(dir, "present.db")
	notADir := filepath.Join(dir, "file")
	dangling := filepath.Join(dir, "dangling.db")
	for _, p := range []string{present, notADir} {
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(dir, "nowhere.db"), dangling); err != nil {
		t.Fatal(err)
	}
	lock := func(held bool, owner string, err error) func(fx *drillFx) {
		return func(fx *drillFx) {
			swap(fx.t, &lockState, func(_ context.Context, _, location, _ string) (bool, string, time.Time, error) {
				if location != fx.prefix(host) {
					fx.t.Errorf("lock read at %s, want %s", location, fx.prefix(host))
				}
				return held, owner, time.Now().Add(time.Minute), err
			})
		}
	}
	prior := func(mutate func(fx *drillFx, v *dbverify.Verdict)) func(fx *drillFx) dbverify.Verdict {
		return func(fx *drillFx) dbverify.Verdict {
			v := dbverify.Verdict{Result: dbverify.ResultUnverified, Reason: ReasonNothingReplicated, Identity: fx.identity(host),
				UnverifiedRuns: 2, FirstSeen: at("2026-11-01T03:00:00Z"), VerifiedAt: at("2026-11-11T03:00:00Z")}
			mutate(fx, &v)
			return v
		}
	}
	cases := map[string]struct {
		dbPath  string
		ha      bool
		setup   func(fx *drillFx)
		prior   func(fx *drillFx) dbverify.Verdict
		leftOut bool
		reason  string
	}{
		"no database file":          {dbPath: absent, leftOut: true},
		"database file present":     {dbPath: present, reason: ReasonNothingReplicated},
		"stat fails another way":    {dbPath: filepath.Join(notADir, "x.db"), reason: ReasonNothingReplicated},
		"a dangling symlink":        {dbPath: dangling, reason: ReasonNothingReplicated},
		"no database path recorded": {dbPath: "", reason: ReasonNothingReplicated},
		"a relative database path":  {dbPath: filepath.Join("no-such-dir", "site.db"), reason: ReasonNothingReplicated},
		"no record": {dbPath: absent, reason: dbverify.ReasonNoRecord,
			setup: func(fx *drillFx) { fx.deleteRecord(fxAccount, host) }},
		"a staged copy waits": {dbPath: absent, reason: ReasonMoving,
			setup: func(fx *drillFx) { fx.stage(host) }},
		"staging unreadable": {dbPath: absent, reason: ReasonStorageUnavailable,
			setup: func(fx *drillFx) { fx.stagingErr = errors.New("AccessDenied") }},
		"record changed during the test": {dbPath: absent, reason: ReasonRecordChanged,
			setup: func(fx *drillFx) {
				fx.onList[fx.prefix(host)] = func() { fx.deleteRecord(fxAccount, host) }
			}},

		"HA, this box holds the lease": {dbPath: absent, ha: true, leftOut: true,
			setup: lock(true, selfOwner(fxSelf), nil)},
		"HA, no lease holder": {dbPath: absent, ha: true, reason: ReasonNothingReplicated,
			setup: lock(false, "", nil)},
		"HA, another box holds the lease": {dbPath: absent, ha: true, reason: ReasonNothingReplicated,
			setup: lock(true, selfOwner("box-b"), nil)},
		"HA, the lease cannot be read": {dbPath: absent, ha: true, reason: ReasonNothingReplicated,
			setup: lock(true, selfOwner(fxSelf), errors.New("SlowDown"))},

		"prior unverified, never decided": {dbPath: absent, leftOut: true,
			prior: prior(func(*drillFx, *dbverify.Verdict) {})},
		"prior passed, same incarnation": {dbPath: absent, reason: ReasonNothingReplicated,
			prior: prior(func(_ *drillFx, v *dbverify.Verdict) { v.Result, v.Reason = dbverify.ResultPassed, "" })},
		"prior failed, same incarnation": {dbPath: absent, reason: ReasonNothingReplicated,
			prior: prior(func(_ *drillFx, v *dbverify.Verdict) { v.Result, v.Reason = dbverify.ResultFailed, ReasonRestoreError })},
		"prior restored a position": {dbPath: absent, reason: ReasonNothingReplicated,
			prior: prior(func(_ *drillFx, v *dbverify.Verdict) { v.TXID = 7 })},
		"prior was decided once": {dbPath: absent, reason: ReasonNothingReplicated,
			prior: prior(func(_ *drillFx, v *dbverify.Verdict) { v.LastDecidedAt = at("2026-11-05T03:00:00Z") })},
		"prior passed, identity unknown": {dbPath: absent, reason: ReasonNothingReplicated,
			prior: prior(func(_ *drillFx, v *dbverify.Verdict) {
				v.Result, v.Reason, v.Identity = dbverify.ResultPassed, "", dbverify.Identity{}
			})},
		"prior passed, another incarnation": {dbPath: absent, leftOut: true,
			prior: prior(func(_ *drillFx, v *dbverify.Verdict) {
				v.Result, v.Reason = dbverify.ResultPassed, ""
				v.Identity.Incarnation = "an-earlier-one"
			})},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newDrillFx(t, host)
			fx.replicaFor[fx.prefix(host)] = fx.empty
			if c.setup != nil {
				c.setup(fx)
			}
			rt := fx.routes(host)
			rt[0].DBPath, rt[0].HA = c.dbPath, c.ha
			d := fx.drill()
			if c.prior != nil {
				d.Prior = &dbverify.Record{V: 2, Box: fxSelf, Hosts: map[string]dbverify.Verdict{host: c.prior(fx)}}
			}
			res := fx.runAll(context.Background(), d, rt, nil)
			v, decided := res.Verdicts[host]
			lo, left := res.LeftOut[host]
			switch {
			case c.leftOut && (decided || !left):
				t.Fatalf("verdict %+v (decided %v), left out %v; want no verdict, left out", v, decided, res.LeftOut)
			case c.leftOut && (!lo.At.Equal(fx.clock.Now()) || lo.Incarnation != fx.identity(host).Incarnation):
				t.Fatalf("left out as %+v, want at %s, incarnation %s", lo, fx.clock.Now(), fx.identity(host).Incarnation)
			case !c.leftOut && (!decided || left):
				t.Fatalf("left out %v, verdict %v; want unverified/%s", res.LeftOut, decided, c.reason)
			case !c.leftOut && (!v.Unverified() || v.Reason != c.reason):
				t.Fatalf("verdict %s/%s, want unverified/%s (%+v)", v.Result, v.Reason, c.reason, v)
			}
			fx.scratchEmpty()
		})
	}
}

// The per-host prefix must be the one the activator actually writes to, or
// every drill reports "no replica" over perfectly good backups; the lock
// read is the same prefix's.
func TestVerifyHibernatingUsesTheActivatorsPrefix(t *testing.T) {
	fx := newDrillFx(t, "x.example.com")
	want := activator.HibernatePrefix("hib", "x.example.com")
	var planned, restored, locked string
	real := openReplica
	swap(t, &openReplica, func(ctx context.Context, bucket, prefix, region string) (dbdoor.ReplicaReader, error) {
		planned = prefix
		return real(ctx, bucket, prefix, region)
	})
	fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
		restored = prefix
		return 1, nil
	})
	swap(t, &lockState, func(_ context.Context, bucket, location, region string) (bool, string, time.Time, error) {
		locked = location
		return false, "", time.Time{}, nil
	})
	got := fx.run(context.Background(), fx.drill(), fx.routes("x.example.com"), nil)

	if planned != want || restored != want || locked != want {
		t.Fatalf("planned %q, restored %q, read the lock at %q; the activator writes %q", planned, restored, locked, want)
	}
	if got["x.example.com"].Prefix != want {
		t.Fatalf("verdict prefix %q, want %q", got["x.example.com"].Prefix, want)
	}
}

// A capped run visits the cap and no more; the default is no cap.
func TestVerifyHibernatingHonoursTheCap(t *testing.T) {
	fx := newDrillFx(t, "a.example.com", "b.example.com", "c.example.com")
	calls := 0
	fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
		calls++
		return 1, nil
	})
	d := fx.drill()
	d.Max = 2
	got := fx.run(context.Background(), d, fx.routes("a.example.com", "b.example.com", "c.example.com"), nil)
	if calls != 2 || len(got) != 2 {
		t.Fatalf("restored %d replicas, returned %d verdicts under --max 2", calls, len(got))
	}

	opts, err := parseHibernateVerifyFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.max != 0 {
		t.Fatalf("--max defaults to %d, want 0 (no cap)", opts.max)
	}
	calls = 0
	d.Max = opts.max
	got = fx.run(context.Background(), d, fx.routes("a.example.com", "b.example.com", "c.example.com"), nil)
	if calls != 3 || len(got) != 3 {
		t.Fatalf("with no cap: restored %d, %d verdicts; want 3 and 3", calls, len(got))
	}
}

// The flags: a 45-minute budget, no cap, a 10-minute publish interval kept
// out of the usage text.
func TestHibernateVerifyFlags(t *testing.T) {
	opts, err := parseHibernateVerifyFlags(nil)
	if err != nil {
		t.Fatal(err)
	}
	if opts.budget != 45*time.Minute || opts.max != 0 || opts.publishEvery != 10*time.Minute {
		t.Fatalf("defaults budget %s, max %d, publish-every %s; want 45m, 0, 10m", opts.budget, opts.max, opts.publishEvery)
	}
	opts, err = parseHibernateVerifyFlags([]string{"-budget", "5m", "-max", "3", "-publish-every", "1m"})
	if err != nil {
		t.Fatal(err)
	}
	if opts.budget != 5*time.Minute || opts.max != 3 || opts.publishEvery != time.Minute {
		t.Fatalf("parsed %+v", opts)
	}
	var usage bytes.Buffer
	if _, err := parseHibernateVerifyFlagsTo(&usage, []string{"-h"}); err == nil {
		t.Fatal("-h parsed as a run")
	}
	if !strings.Contains(usage.String(), "--budget") || strings.Contains(usage.String(), "publish-every") {
		t.Fatalf("usage should name --budget and hide --publish-every:\n%s", usage.String())
	}
}

// Oldest-first is what makes a capped drill cover the whole fleet over time
// instead of re-drilling the same alphabetical head every night.
func TestOldestFirstPutsNeverVerifiedThenStalest(t *testing.T) {
	prior := &dbverify.Record{Hosts: map[string]dbverify.Verdict{
		"recent.example.com": {Result: dbverify.ResultPassed, VerifiedAt: at("2026-08-14T00:00:00Z")},
		"stale.example.com":  {Result: dbverify.ResultPassed, VerifiedAt: at("2026-08-01T00:00:00Z")},
	}}
	got := hostsOf(OldestFirst(bare("recent.example.com", "stale.example.com", "never.example.com"), prior))
	want := []string{"never.example.com", "stale.example.com", "recent.example.com"}
	if !slices.Equal(got, want) {
		t.Fatalf("OldestFirst = %v, want %v", got, want)
	}

	// With no prior record at all, the order must still be deterministic.
	if got := hostsOf(OldestFirst(bare("b.example.com", "a.example.com"), nil)); !slices.Equal(got, []string{"a.example.com", "b.example.com"}) {
		t.Fatalf("OldestFirst with no prior record = %v", got)
	}
}

func bare(hosts ...string) []HibernatingRoute {
	out := make([]HibernatingRoute, 0, len(hosts))
	for _, h := range hosts {
		out = append(out, HibernatingRoute{Host: h})
	}
	return out
}

// selfOwner is a lock owner string this box wrote.
func selfOwner(ref string) string {
	return hafresh.OwnerFor(hafresh.Self{Ref: ref, IID: "i-0123"}, 4242, false)
}

// A replica restores clean but stopped moving while the database it
// mirrors kept writing: on the box that holds the lease, that is a failure.
func TestVerifyHibernatingCatchesAStaleReplica(t *testing.T) {
	fx := newDrillFx(t, "frozen.example.com")
	live := filepath.Join(t.TempDir(), "live.db")
	writeCounterDB(t, live, 30)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(live, old, old); err != nil {
		t.Fatal(err)
	}
	fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) { return 2, nil })
	swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
		return true, selfOwner(fxSelf), time.Now().Add(time.Minute), nil
	})
	rt := fx.routes("frozen.example.com")
	rt[0].DBPath = live
	got := fx.run(context.Background(), fx.drill(), rt, nil)

	v := got["frozen.example.com"]
	if v.Result != dbverify.ResultFailed || v.Reason != ReasonStale || v.Freshness != dbverify.FreshnessStale {
		t.Fatalf("a replica frozen while its instance kept writing: %+v", v)
	}
	if !strings.Contains(v.Detail, "backup change counter") {
		t.Fatalf("verdict does not say what is wrong: %q", v.Detail)
	}
}

// TestVerifyHibernatingBindsIdentity: a pass names the instance it tested,
// the position it restored (the plan's, which the restore was pinned to),
// and when the bracket opened.
func TestVerifyHibernatingBindsIdentity(t *testing.T) {
	fx := newDrillFx(t, "shop.example.com")
	plan := fx.plan()
	opened := fx.clock.Now()
	fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
		fx.clock.Advance(3 * time.Minute)
		return 1, nil
	})
	got := fx.run(context.Background(), fx.drill(), fx.routes("shop.example.com"), nil)

	v := got["shop.example.com"]
	want := dbverify.Verdict{
		Result: dbverify.ResultPassed, Identity: fx.identity("shop.example.com"), Prefix: fx.prefix("shop.example.com"),
		BracketOpenedAt: opened, VerifiedAt: opened.Add(3 * time.Minute),
		TXID: plan.TXID, WrittenAt: plan.At, RestoredBytes: plan.RestoredBytes, SnapshotAt: fx.fullCopyAt(),
		Freshness: dbverify.FreshnessUnknown, ImageCheck: imagePlacement,
	}
	v.Detail = ""
	if v != want {
		t.Fatalf("verdict\n got %+v\nwant %+v", v, want)
	}
	if plan.TXID == 0 || plan.RestoredBytes == 0 || plan.At.IsZero() {
		t.Fatalf("the fixture's plan is empty: %+v", plan)
	}
	if !slices.Equal(fx.verifies, []uint64{plan.TXID}) {
		t.Fatalf("restores pinned to %v, want the plan's %d", fx.verifies, plan.TXID)
	}
}

// TestVerifyHibernatingBracket: whatever the restore found, an instance
// whose record changed between the capture and the confirm gets no verdict
// from the copy: always unverified, record_changed or moving (P-11).
func TestVerifyHibernatingBracket(t *testing.T) {
	const host = "shop.example.com"
	recreated := time.Date(2026, 11, 12, 3, 1, 0, 0, time.UTC)
	changes := map[string]struct {
		change func(fx *drillFx)
		reason string
	}{
		"deleted":                {func(fx *drillFx) { fx.deleteRecord(fxAccount, host) }, ReasonRecordChanged},
		"recreated same account": {func(fx *drillFx) { fx.putRecord(fxAccount, host, recreated, nil) }, ReasonRecordChanged},
		"recreated another account": {func(fx *drillFx) {
			fx.deleteRecord(fxAccount, host)
			fx.putRecord("cde", host, recreated, nil)
		}, ReasonRecordChanged},
		"moving": {func(fx *drillFx) {
			fx.putRecord(fxAccount, host, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), func(r *provision.Record) {
				r.Move = &provision.MoveState{ID: "mv_x", To: "ie", State: "requested"}
			})
		}, ReasonMoving},
		// A whole move began and closed inside the test (R1b): Move was
		// never seen, but the close left its outcome in LastMove.
		"a move completed": {func(fx *drillFx) {
			fx.putRecord(fxAccount, host, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), func(r *provision.Record) {
				r.LastMove = &provision.MoveOutcome{ID: "mv_x", Outcome: "done", At: time.Date(2026, 11, 12, 3, 0, 30, 0, time.UTC)}
			})
		}, ReasonMoving},
	}
	outcomes := map[string]struct {
		empty bool
		err   error
	}{
		"restored":          {},
		"empty plan":        {empty: true},
		"restore error":     {err: errors.New("restore: decode header: EOF")},
		"integrity failure": {err: fmt.Errorf("%w: integrity_check: page 4 corrupt", lease.ErrCheckFailed)},
	}
	for cname, c := range changes {
		for _, when := range []string{"planning", "download"} {
			for oname, o := range outcomes {
				if o.empty && when == "download" {
					continue // an empty plan downloads nothing
				}
				t.Run(cname+"/"+when+"/"+oname, func(t *testing.T) {
					fx := newDrillFx(t, host)
					want := fx.identity(host)
					if o.empty {
						fx.replicaFor[fx.prefix(host)] = fx.empty
					}
					if when == "planning" {
						fx.onList[fx.prefix(host)] = func() { c.change(fx) }
					}
					restores := 0
					fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
						restores++
						if when == "download" {
							c.change(fx)
						}
						return 1, o.err
					})
					got := fx.run(context.Background(), fx.drill(), fx.routes(host), nil)
					v, ok := got[host]
					if !ok {
						t.Fatal("no verdict at all")
					}
					if v.Result != dbverify.ResultUnverified || v.Reason != c.reason {
						t.Fatalf("verdict %s/%s, want unverified/%s (%+v)", v.Result, v.Reason, c.reason, v)
					}
					if v.Identity != want {
						t.Fatalf("verdict names %+v, want the instance the bracket opened on, %+v", v.Identity, want)
					}
					if v.TXID != 0 || v.RestoredBytes != 0 || v.Freshness == dbverify.FreshnessStale {
						t.Fatalf("a discarded restore left its findings in the verdict: %+v", v)
					}
					if o.empty && restores != 0 {
						t.Fatalf("an empty plan was restored %d times", restores)
					}
					fx.scratchEmpty()
				})
			}
		}
	}
}

// A host the bracket cannot open on (mid-move, in another region, retired
// or missing) is not drilled.
func TestVerifyHibernatingRefusesBeforePlanning(t *testing.T) {
	fx := newDrillFx(t, "moving.example.com", "elsewhere.example.com", "retired.example.com")
	fx.putRecord(fxAccount, "moving.example.com", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), func(r *provision.Record) {
		r.Move = &provision.MoveState{ID: "mv_x", To: "ie", State: "requested"}
	})
	fx.putRecord(fxAccount, "elsewhere.example.com", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), func(r *provision.Record) {
		r.Region = "ie"
	})
	// provision.GetRecord reads a retired record as absent: no instance.
	fx.putRecord(fxAccount, "retired.example.com", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), func(r *provision.Record) {
		r.Retired = true
	})
	planned := false
	swap(t, &openReplica, func(context.Context, string, string, string) (dbdoor.ReplicaReader, error) {
		planned = true
		return nil, errors.New("not reached")
	})
	got := fx.run(context.Background(), fx.drill(), fx.routes("moving.example.com", "elsewhere.example.com", "retired.example.com", "gone.example.com"), nil)
	if planned {
		t.Fatal("a refused capture went on to plan")
	}
	if v := got["moving.example.com"]; v.Reason != ReasonMoving || !v.Unverified() || v.Identity.Host != "moving.example.com" {
		t.Fatalf("moving: %+v", v)
	}
	// A record that places the instance in another region is no record of
	// it here: record_changed is only a change between open and close.
	if v := got["elsewhere.example.com"]; v.Reason != dbverify.ReasonNoRecord || !v.Unverified() {
		t.Fatalf("a record in another region: %+v, want no_record", v)
	}
	for _, h := range []string{"retired.example.com", "gone.example.com"} {
		if v := got[h]; v.Reason != dbverify.ReasonNoRecord || !v.Unverified() {
			t.Fatalf("%s, no record: %+v, want no_record", h, v)
		}
	}
}

// TestVerifyHibernatingNoRecordOnlyAtCapture: a sleeping host with no
// instance record when the bracket opens is no_record, which holds the
// streak, so night after night it never raises the unverified alert. A
// record that disappears after the bracket opened is a change during the
// test: record_changed, which counts.
func TestVerifyHibernatingNoRecordOnlyAtCapture(t *testing.T) {
	const host = "shop.example.com"
	nights := func(t *testing.T, fx *drillFx, reset func()) (dbverify.Verdict, int) {
		t.Helper()
		var rec *dbverify.Record
		var v dbverify.Verdict
		for i := 0; i < 4; i++ {
			reset()
			v = fx.run(context.Background(), fx.drill(), fx.routes(host), nil)[host]
			rec = dbverify.Merge(rec, fxSelf, fx.clock.Now(), []string{host}, map[string]dbverify.Verdict{host: v})
			fx.clock.Advance(24 * time.Hour)
		}
		return v, rec.Hosts[host].UnverifiedRuns
	}
	t.Run("missing when the bracket opens", func(t *testing.T) {
		fx := newDrillFx(t)
		restored := false
		fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
			restored = true
			return 1, nil
		})
		v, streak := nights(t, fx, func() {})
		if !v.Unverified() || v.Reason != dbverify.ReasonNoRecord {
			t.Fatalf("verdict %+v, want unverified/no_record", v)
		}
		if restored {
			t.Fatal("a host with no record was restored")
		}
		if streak != 0 {
			t.Fatalf("four no_record nights left a streak of %d, want 0", streak)
		}
	})
	t.Run("deleted after the bracket opened", func(t *testing.T) {
		fx := newDrillFx(t)
		created := time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC)
		fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
			fx.deleteRecord(fxAccount, host)
			return 1, nil
		})
		v, streak := nights(t, fx, func() { fx.putRecord(fxAccount, host, created, nil) })
		if !v.Unverified() || v.Reason != ReasonRecordChanged {
			t.Fatalf("verdict %+v, want unverified/record_changed", v)
		}
		if streak != 4 {
			t.Fatalf("four record_changed nights left a streak of %d, want 4", streak)
		}
	})
}

// Compaction between the plan and the restore makes the planned position
// unrestorable: not a failure. The drill plans again once; twice is
// unverified, plan_moved.
func TestVerifyHibernatingReplansOnceWhenThePlanMoves(t *testing.T) {
	moved := fmt.Errorf("restore: %w", litestream.ErrTxNotAvailable)
	t.Run("once", func(t *testing.T) {
		fx := newDrillFx(t, "a.example.com")
		n := 0
		fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
			n++
			if n == 1 {
				return 0, moved
			}
			return 1, nil
		})
		v := fx.run(context.Background(), fx.drill(), fx.routes("a.example.com"), nil)["a.example.com"]
		if !v.OK() || n != 2 {
			t.Fatalf("after one replan: %+v (%d restores)", v, n)
		}
	})
	t.Run("twice", func(t *testing.T) {
		fx := newDrillFx(t, "a.example.com")
		n := 0
		fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
			n++
			return 0, moved
		})
		v := fx.run(context.Background(), fx.drill(), fx.routes("a.example.com"), nil)["a.example.com"]
		if !v.Unverified() || v.Reason != ReasonPlanMoved || n != 2 {
			t.Fatalf("after two moved plans: %+v (%d restores)", v, n)
		}
		fx.scratchEmpty()
	})
}

// TestVerifyHibernatingFreshnessOnlyOnLeaseHolder: the local database is
// compared only when this box provably holds the live lease (P-14).
func TestVerifyHibernatingFreshnessOnlyOnLeaseHolder(t *testing.T) {
	live := filepath.Join(t.TempDir(), "live.db")
	writeCounterDB(t, live, 30)
	old := time.Now().Add(-2 * time.Hour)
	if err := os.Chtimes(live, old, old); err != nil {
		t.Fatal(err)
	}
	type lock struct {
		held  bool
		owner string
		err   error
	}
	for name, l := range map[string]lock{
		"held by another box":   {true, selfOwner("box-b"), nil},
		"expired, self-owned":   {false, selfOwner(fxSelf), nil},
		"absent":                {false, "", nil},
		"malformed owner":       {true, fxSelf + ":4242", nil},
		"release marker":        {true, hafresh.MarkerOwner(hafresh.Marker{Box: fxSelf}), nil},
		"unreadable":            {false, "", errors.New("lease: decode lock.json: unexpected EOF")},
		"unreadable but held":   {true, selfOwner(fxSelf), errors.New("lease: read: timeout")},
		"held, owner names ref": {true, "box/v1;ref=" + fxSelf, nil},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newDrillFx(t, "a.example.com")
			fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) { return 2, nil })
			swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
				return l.held, l.owner, time.Now(), l.err
			})
			rt := fx.routes("a.example.com")
			rt[0].DBPath = live
			v := fx.run(context.Background(), fx.drill(), rt, nil)["a.example.com"]
			if !v.OK() || v.Freshness != dbverify.FreshnessUnknown {
				t.Fatalf("verdict %+v, want passed with unknown freshness", v)
			}
			if n := fx.localReads.Load(); n != 0 {
				t.Fatalf("the local database was read %d times without the lease", n)
			}
		})
	}
	t.Run("held by this box", func(t *testing.T) {
		fx := newDrillFx(t, "a.example.com")
		fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) { return 2, nil })
		swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
			return true, selfOwner(fxSelf), time.Now().Add(time.Minute), nil
		})
		rt := fx.routes("a.example.com")
		rt[0].DBPath = live
		v := fx.run(context.Background(), fx.drill(), rt, nil)["a.example.com"]
		if v.Result != dbverify.ResultFailed || v.Freshness != dbverify.FreshnessStale || fx.localReads.Load() != 1 {
			t.Fatalf("verdict %+v (%d local reads), want failed/stale", v, fx.localReads.Load())
		}
	})
	t.Run("held by this box, keeping up", func(t *testing.T) {
		fx := newDrillFx(t, "a.example.com")
		fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) { return 1 << 20, nil })
		swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
			return true, selfOwner(fxSelf), time.Now().Add(time.Minute), nil
		})
		rt := fx.routes("a.example.com")
		rt[0].DBPath = live
		v := fx.run(context.Background(), fx.drill(), rt, nil)["a.example.com"]
		if !v.OK() || v.Freshness != dbverify.FreshnessNotStale {
			t.Fatalf("verdict %+v, want passed/not_stale", v)
		}
	})
	// The two unknowns of spec §5.3 pass the restore and are never
	// not_stale: a WAL-mode source's counter proves nothing when level, and
	// a copy behind a source written within the grace window is behind.
	unknowns := map[string]func(t *testing.T) (string, uint32){
		"WAL-mode source, level": func(t *testing.T) (string, uint32) {
			p := filepath.Join(t.TempDir(), "wal.db")
			writeWALCounterDB(t, p, 30)
			n, err := ChangeCounter(p)
			if err != nil {
				t.Fatal(err)
			}
			return p, n
		},
		"source signature damaged, level": func(t *testing.T) (string, uint32) {
			p := filepath.Join(t.TempDir(), "damaged.db")
			writeCounterDB(t, p, 30)
			old := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
			n, err := ChangeCounter(p)
			if err != nil {
				t.Fatal(err)
			}
			damageSignatureNUL(t, p)
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
			return p, n
		},
		"mixed-version source, level": func(t *testing.T) (string, uint32) {
			p := filepath.Join(t.TempDir(), "mixed.db")
			writeMixedCounterDB(t, p, 30)
			old := time.Now().Add(-2 * time.Hour)
			if err := os.Chtimes(p, old, old); err != nil {
				t.Fatal(err)
			}
			n, err := ChangeCounter(p)
			if err != nil {
				t.Fatal(err)
			}
			return p, n
		},
		"behind a recent write": func(t *testing.T) (string, uint32) {
			p := filepath.Join(t.TempDir(), "busy.db")
			writeCounterDB(t, p, 30)
			return p, 2
		},
	}
	for name, source := range unknowns {
		t.Run("held by this box, "+name, func(t *testing.T) {
			dbPath, counter := source(t)
			fx := newDrillFx(t, "a.example.com")
			fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) { return counter, nil })
			swap(t, &lockState, func(context.Context, string, string, string) (bool, string, time.Time, error) {
				return true, selfOwner(fxSelf), time.Now().Add(time.Minute), nil
			})
			rt := fx.routes("a.example.com")
			rt[0].DBPath = dbPath
			v := fx.run(context.Background(), fx.drill(), rt, nil)["a.example.com"]
			if !v.OK() || v.Freshness != dbverify.FreshnessUnknown || fx.localReads.Load() != 1 {
				t.Fatalf("verdict %+v (%d local reads), want passed/unknown", v, fx.localReads.Load())
			}
		})
	}
}

// TestVerifyHibernatingBudget: the budget is measured on the run's clock;
// once it is spent no further host starts, and those left keep their
// earlier verdict (or are not_reached) through Merge. Oldest first means the
// hosts dropped are the most recently verified.
func TestVerifyHibernatingBudget(t *testing.T) {
	hosts := []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com"}
	fx := newDrillFx(t, hosts...)
	prior := &dbverify.Record{V: 2, Box: fxSelf, Hosts: map[string]dbverify.Verdict{
		"a.example.com": {Result: dbverify.ResultPassed, VerifiedAt: at("2026-11-10T03:00:00Z"), Identity: fx.identity("a.example.com")},
		"b.example.com": {Result: dbverify.ResultPassed, VerifiedAt: at("2026-11-11T03:00:00Z"), Identity: fx.identity("b.example.com")},
		"c.example.com": {Result: dbverify.ResultPassed, VerifiedAt: at("2026-11-05T03:00:00Z"), Identity: fx.identity("c.example.com")},
	}}
	fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
		fx.clock.Advance(10 * time.Minute)
		return 1, nil
	})
	d := fx.drill()
	d.Budget = 25 * time.Minute
	ordered := OldestFirst(fx.routes(hosts...), prior)
	got := fx.run(context.Background(), d, ordered, nil)

	// Never verified (d, e, f) first, then c (oldest); 0, 10 and 20
	// minutes in a host starts, at 30 the budget is spent.
	var visited []string
	for h := range got {
		visited = append(visited, h)
	}
	slices.Sort(visited)
	if want := []string{"d.example.com", "e.example.com", "f.example.com"}; !slices.Equal(visited, want) {
		t.Fatalf("visited %v, want %v", visited, want)
	}
	rec := dbverify.Merge(prior, fxSelf, fx.clock.Now(), hosts, got)
	for _, h := range []string{"a.example.com", "b.example.com", "c.example.com"} {
		if v := rec.Hosts[h]; v != prior.Hosts[h] {
			t.Fatalf("%s lost its earlier verdict: %+v", h, v)
		}
	}

	// With no earlier verdict, an unreached host is not_reached.
	fx2 := newDrillFx(t, hosts...)
	fx2.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
		fx2.clock.Advance(10 * time.Minute)
		return 1, nil
	})
	d2 := fx2.drill()
	d2.Budget = 25 * time.Minute
	got = fx2.run(context.Background(), d2, fx2.routes(hosts...), nil)
	rec = dbverify.Merge(nil, fxSelf, fx2.clock.Now(), hosts, got)
	for _, h := range hosts[3:] {
		if v := rec.Hosts[h]; !v.Unverified() || v.Reason != dbverify.ReasonNotReached {
			t.Fatalf("%s past the budget: %+v, want not_reached", h, v)
		}
	}
}

// ctxStore fails any write made under a context that has already ended,
// which is how a publish through the run's own (expired) context would
// look in S3.
type ctxStore struct {
	release.Store
	mu   sync.Mutex
	puts []*dbverify.Record
}

func (s *ctxStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if strings.HasPrefix(key, "control/verify/") {
		var rec dbverify.Record
		if err := json.Unmarshal(body, &rec); err == nil {
			s.mu.Lock()
			s.puts = append(s.puts, &rec)
			s.mu.Unlock()
		}
	}
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *ctxStore) published() []*dbverify.Record {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.puts)
}

// TestVerifyHibernatingDeadlineStopsBlockedWork: the budget is a deadline,
// not only a start cut-off. A restore blocked in its download returns at
// the deadline, its scratch is removed and it gets no verdict, and what
// finished before it is published through the publisher's own context
// (P-10).
func TestVerifyHibernatingDeadlineStopsBlockedWork(t *testing.T) {
	fx := newDrillFx(t, "a.example.com", "b.example.com", "c.example.com", "d.example.com")
	store := &ctxStore{Store: fx.store}
	fx.store = store
	fx.stubVerify(func(ctx context.Context, prefix, dir string, _ uint64) (uint32, error) {
		if !strings.HasSuffix(prefix, "c.example.com") {
			return 1, nil
		}
		// A partial download, then a stall only the deadline ends.
		if err := os.WriteFile(filepath.Join(dir, "verify-c.example.com.db.tmp"), []byte("partial"), 0o600); err != nil {
			t.Error(err)
		}
		<-ctx.Done()
		return 0, fmt.Errorf("restore stopped: %w", ctx.Err())
	})
	d := fx.drill()
	d.Budget = 300 * time.Millisecond
	dataDir := t.TempDir()
	pub := newVerifyPublisher(context.Background(), store, fxSelf, nil,
		[]string{"a.example.com", "b.example.com", "c.example.com", "d.example.com"}, nil, dataDir, fx.clock.Now, t.Logf)

	start := time.Now()
	got := fx.run(context.Background(), d, fx.routes("a.example.com", "b.example.com", "c.example.com", "d.example.com"), pub.publish)
	if el := time.Since(start); el > 10*time.Second {
		t.Fatalf("the blocked restore held the run for %s", el)
	}
	// The abandoned host has no verdict, only its attempt (Fable P2-3).
	if v := got["c.example.com"]; v.Reason != dbverify.ReasonNotReached || v.AttemptedAt.IsZero() || v.TXID != 0 {
		t.Fatalf("the abandoned host: %+v, want not_reached with its attempt", v)
	}
	if _, ok := got["d.example.com"]; ok {
		t.Fatal("a host after the deadline was drilled")
	}
	fx.scratchEmpty()

	rec, err := dbverify.Load(context.Background(), store, fxSelf)
	if err != nil || rec == nil {
		t.Fatalf("nothing published after the deadline: %v", err)
	}
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if !rec.Hosts[h].OK() {
			t.Fatalf("%s finished before the deadline but published %+v", h, rec.Hosts[h])
		}
	}
	for _, h := range []string{"c.example.com", "d.example.com"} {
		if v := rec.Hosts[h]; v.Reason != dbverify.ReasonNotReached {
			t.Fatalf("%s: %+v, want not_reached", h, v)
		}
	}
}

// manualTicker replaces the publish ticker: the test decides when a tick
// arrives, and learns when the ticker was stopped.
type manualTicker struct {
	c       chan time.Time
	stopped atomic.Bool
}

func swapTicker(t *testing.T) *manualTicker {
	t.Helper()
	m := &manualTicker{c: make(chan time.Time)}
	swap(t, &publishTicker, func(d time.Duration) (<-chan time.Time, func()) {
		if d != 10*time.Minute {
			t.Errorf("ticker every %s, want the run's 10m", d)
		}
		return m.c, func() { m.stopped.Store(true) }
	})
	return m
}

// TestVerifyHibernatingPublishesPeriodically: publication follows the
// clock, not the hosts. One host finishes at minute 4, the next blocks in
// its download; the 10-minute tick still publishes the first, so a crash
// during the blocked host loses nothing finished. The final publish
// follows the end of the run, and after it the ticker is stopped and
// nothing publishes again.
func TestVerifyHibernatingPublishesPeriodically(t *testing.T) {
	hosts := []string{"a.example.com", "b.example.com"}
	fx := newDrillFx(t, hosts...)
	store := &ctxStore{Store: fx.store}
	fx.store = store
	ticker := swapTicker(t)
	blocked, release := make(chan struct{}), make(chan struct{})
	fx.stubVerify(func(ctx context.Context, prefix, _ string, _ uint64) (uint32, error) {
		if strings.HasSuffix(prefix, "a.example.com") {
			fx.clock.Advance(4 * time.Minute)
			return 1, nil
		}
		fx.clock.Advance(6 * time.Minute)
		close(blocked)
		<-release
		return 1, nil
	})
	d := fx.drill()
	d.PublishEvery = 10 * time.Minute
	pub := newVerifyPublisher(context.Background(), store, fxSelf, nil, hosts, nil, t.TempDir(), fx.clock.Now, t.Logf)
	published := make(chan map[string]dbverify.Verdict, 8)
	done := make(chan map[string]dbverify.Verdict)
	go func() {
		done <- fx.run(context.Background(), d, fx.routes(hosts...), func(r RunResults) bool {
			ok := pub.publish(r)
			published <- r.Verdicts
			return ok
		})
	}()

	<-blocked
	ticker.c <- fx.clock.Now() // the 10-minute mark, b still blocked
	got := <-published
	if _, ok := got["a.example.com"]; !ok || len(got) != 1 {
		t.Fatalf("the 10-minute publish held %v, want a.example.com alone", got)
	}
	// What a crash now would leave in the bucket.
	rec, err := dbverify.Load(context.Background(), store, fxSelf)
	if err != nil || rec == nil || !rec.Hosts["a.example.com"].OK() {
		t.Fatalf("after the 10-minute publish the bucket holds %+v, %v", rec, err)
	}
	if v := rec.Hosts["b.example.com"]; v.Reason != dbverify.ReasonNotReached {
		t.Fatalf("the blocked host published as %+v", v)
	}

	close(release)
	final := <-done
	if got := <-published; len(got) != 2 || len(final) != 2 {
		t.Fatalf("final publish held %d verdicts, the run returned %d; want 2 and 2", len(got), len(final))
	}
	if !ticker.stopped.Load() {
		t.Fatal("the ticker was not stopped")
	}
	select {
	case ticker.c <- fx.clock.Now():
		t.Fatal("a tick was taken after the run ended")
	case <-time.After(50 * time.Millisecond):
	}
	select {
	case r := <-published:
		t.Fatalf("published after the final publish: %v", r)
	default:
	}
	if n := len(store.published()); n != 2 {
		t.Fatalf("%d publishes, want the tick's and the final one", n)
	}
}

// A tick with nothing new finished since the last publish writes nothing.
func TestVerifyHibernatingTickWithNothingNewIsQuiet(t *testing.T) {
	fx := newDrillFx(t, "a.example.com")
	ticker := swapTicker(t)
	blocked, release := make(chan struct{}), make(chan struct{})
	fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
		close(blocked)
		<-release
		return 1, nil
	})
	// A tick's receipt says nothing about when its handling ends: wait for
	// publishTickDone, so no tick is still being handled when the host's
	// verdict lands (that tick would rightly publish it).
	handled := make(chan struct{})
	swap(t, &publishTickDone, func() { handled <- struct{}{} })
	d := fx.drill()
	d.PublishEvery = 10 * time.Minute
	var calls atomic.Int32
	done := make(chan struct{})
	go func() {
		fx.run(context.Background(), d, fx.routes("a.example.com"), func(RunResults) bool { calls.Add(1); return true })
		close(done)
	}()
	<-blocked
	for range 2 {
		ticker.c <- fx.clock.Now()
		<-handled
		if n := calls.Load(); n != 0 {
			t.Fatalf("%d publishes with nothing finished", n)
		}
	}
	close(release)
	<-done
	if n := calls.Load(); n != 1 {
		t.Fatalf("%d publishes, want the final one", n)
	}
}

// TestVerifyHibernatingStreakOncePerRun: every publish in a run merges into
// the record loaded at its start, so an unverified streak moves by one per
// run however many times the run publishes (P2-16).
func TestVerifyHibernatingStreakOncePerRun(t *testing.T) {
	hosts := []string{"moving.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com"}
	fx := newDrillFx(t, hosts...)
	fx.putRecord(fxAccount, "moving.example.com", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), func(r *provision.Record) {
		r.Move = &provision.MoveState{ID: "mv_x", To: "ie", State: "requested"}
	})
	store := &ctxStore{Store: fx.store}
	fx.store = store
	id := fx.identity("moving.example.com")
	prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: at("2026-11-11T03:00:00Z"), Hosts: map[string]dbverify.Verdict{
		"moving.example.com": {Result: dbverify.ResultUnverified, Reason: ReasonMoving, Identity: id, UnverifiedRuns: 2,
			FirstSeen: at("2026-11-01T03:00:00Z"), VerifiedAt: at("2026-11-11T03:00:00Z")},
	}}
	if err := dbverify.Publish(context.Background(), store, prior); err != nil {
		t.Fatal(err)
	}
	ticker := swapTicker(t)
	published := make(chan struct{}, 8)
	// Each drilled host ticks once while it runs, after the previous host's
	// verdict is in: four periodic publishes, then the final one.
	fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
		fx.clock.Advance(10 * time.Minute)
		ticker.c <- fx.clock.Now()
		<-published
		return 1, nil
	})
	d := fx.drill()
	d.PublishEvery = 10 * time.Minute
	pub := newVerifyPublisher(context.Background(), store, fxSelf, prior, hosts, nil, t.TempDir(), fx.clock.Now, t.Logf)
	// The unverified host first, so every publish of the run carries it.
	fx.run(context.Background(), d, fx.routes(hosts...), func(r RunResults) bool {
		ok := pub.publish(r)
		published <- struct{}{}
		return ok
	})

	puts := store.published()[1:] // the seeded prior is the first
	if len(puts) != 5 {
		t.Fatalf("%d publishes, want four periodic and a final one", len(puts))
	}
	for i, rec := range puts {
		if n := rec.Hosts["moving.example.com"].UnverifiedRuns; n != 3 {
			t.Fatalf("publish %d: the streak is %d, want 3", i, n)
		}
	}
}

// --- host selection on group boxes -------------------------------------------

// The run-level fixture: a registry of sleeping hosts, this box's self
// record, and a hibernateRun over the drill fixture.
type runFx struct {
	*drillFx
	dataDir string
	regPath string
	logs    *bytes.Buffer
}

func newRunFx(t *testing.T, hosts ...string) *runFx {
	t.Helper()
	fx := &runFx{drillFx: newDrillFx(t, hosts...), dataDir: t.TempDir(), logs: &bytes.Buffer{}}
	fx.regPath = filepath.Join(fx.dataDir, "registry.db")
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	// HA rows, so a group box's assignment decides them; a fixed box
	// drills them whatever HA says.
	for _, h := range hosts {
		if err := reg.Upsert(registry.Route{Host: h, DBPath: filepath.Join(fx.dataDir, h+".db"), Hibernate: true, HA: true, Account: fxAccount, App: fxApp}); err != nil {
			t.Fatal(err)
		}
	}
	reg.Close()
	return fx
}

func (fx *runFx) writeSelf(ref string, group bool) {
	fx.t.Helper()
	if err := boxself.Write(fx.dataDir, boxself.Self{Ref: ref, Group: group, At: fx.clock.Now()}); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *runFx) writeAssignment(at time.Time, hosts map[string]string, unknown ...string) {
	fx.t.Helper()
	if err := boxself.WriteAssignment(fx.dataDir, boxself.Assignment{At: at, Hosts: hosts, Unknown: unknown}); err != nil {
		fx.t.Fatal(err)
	}
}

func (fx *runFx) runner() hibernateRun {
	return hibernateRun{
		Cfg:          fx.cfg,
		OpenStore:    func(context.Context) (release.Store, error) { return fx.store, nil },
		Region:       fxRegion,
		DataDir:      fx.dataDir,
		RegPath:      fx.regPath,
		TmpDir:       fx.tmp,
		Now:          fx.clock.Now,
		Budget:       45 * time.Minute,
		PublishEvery: 10 * time.Minute,
		Logf:         func(f string, a ...any) { fmt.Fprintf(fx.logs, f+"\n", a...) },
	}
}

func (fx *runFx) published(ref string) *dbverify.Record {
	fx.t.Helper()
	rec, err := dbverify.Load(context.Background(), fx.store, ref)
	if err != nil {
		fx.t.Fatal(err)
	}
	return rec
}

func (fx *runFx) localCopy() (*dbverify.Record, error) {
	body, err := os.ReadFile(filepath.Join(fx.dataDir, "monitor", "verify.json"))
	if err != nil {
		return nil, err
	}
	var rec dbverify.Record
	if err := json.Unmarshal(body, &rec); err != nil {
		return nil, err
	}
	return &rec, nil
}

func sortedHosts(rec *dbverify.Record) []string {
	if rec == nil {
		return nil
	}
	var out []string
	for h := range rec.Hosts {
		out = append(out, h)
	}
	slices.Sort(out)
	return out
}

// TestVerifyHibernatingGroupAssignment (P-9, P2-9, F2-1, F2-6).
func TestVerifyHibernatingGroupAssignment(t *testing.T) {
	hosts := []string{"a.example.com", "b.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com"}
	assign := map[string]string{
		"a.example.com": "box-a", "b.example.com": "box-b", "c.example.com": "box-c",
		"d.example.com": "box-a", "e.example.com": "box-b", "f.example.com": "box-c",
	}

	t.Run("three boxes drill disjoint sets covering every host", func(t *testing.T) {
		store := release.NewDirStore(t.TempDir())
		drilled := map[string][]string{}
		for _, ref := range []string{"box-a", "box-b", "box-c"} {
			fx := newRunFx(t, hosts...)
			fx.store = store
			for _, h := range hosts {
				fx.putRecord(fxAccount, h, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), nil)
			}
			fx.writeSelf(ref, true)
			fx.writeAssignment(fx.clock.Now().Add(-time.Minute), assign)
			var mine []string
			fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
				mine = append(mine, filepath.Base(prefix))
				return 1, nil
			})
			if code := fx.runner().run(context.Background()); code != 0 {
				t.Fatalf("%s exited %d: %s", ref, code, fx.logs)
			}
			slices.Sort(mine)
			drilled[ref] = mine
			if got := sortedHosts(fx.published(ref)); !slices.Equal(got, mine) {
				t.Fatalf("%s's record names %v, it drilled %v", ref, got, mine)
			}
		}
		var all []string
		for ref, hs := range drilled {
			for _, h := range hs {
				if assign[h] != ref {
					t.Fatalf("%s drilled %s, assigned to %s", ref, h, assign[h])
				}
			}
			all = append(all, hs...)
		}
		slices.Sort(all)
		if !slices.Equal(all, hosts) {
			t.Fatalf("drilled together %v, want each of %v once", all, hosts)
		}
	})

	for name, write := range map[string]func(fx *runFx){
		"stale assignment":   func(fx *runFx) { fx.writeAssignment(fx.clock.Now().Add(-16*time.Minute), assign) },
		"missing assignment": func(*runFx) {},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newRunFx(t, hosts...)
			fx.writeSelf("box-a", true)
			write(fx)
			fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
				t.Errorf("drilled %s with no usable assignment", prefix)
				return 1, nil
			})
			if code := fx.runner().run(context.Background()); code != 0 {
				t.Fatalf("exited %d: %s", code, fx.logs)
			}
			rec := fx.published("box-a")
			if got := sortedHosts(rec); !slices.Equal(got, hosts) {
				t.Fatalf("record names %v, want every local host %v", got, hosts)
			}
			for h, v := range rec.Hosts {
				if !v.Unverified() || v.Reason != dbverify.ReasonNoAssignment {
					t.Fatalf("%s: %+v, want unverified/no_assignment", h, v)
				}
			}
			if !strings.Contains(fx.logs.String(), boxself.AssignmentPath(fx.dataDir)) {
				t.Fatalf("the log does not name the assignment file:\n%s", fx.logs)
			}
		})
	}

	t.Run("unknown and unlisted hosts", func(t *testing.T) {
		fx := newRunFx(t, hosts...)
		fx.writeSelf("box-a", true)
		fx.writeAssignment(fx.clock.Now(), map[string]string{"a.example.com": "box-a", "b.example.com": "box-b"},
			"c.example.com", "d.example.com")
		if code := fx.runner().run(context.Background()); code != 0 {
			t.Fatalf("exited %d: %s", code, fx.logs)
		}
		rec := fx.published("box-a")
		want := []string{"a.example.com", "c.example.com", "d.example.com", "e.example.com", "f.example.com"}
		if got := sortedHosts(rec); !slices.Equal(got, want) {
			t.Fatalf("record names %v, want %v (b is box-b's)", got, want)
		}
		if !rec.Hosts["a.example.com"].OK() {
			t.Fatalf("a: %+v", rec.Hosts["a.example.com"])
		}
		for _, h := range want[1:] {
			if v := rec.Hosts[h]; v.Reason != dbverify.ReasonNoAssignment {
				t.Fatalf("%s: %+v, want no_assignment", h, v)
			}
		}
	})

	t.Run("rewriting the assignment mid-run changes nothing", func(t *testing.T) {
		fx := newRunFx(t, hosts...)
		fx.writeSelf("box-a", true)
		fx.writeAssignment(fx.clock.Now(), assign)
		var mine []string
		fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
			mine = append(mine, filepath.Base(prefix))
			everything := map[string]string{}
			for _, h := range hosts {
				everything[h] = "box-b"
			}
			fx.writeAssignment(fx.clock.Now(), everything)
			return 1, nil
		})
		if code := fx.runner().run(context.Background()); code != 0 {
			t.Fatalf("exited %d: %s", code, fx.logs)
		}
		slices.Sort(mine)
		if want := []string{"a.example.com", "d.example.com"}; !slices.Equal(mine, want) {
			t.Fatalf("drilled %v, want the run-start assignment's %v", mine, want)
		}
		if got := sortedHosts(fx.published("box-a")); !slices.Equal(got, mine) {
			t.Fatalf("record names %v", got)
		}
	})
}

// A fixed box drills every local sleeping host, whatever an assignment file
// says.
func TestRunHibernateVerifyFixedBoxDrillsEveryHost(t *testing.T) {
	fx := newRunFx(t, "a.example.com", "b.example.com")
	fx.writeSelf(fxSelf, false)
	fx.writeAssignment(fx.clock.Now(), map[string]string{"a.example.com": "box-b", "b.example.com": "box-b"})
	if code := fx.runner().run(context.Background()); code != 0 {
		t.Fatalf("exited %d: %s", code, fx.logs)
	}
	rec := fx.published(fxSelf)
	for _, h := range []string{"a.example.com", "b.example.com"} {
		if !rec.Hosts[h].OK() {
			t.Fatalf("%s: %+v", h, rec.Hosts[h])
		}
	}
}

// --- the run -------------------------------------------------------------------

// TestRunHibernateVerifyRefusesWithoutSelfRef: a box whose agent has not
// written (or stopped rewriting) its self record publishes nothing rather
// than publish under a name that is not its own.
func TestRunHibernateVerifyRefusesWithoutSelfRef(t *testing.T) {
	for name, setup := range map[string]func(fx *runFx){
		"no self.json": func(*runFx) {},
		"stale self.json": func(fx *runFx) {
			if err := boxself.Write(fx.dataDir, boxself.Self{Ref: fxSelf, At: fx.clock.Now().Add(-16 * time.Minute)}); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			fx := newRunFx(t, "a.example.com")
			setup(fx)
			restored := false
			fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
				restored = true
				return 1, nil
			})
			if code := fx.runner().run(context.Background()); code == 0 {
				t.Fatal("exited 0 with no fresh self record")
			}
			if restored {
				t.Fatal("drilled with no self record")
			}
			keys, err := fx.store.List(context.Background(), "control/")
			if err != nil {
				t.Fatal(err)
			}
			if len(keys) != 0 {
				t.Fatalf("published %v", keys)
			}
			if !strings.Contains(fx.logs.String(), boxself.SelfPath(fx.dataDir)) {
				t.Fatalf("the log does not name %s:\n%s", boxself.SelfPath(fx.dataDir), fx.logs)
			}
			if _, err := fx.localCopy(); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a local copy was written: %v", err)
			}
		})
	}
}

// TestRunHibernateVerifyWritesLocalAlertCopy: the local copy is the record
// as published, for the agent's alert loop.
func TestRunHibernateVerifyWritesLocalAlertCopy(t *testing.T) {
	fx := newRunFx(t, "a.example.com", "b.example.com")
	fx.writeSelf(fxSelf, false)
	if code := fx.runner().run(context.Background()); code != 0 {
		t.Fatalf("exited %d: %s", code, fx.logs)
	}
	local, err := fx.localCopy()
	if err != nil {
		t.Fatal(err)
	}
	pub := fx.published(fxSelf)
	lb, _ := json.Marshal(local)
	pb, _ := json.Marshal(pub)
	if !bytes.Equal(lb, pb) {
		t.Fatalf("local copy\n%s\ndiffers from the published record\n%s", lb, pb)
	}
	st, err := os.Stat(filepath.Join(fx.dataDir, "monitor", "verify.json"))
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o644 {
		t.Fatalf("local copy mode %v, want 0644", st.Mode().Perm())
	}
	ents, _ := os.ReadDir(filepath.Join(fx.dataDir, "monitor"))
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".tmp") {
			t.Fatalf("scratch %s left in monitor/", e.Name())
		}
	}
	fx.scratchEmpty()
}

// A damaged replica fails the run; an unverified one does not.
func TestRunHibernateVerifyExitCarriesFailuresOnly(t *testing.T) {
	fx := newRunFx(t, "a.example.com", "b.example.com")
	fx.writeSelf(fxSelf, false)
	fx.deleteRecord(fxAccount, "b.example.com")
	if code := fx.runner().run(context.Background()); code != 0 {
		t.Fatalf("an unverified host failed the run: %d", code)
	}
	fx.stubVerify(func(context.Context, string, string, uint64) (uint32, error) {
		return 0, fmt.Errorf("%w: integrity_check: page 4 corrupt", lease.ErrCheckFailed)
	})
	if code := fx.runner().run(context.Background()); code == 0 {
		t.Fatal("a damaged replica exited 0")
	}
}

// TestRunHibernateVerifyEmptyFleetClearsPrior (P-13).
func TestRunHibernateVerifyEmptyFleetClearsPrior(t *testing.T) {
	t.Run("with a prior record", func(t *testing.T) {
		fx := newRunFx(t)
		fx.writeSelf(fxSelf, false)
		prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: at("2026-11-11T03:00:00Z"), Hosts: map[string]dbverify.Verdict{
			"gone.example.com": {Result: dbverify.ResultFailed, Reason: ReasonRestoreError},
		}}
		if err := dbverify.Publish(context.Background(), fx.store, prior); err != nil {
			t.Fatal(err)
		}
		if code := fx.runner().run(context.Background()); code != 0 {
			t.Fatalf("exited %d: %s", code, fx.logs)
		}
		rec := fx.published(fxSelf)
		if rec == nil || len(rec.Hosts) != 0 || !rec.CheckedAt.Equal(fx.clock.Now()) {
			t.Fatalf("published %+v, want an empty record checked now", rec)
		}
		local, err := fx.localCopy()
		if err != nil || len(local.Hosts) != 0 {
			t.Fatalf("local copy %+v, %v; want an empty record", local, err)
		}
	})
	t.Run("with none", func(t *testing.T) {
		fx := newRunFx(t)
		fx.writeSelf(fxSelf, false)
		if code := fx.runner().run(context.Background()); code != 0 {
			t.Fatalf("exited %d: %s", code, fx.logs)
		}
		if rec := fx.published(fxSelf); rec != nil {
			t.Fatalf("published %+v with nothing to clear", rec)
		}
		if _, err := fx.localCopy(); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("a local copy was written: %v", err)
		}
	})
	t.Run("every host assigned elsewhere", func(t *testing.T) {
		fx := newRunFx(t, "a.example.com")
		fx.writeSelf(fxSelf, true)
		fx.writeAssignment(fx.clock.Now(), map[string]string{"a.example.com": "box-b"})
		prior := &dbverify.Record{V: 2, Box: fxSelf, Hosts: map[string]dbverify.Verdict{
			"a.example.com": {Result: dbverify.ResultPassed},
		}}
		if err := dbverify.Publish(context.Background(), fx.store, prior); err != nil {
			t.Fatal(err)
		}
		if code := fx.runner().run(context.Background()); code != 0 {
			t.Fatalf("exited %d: %s", code, fx.logs)
		}
		if rec := fx.published(fxSelf); rec == nil || len(rec.Hosts) != 0 {
			t.Fatalf("published %+v, want an empty record", rec)
		}
	})
}

// Review focus 1: a host that moved off this box leaves its record on the
// next run, and a host mid-move gets no pass or failure.
func TestRunHibernateVerifyDropsAMovedHost(t *testing.T) {
	fx := newRunFx(t, "stays.example.com", "moving.example.com")
	fx.writeSelf(fxSelf, false)
	fx.putRecord(fxAccount, "moving.example.com", time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), func(r *provision.Record) {
		r.Move = &provision.MoveState{ID: "mv_x", To: "ie", State: "requested"}
	})
	prior := &dbverify.Record{V: 2, Box: fxSelf, Hosts: map[string]dbverify.Verdict{
		"left.example.com": {Result: dbverify.ResultPassed, VerifiedAt: at("2026-11-10T03:00:00Z")},
	}}
	if err := dbverify.Publish(context.Background(), fx.store, prior); err != nil {
		t.Fatal(err)
	}
	if code := fx.runner().run(context.Background()); code != 0 {
		t.Fatalf("exited %d: %s", code, fx.logs)
	}
	rec := fx.published(fxSelf)
	if want := []string{"moving.example.com", "stays.example.com"}; !slices.Equal(sortedHosts(rec), want) {
		t.Fatalf("record names %v, want %v", sortedHosts(rec), want)
	}
	if v := rec.Hosts["moving.example.com"]; !v.Unverified() || v.Reason != ReasonMoving {
		t.Fatalf("mid-move host: %+v", v)
	}
}

// TestDrillRefusesRoot: a root run stops before it reads a monitor file
// (self.json names the record it would replace, and the carlos user
// writes it) or touches the deployment store or the registry (ls284).
// Even a fully armed box with a fresh self record and an assignment is
// refused, and nothing is published.
func TestDrillRefusesRoot(t *testing.T) {
	fx := newRunFx(t, "a.example.com")
	fx.writeSelf(fxSelf, true)
	fx.writeAssignment(fx.clock.Now(), map[string]string{"a.example.com": fxSelf})
	var reads, stores int
	swap(t, &readBoxSelf, func(dir string, now time.Time, maxAge time.Duration) (boxself.Self, error) {
		reads++
		return boxself.ReadFresh(dir, now, maxAge)
	})
	swap(t, &readDrillAssignment, func(dir string) (boxself.Assignment, error) {
		reads++
		return boxself.ReadAssignment(dir)
	})
	r := fx.runner()
	r.Root = true
	r.OpenStore = func(context.Context) (release.Store, error) {
		stores++
		return fx.store, nil
	}
	r.RegPath = filepath.Join(t.TempDir(), "never", "registry.db")
	if code := r.run(context.Background()); code == 0 {
		t.Fatal("a root run exited 0")
	}
	if reads != 0 || stores != 0 {
		t.Fatalf("a root run read %d monitor files and opened the store %d times; want none", reads, stores)
	}
	if !strings.Contains(fx.logs.String(), "refusing to run as root") || strings.Count(strings.TrimSpace(fx.logs.String()), "\n") != 0 {
		t.Fatalf("log %q, want the one refusal line", fx.logs.String())
	}
	if _, err := os.Stat(filepath.Dir(r.RegPath)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the registry was opened: %v", err)
	}
	if rec := fx.published(fxSelf); rec != nil {
		t.Fatalf("a root run published %+v", rec)
	}

	// The same run as the carlos user goes through both readers and the store.
	r.Root, r.RegPath = false, fx.regPath
	r.run(context.Background())
	if reads != 2 || stores != 1 {
		t.Fatalf("a non-root run read %d monitor files and opened the store %d times; want 2 and 1", reads, stores)
	}
}

// --- the plain outcome (plain-backup slice 1, Task 1) -------------------------

// TestPlainOffPublishedAndCounted (ops half): a slice-1 host (hibernating,
// not HA, not a sidecar) that passes, with daily copies switched off, carries
// the plain outcome "off" stamped at its verdict, through the real
// publisher into a DirStore-backed record and back. The drill prints the
// approved line under the host's result. An HA host and a host the drill
// owns that does not hibernate (a resident rootfs row) are outside slice
// 1 and get no plain outcome; nor does a host that did not pass. The console half,
// in internal/console, builds /fleet/backups from such a record.
func TestPlainOffPublishedAndCounted(t *testing.T) {
	const ha, solo, resident, broken = "ha.example.com", "solo.example.com", "resident.example.com", "broken.example.com"
	fx := newRunFx(t, ha)
	for _, h := range []string{solo, resident, broken} {
		fx.putRecord(fxAccount, h, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), nil)
	}
	reg, err := registry.Open(fx.regPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range []registry.Route{
		{Host: solo, DBPath: filepath.Join(fx.dataDir, solo+".db"), Hibernate: true, Account: fxAccount, App: fxApp},
		{Host: broken, DBPath: filepath.Join(fx.dataDir, broken+".db"), Hibernate: true, Account: fxAccount, App: fxApp},
		{Host: resident, DBPath: filepath.Join(fx.dataDir, resident+".db"), Kind: "instance", Runtime: registry.RuntimeRootfsV1, Account: fxAccount, App: fxApp},
	} {
		if err := reg.Upsert(r); err != nil {
			t.Fatal(err)
		}
	}
	reg.Close()
	fx.writeSelf(fxSelf, false)
	fx.stubVerify(func(_ context.Context, prefix, _ string, _ uint64) (uint32, error) {
		if strings.Contains(prefix, broken) {
			return 0, fmt.Errorf("%w: integrity_check: page 4 corrupt", lease.ErrCheckFailed)
		}
		return 1, nil
	})

	var code int
	out := captureStdout(t, func() { code = fx.runner().run(context.Background()) })
	if code == 0 {
		t.Fatalf("a damaged replica exited 0: %s\n%s", fx.logs, out)
	}
	rec := fx.published(fxSelf)
	for _, h := range []string{solo} {
		v := rec.Hosts[h]
		if !v.OK() {
			t.Fatalf("%s: %+v, want a pass", h, v)
		}
		want := dbverify.PlainOutcome{LastAttempt: "off", LastAttemptAt: v.VerifiedAt, Prefix: v.Prefix, BracketOpenedAt: v.BracketOpenedAt}
		if v.Prefix == "" || v.BracketOpenedAt.IsZero() {
			t.Fatalf("%s: the verdict has no prefix or bracket: %+v", h, v)
		}
		if v.Plain == nil || *v.Plain != want {
			t.Fatalf("%s: plain %+v, want %+v", h, v.Plain, want)
		}
		if !strings.Contains(out, "UNKNOWN    "+h+" ") || !strings.Contains(out, "           plain: not copied: off\n") {
			t.Fatalf("output lacks %s's pass and its plain line:\n%s", h, out)
		}
	}
	for _, h := range []string{ha, resident} {
		if v := rec.Hosts[h]; !v.OK() || v.Plain != nil {
			t.Fatalf("%s, outside slice 1: %+v (plain %+v), want a pass with no plain outcome", h, v, v.Plain)
		}
	}
	if v := rec.Hosts[broken]; v.Result != dbverify.ResultFailed || v.Plain != nil {
		t.Fatalf("%s, failed: %+v (plain %+v), want no plain outcome", broken, v, v.Plain)
	}
	if n := strings.Count(out, "plain: not copied: off"); n != 1 {
		t.Fatalf("%d plain lines, want 1 (the one slice-1 pass):\n%s", n, out)
	}
	local, err := fx.localCopy()
	if err != nil {
		t.Fatal(err)
	}
	if p := local.Hosts[solo].Plain; p == nil || p.LastAttempt != "off" {
		t.Fatalf("the local copy's plain outcome for %s: %+v", solo, p)
	}
}

// TestPlainSlice1Route: slice 1 covers a hibernating route that is
// neither HA nor a sidecar (spec §2); with the switch off, every such
// host reads off.
func TestPlainSlice1Route(t *testing.T) {
	for _, c := range []struct {
		rt   HibernatingRoute
		want bool
	}{
		{HibernatingRoute{Hibernate: true}, true},
		{HibernatingRoute{Hibernate: true, HA: true}, false},
		{HibernatingRoute{Hibernate: true, Sidecar: true}, false},
		{HibernatingRoute{}, false},
	} {
		if got := plainSlice1(c.rt); got != c.want {
			t.Errorf("plainSlice1(%+v) = %v, want %v", c.rt, got, c.want)
		}
	}
}

// TestPrintVerdictPlainLine: the approved plain line under a host's
// result, one per outcome, and none when the verdict carries no outcome.
func TestPrintVerdictPlainLine(t *testing.T) {
	const key = "plain/r7/hosts/a.example.com/1/0/79798787.sqlite3"
	pass := dbverify.Verdict{Result: dbverify.ResultPassed, TXID: 3, Freshness: dbverify.FreshnessUnknown}
	for _, c := range []struct {
		plain *dbverify.PlainOutcome
		want  string
	}{
		{nil, ""},
		{&dbverify.PlainOutcome{LastAttempt: "off"}, "           plain: not copied: off\n"},
		{&dbverify.PlainOutcome{LastAttempt: "bucket_unverified"}, "           plain: not copied: bucket_unverified\n"},
		{&dbverify.PlainOutcome{LastAttempt: "ok", LastOKKey: key}, "           plain: copied " + key + "\n"},
		{&dbverify.PlainOutcome{LastAttempt: "exists", LastOKKey: key}, "           plain: already copied today (" + key + ")\n"},
	} {
		v := pass
		v.Plain = c.plain
		out := captureStdout(t, func() { printVerdict("a.example.com", v) })
		head := "UNKNOWN    a.example.com (restored clean, freshness unknown, txid 3)\n"
		if out != head+c.want {
			t.Errorf("plain %+v printed\n%q\nwant\n%q", c.plain, out, head+c.want)
		}
	}
}

// plainCapVerdicts is a run's verdicts for n passing slice-1 hosts, each
// with a plain outcome, and one more host whose detail is pad bytes long:
// what the record's size is tuned with.
func plainCapVerdicts(n, pad int, now time.Time) (map[string]dbverify.Verdict, []string) {
	out := map[string]dbverify.Verdict{}
	var fleet []string
	for i := 0; i < n; i++ {
		h := fmt.Sprintf("h%03d.example.com", i)
		out[h] = dbverify.Verdict{Result: dbverify.ResultPassed, Identity: dbverify.Identity{Account: fxAccount, App: fxApp, Host: h, Incarnation: "1"},
			VerifiedAt: now, Plain: &dbverify.PlainOutcome{LastAttempt: "off", LastAttemptAt: now}}
		fleet = append(fleet, h)
	}
	const big = "big.example.com"
	out[big] = dbverify.Verdict{Result: dbverify.ResultFailed, Reason: ReasonRestoreError, Detail: strings.Repeat("x", pad),
		Identity: dbverify.Identity{Account: fxAccount, App: fxApp, Host: big, Incarnation: "1"}, VerifiedAt: now}
	return out, append(fleet, big)
}

// plainCapPad is the detail length that leaves the merged record, without
// its plain outcomes, 16 bytes under limit; with them it is over.
func plainCapPad(t *testing.T, n, limit int, now time.Time) int {
	t.Helper()
	vs, fleet := plainCapVerdicts(n, 0, now)
	rec := dbverify.MergeLeftOut(nil, fxSelf, now, fleet, vs, nil)
	b, err := json.Marshal(rec.WithoutPlain())
	if err != nil {
		t.Fatal(err)
	}
	with, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	if len(with)-len(b) < 64 {
		t.Fatalf("sanity: the plain outcomes add %d bytes", len(with)-len(b))
	}
	return limit - 16 - len(b)
}

// TestVerifyPublisherDropsPlainAtTheLocalCap (astra R1 P2c): a record that
// fits the local copy's 1 MiB cap only without its plain outcomes is
// still written locally, with every verdict the alerts read and no plain
// outcome; the bucket, whose limit is the console reader's 4 MiB, keeps
// them.
func TestVerifyPublisherDropsPlainAtTheLocalCap(t *testing.T) {
	fx := newRunFx(t)
	now := fx.clock.Now().UTC()
	pad := plainCapPad(t, 40, dbverify.LocalMax, now)
	vs, fleet := plainCapVerdicts(40, pad, now)
	pub := newVerifyPublisher(context.Background(), fx.store, fxSelf, nil, fleet, nil, fx.dataDir, fx.clock.Now, t.Logf)
	if !pub.publish(RunResults{Verdicts: vs}) {
		t.Fatal("not published")
	}
	local, err := fx.localCopy()
	if err != nil {
		t.Fatalf("no local copy at the cap: %v", err)
	}
	if len(local.Hosts) != len(fleet) {
		t.Fatalf("local copy has %d hosts, want %d", len(local.Hosts), len(fleet))
	}
	for h, v := range local.Hosts {
		if v.Plain != nil {
			t.Fatalf("%s kept its plain outcome in the local copy", h)
		}
		if v.Result != vs[h].Result || v.Identity != vs[h].Identity {
			t.Fatalf("%s: local %+v, want the run's verdict", h, v)
		}
	}
	if v := local.Hosts["big.example.com"]; v.Result != dbverify.ResultFailed || len(v.Detail) != pad {
		t.Fatalf("the failure the alerts read: %+v", v)
	}
	pubRec := fx.published(fxSelf)
	if p := pubRec.Hosts["h000.example.com"].Plain; p == nil || p.LastAttempt != "off" {
		t.Fatalf("the bucket's record lost its plain outcomes under its own limit: %+v", p)
	}
}

// TestVerifyPublisherDropsPlainAtTheRecordMax (astra R1 P2c): a record
// that fits the console reader's 4 MiB limit only without its plain
// outcomes is published without them, so the console still reads every
// verdict; the body is within dbverify.RecordMax.
func TestVerifyPublisherDropsPlainAtTheRecordMax(t *testing.T) {
	fx := newRunFx(t)
	now := fx.clock.Now().UTC()
	pad := plainCapPad(t, 40, dbverify.RecordMax, now)
	vs, fleet := plainCapVerdicts(40, pad, now)
	pub := newVerifyPublisher(context.Background(), fx.store, fxSelf, nil, fleet, nil, fx.dataDir, fx.clock.Now, t.Logf)
	if !pub.publish(RunResults{Verdicts: vs}) {
		t.Fatal("not published")
	}
	body, _, err := fx.store.Get(context.Background(), dbverify.KeyFor(fxSelf))
	if err != nil {
		t.Fatal(err)
	}
	if len(body) > dbverify.RecordMax {
		t.Fatalf("published %d bytes, over %d", len(body), dbverify.RecordMax)
	}
	rec := fx.published(fxSelf)
	if len(rec.Hosts) != len(fleet) {
		t.Fatalf("published %d hosts, want %d", len(rec.Hosts), len(fleet))
	}
	for h, v := range rec.Hosts {
		if v.Plain != nil {
			t.Fatalf("%s kept its plain outcome over the limit", h)
		}
	}
}

// TestVerifyPublisherFitsAfterRemoval (astra R2 P2.2): the publisher
// leaves fitting to PublishOver, after the removals. A run whose record
// is over the console reader's limit only because of a host a landing
// move removed since keeps every plain outcome in the bucket: the
// removal brings it under, so nothing is stripped needlessly.
func TestVerifyPublisherFitsAfterRemoval(t *testing.T) {
	fx := newRunFx(t)
	now := fx.clock.Now().UTC()
	pad := plainCapPad(t, 40, dbverify.RecordMax, now)
	vs, fleet := plainCapVerdicts(40, pad, now)
	const big = "big.example.com"
	prior := &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: now.Add(-24 * time.Hour),
		Hosts: map[string]dbverify.Verdict{big: vs[big]}}
	// The bucket's record no longer has big: a move landed and removed it.
	if err := dbverify.Publish(context.Background(), fx.store, &dbverify.Record{V: 2, Box: fxSelf, CheckedAt: prior.CheckedAt,
		Hosts: map[string]dbverify.Verdict{}}); err != nil {
		t.Fatal(err)
	}
	pub := newVerifyPublisher(context.Background(), fx.store, fxSelf, prior, fleet, nil, fx.dataDir, fx.clock.Now, t.Logf)
	if !pub.publish(RunResults{Verdicts: vs}) {
		t.Fatal("not published")
	}
	rec := fx.published(fxSelf)
	if _, ok := rec.Hosts[big]; ok {
		t.Fatalf("%s, removed, was published again", big)
	}
	if len(rec.Hosts) != len(fleet)-1 {
		t.Fatalf("published %d hosts, want %d", len(rec.Hosts), len(fleet)-1)
	}
	for h, v := range rec.Hosts {
		if v.Plain == nil {
			t.Fatalf("%s lost its plain outcome though the record fits after the removal", h)
		}
	}
}

func TestHibernateVerifySeparatesFreshnessFromRestore(t *testing.T) {
	const held, other = "held.example.com", "other.example.com"
	fx := newRunFx(t, held, other)
	fx.writeSelf(fxSelf, false)
	fx.holdLease(held)
	for _, fresh := range []freshness{freshnessUnknown, freshnessNotBehind, freshnessStale} {
		t.Run(fresh.String(), func(t *testing.T) {
			swap(t, &localFreshness, func(path string, _ uint32, _ error) (freshness, string) {
				if path != filepath.Join(fx.dataDir, held+".db") {
					t.Errorf("unexpected source read: %s", path)
				}
				return fresh, ""
			})
			var code int
			out := captureStdout(t, func() { code = fx.runner().run(context.Background()) })
			if (code != 0) != (fresh == freshnessStale) {
				t.Fatalf("exit %d: %s", code, out)
			}
			local, err := fx.localCopy()
			if err != nil {
				t.Fatal(err)
			}
			for _, rec := range []*dbverify.Record{local, fx.published(fxSelf)} {
				if v := rec.Hosts[other]; !v.OK() || v.Freshness != dbverify.FreshnessUnknown || v.UnverifiedRuns != 0 {
					t.Errorf("unknown changed the restore or alert result: %+v", v)
				}
				if v := rec.Hosts[held]; (v.Result == dbverify.ResultFailed) != (fresh == freshnessStale) {
					t.Errorf("unexpected held verdict: %+v", v)
				}
			}
			want := map[freshness]string{
				freshnessUnknown:   "0 matched, 0 differed, 0 not behind by counter, 2 restored with unknown freshness",
				freshnessNotBehind: "0 matched, 0 differed, 1 not behind by counter, 1 restored with unknown freshness",
				freshnessStale:     "0 matched, 0 differed, 0 not behind by counter, 1 restored with unknown freshness",
			}
			if !strings.Contains(out, want[fresh]) || !strings.Contains(out, "UNKNOWN    "+other) {
				t.Errorf("missing unknown row or count: %s", out)
			}
			if strings.Contains(out, "BEHIND     "+held) != (fresh == freshnessStale) || strings.Contains(out, "ok         "+other) || strings.Contains(out, "NOT BEHIND "+held) != (fresh == freshnessNotBehind) {
				t.Errorf("incorrect freshness in journal: %s", out)
			}
		})
	}
}
