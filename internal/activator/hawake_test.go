package activator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/layout/pubclass"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/lease/locktest"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// haFix is one HA backend's test state: the lock fixture behind lease,
// the deployment store's records the Record seam reads, and the counters
// the witnesses assert on.
type haFix struct {
	fx       *locktest.LockFixture
	ctl      *fakeControl
	mu       sync.Mutex
	records  map[string]provision.Record // host -> the record in the deployment store
	gets     int
	failRead bool
	restores int
	lifetime string // the HA record's lifetime (L1)
	// applied counts, by key, the writes that changed an object (a refused
	// conditional write is logged by the fixture but changes nothing).
	applied map[string]int
	before  map[string][]byte
}

var haFixtures sync.Map // *ExecBackend -> *haFix

func haFixOf(b *ExecBackend) *haFix {
	f, ok := haFixtures.Load(b)
	if !ok {
		panic("not an HA test backend")
	}
	return f.(*haFix)
}

func haRecord(host string, ha bool) provision.Record {
	return provision.Record{Schema: 1, Host: host, App: "shop", Account: domains.Sqid(2), Channel: "stable",
		CreatedAt: time.Date(2026, 10, 26, 9, 0, 0, 0, time.UTC), HA: ha}
}

// haBackendEmptyIndex is a production-shaped ExecBackend for a provisioned
// instance on the nested layout: the real lease against the lock fixture
// (this box is Self{a, i-a}, an obligation store set), NestedOK nil with a
// control channel, StartupSwept true, a files store and an escrow key
// (EscrowKeys), a registry holding the route, the restoreReplica seam
// counting calls, and a record in the deployment store saying the host is
// HA. Its lifetime index is empty.
func haBackendEmptyIndex(t *testing.T, host string) (*ExecBackend, registry.Route) {
	t.Helper()
	fx := locktest.NewLockFixture(t)
	// The lease process globals this fixture sets (the box, the
	// obligation store) go back as they were after the test (final review
	// F5).
	t.Cleanup(lease.ProcessStateForTest())
	// Restart, not SetObligationDir (which merges): a prior fixture's
	// pending obligation names another store and must not carry over.
	if err := lease.RestartObligationsForTest(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	lease.SetSelf(hafresh.Self{Ref: "a", IID: "i-a", Account: "111122223333", Region: "eu-west-1"})
	root := t.TempDir()
	b := testExecBackend(t)
	b.Cfg.Bucket = fx.Bucket
	b.DataDir = filepath.Join(root, "data")
	b.RunDirOverride = filepath.Join(root, "run")
	ctl := &fakeControl{}
	b.Control = ctl
	b.StartupSwept = func() bool { return true }
	b.FilesStore = release.NewDirStore(t.TempDir())
	b.EscrowKeys = testEscrowKeys(t)
	b.Lifetimes = &provision.LifetimeIndex{}
	if err := os.MkdirAll(b.DataDir, 0o755); err != nil {
		t.Fatal(err)
	}
	rt := nestedRoute(b, host)
	rt.Provisioned, rt.App, rt.Account, rt.Status = true, "shop", domains.Sqid(2), "ready"
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := reg.Upsert(rt); err != nil {
		t.Fatal(err)
	}
	b.Registry = reg
	rec := haRecord(host, true)
	e, err := provision.LifetimeEntryOf(rec)
	if err != nil {
		t.Fatal(err)
	}
	h := &haFix{fx: fx, ctl: ctl, records: map[string]provision.Record{host: rec}, lifetime: e.ID,
		applied: map[string]int{}, before: map[string][]byte{}}
	body := func(key string) []byte {
		prefix, _ := strings.CutSuffix(key, "/lock.json")
		return fx.LockBody(prefix)
	}
	fx.BeforeWrite(func(_, key string) {
		b := body(key)
		h.mu.Lock()
		h.before[key] = b
		h.mu.Unlock()
	})
	fx.AfterWrite(func(_, key string) {
		after := body(key)
		h.mu.Lock()
		if string(after) != string(h.before[key]) {
			h.applied[key]++
		}
		h.mu.Unlock()
	})
	b.Cfg.Record = func(_ context.Context, rt registry.Route) (RecordFacts, error) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.gets++
		if h.failRead {
			return RecordFacts{}, errors.New("deployment store unavailable")
		}
		rec, ok := h.records[rt.Host]
		if !ok {
			return RecordFacts{}, os.ErrNotExist
		}
		return RecordFactsOf(rec)
	}
	restore := func(_ context.Context, dbPath, _, _, _ string) (bool, error) {
		h.mu.Lock()
		h.restores++
		h.mu.Unlock()
		if err := os.MkdirAll(filepath.Dir(dbPath), 0o700); err != nil {
			return false, err
		}
		return true, writeMinimalSQLite(dbPath)
	}
	setKnob(t, &restoreReplica, restore)
	// restoreHA's root restore (no second head.json read) counts the same.
	setKnob(t, &restoreRootReplica, func(ctx context.Context, dbPath, bucket, prefix, region string, clear func() error) (bool, error) {
		if err := clear(); err != nil {
			return false, err
		}
		return restore(ctx, dbPath, bucket, prefix, region)
	})
	haFixtures.Store(b, h)
	t.Cleanup(func() { haFixtures.Delete(b) })
	return b, rt
}

// haBackend is haBackendEmptyIndex with the record in the index too.
func haBackend(t *testing.T, host string) (*ExecBackend, registry.Route) {
	t.Helper()
	b, rt := haBackendEmptyIndex(t, host)
	b.Lifetimes.Merge(map[string]provision.Record{host: haFixOf(b).records[host]})
	return b, rt
}

// haBackendIndexed is haBackendEmptyIndex whose index holds a non-HA
// record of host (a stale negative entry).
func haBackendIndexed(t *testing.T, host string) (*ExecBackend, registry.Route) {
	t.Helper()
	b, rt := haBackendEmptyIndex(t, host)
	b.Lifetimes.Merge(map[string]provision.Record{host: haRecord(host, false)})
	return b, rt
}

func recordGets(b *ExecBackend) int {
	h := haFixOf(b)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.gets
}

func restoreCalls(b *ExecBackend) int {
	h := haFixOf(b)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.restores
}

func failRecordReads(b *ExecBackend) {
	h := haFixOf(b)
	h.mu.Lock()
	h.failRead = true
	h.mu.Unlock()
}

func lockKeyOf(b *ExecBackend, rt registry.Route) string {
	return b.Cfg.hibernatePrefix(rt.Host) + "/lock.json"
}

// lockRequests counts every request about rt's lock: its reads and writes,
// and the prefix listing a first wake makes.
func lockRequests(t *testing.T, b *ExecBackend, rt registry.Route) int {
	t.Helper()
	n := 0
	for _, r := range haFixOf(b).fx.Requests() {
		if strings.HasSuffix(r, " "+lockKeyOf(b, rt)) || strings.HasPrefix(r, "LIST "+b.Cfg.hibernatePrefix(rt.Host)) {
			n++
		}
	}
	return n
}

// lockWrites counts the writes that changed rt's lock (a conditional
// create refused because a lock is there writes nothing).
func lockWrites(t *testing.T, b *ExecBackend, rt registry.Route) int {
	t.Helper()
	h := haFixOf(b)
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.applied[lockKeyOf(b, rt)]
}

func lockIsHA(t *testing.T, b *ExecBackend, rt registry.Route) bool {
	t.Helper()
	body := haFixOf(b).fx.LockBody(b.Cfg.hibernatePrefix(rt.Host))
	if body == nil {
		return false
	}
	v, err := hafresh.DecodeLock(body, "x")
	return err == nil && v.HAOn()
}

func putLockFor(t *testing.T, b *ExecBackend, rt registry.Route, body []byte) {
	t.Helper()
	haFixOf(b).fx.PutLock(b.Cfg.hibernatePrefix(rt.Host), body)
}

func markerBody(t *testing.T, box, iid, lifetime string, txid uint64, clean bool) []byte {
	t.Helper()
	body, err := hafresh.MarkerBody(6, hafresh.Marker{V: 1, Box: box, IID: iid, Lifetime: lifetime, TXID: txid, Clean: clean})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func leaseBody(t *testing.T, owner string, expires time.Time) []byte {
	t.Helper()
	body, err := json.Marshal(hafresh.Lock{Generation: 9, ExpiresAt: expires.UTC(), Owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// noFilesGen is the files generation a release over no manifest records.
const noFilesGen = "0:"

func markerView(box, iid, lifetime string, txid uint64, clean bool) hafresh.View {
	return hafresh.View{ETag: `"x"`, Lock: hafresh.Lock{Generation: 6, ExpiresAt: time.Unix(0, 0).UTC(),
		Owner:   hafresh.MarkerOwner(hafresh.Marker{Box: box, IID: iid}),
		Release: &hafresh.Marker{V: 1, Box: box, IID: iid, Lifetime: lifetime, TXID: txid, Clean: clean, FilesGen: noFilesGen}}}
}

func spawns(b *ExecBackend) int {
	c := haFixOf(b).ctl
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.calls)
}

// flattenRoute moves rt to the flat layout's paths.
func flattenRoute(t *testing.T, b *ExecBackend, rt *registry.Route) {
	t.Helper()
	rt.DBPath = provision.DefaultDBPath(b.DataDir, rt.Host)
	rt.Socket = filepath.Join(b.RunDirOverride, rt.Host+".sock")
	if l, _ := b.Layout(*rt); l != LayoutFlat {
		t.Fatalf("fixture: the route classifies %s, not flat", l)
	}
}

func dbPathOf(b *ExecBackend, rt registry.Route) string { return b.pathsFor(rt).dbPath }

func filesDirOf(b *ExecBackend, rt registry.Route) string {
	return hostFilesDir(b.pathsFor(rt), rt.Host)
}

func exists(path string) bool { _, err := os.Lstat(path); return err == nil }

func writeFiles(t *testing.T, b *ExecBackend, rt registry.Route, files map[string]string) {
	t.Helper()
	dir := filesDirOf(b, rt)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

func readFile(t *testing.T, b *ExecBackend, rt registry.Route, name string) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(filesDirOf(b, rt), name))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// writeDBAndRecord puts a local copy in place (a database, a files tree,
// an env file) and the release record this box would have written when it
// released the host with m.
func writeDBAndRecord(t *testing.T, b *ExecBackend, rt registry.Route, m hafresh.Marker) {
	t.Helper()
	p := b.pathsFor(rt)
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeMinimalSQLite(p.dbPath); err != nil {
		t.Fatal(err)
	}
	writeFiles(t, b, rt, map[string]string{"local.txt": "mine"})
	if err := os.WriteFile(p.envFile, []byte("CARLOS_ADMIN_TOKEN=local\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	now, err := readLocalNow(p, rt.Host)
	if err != nil {
		t.Fatal(err)
	}
	m.FilesGen = noFilesGen
	if err := writeReleaseRecord(p, rt.Host, hafresh.LocalRecord{Marker: m, DB: now.DB, WALEmpty: now.WALEmpty, TreeDigest: now.TreeDigest}); err != nil {
		t.Fatal(err)
	}
}

// publishManifest publishes files (and the env item, when env is not
// empty) as the host's files manifest.
func publishManifest(t *testing.T, b *ExecBackend, rt registry.Route, files map[string]string, env string) {
	t.Helper()
	ctx := context.Background()
	p, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range files {
		if err := p.Stage(ctx, name, []byte(body), 0o644, false); err != nil {
			t.Fatal(err)
		}
	}
	if env != "" {
		if err := p.StagePlatform(ctx, hostfiles.EnvItem, []byte(env)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := p.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// A fresh HA fixture starts with no obligations: one still pending for an
// earlier fixture's store is never retried against the new fixture's
// independent S3 endpoint (it would fail NoSuchKey there).
func TestHAFixtureIgnoresPriorFixtureObligation(t *testing.T) {
	s, e := haServiceEntry(t, "shop.example.com")
	s.unit.set(func(u *haUnit) { u.slicePop = false })
	s.failMarkerPuts(1)
	var oe *lease.ObligationError
	if err := s.a.releaseHAClean(context.Background(), e); !errors.As(err, &oe) {
		t.Fatalf("release: %v, want the persisted obligation", err)
	}
	if n := len(lease.PendingObligations()); n != 1 {
		t.Fatalf("%d obligations pending, want the old store's one", n)
	}
	b, rt := haBackend(t, "shop.example.com")
	if n := len(lease.PendingObligations()); n != 0 {
		t.Fatalf("fresh fixture inherited %d obligations", n)
	}
	l, err := b.Acquire(context.Background(), rt)
	if err != nil {
		t.Fatalf("acquire against the fresh store: %v", err)
	}
	releaseHALease(t, l)
}

func releaseHALease(t *testing.T, l Lease) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = l.Release(ctx)
	})
}

func TestRestoreHAKeepsOnlyOnProof(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	l1 := haFixOf(b).lifetime
	writeDBAndRecord(t, b, rt, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: l1, TXID: 5, Clean: true})
	if fresh, err := b.restoreHA(ctx, rt, markerView("a", "i-a", l1, 5, true), false); err != nil || fresh || restoreCalls(b) != 0 {
		t.Fatalf("own clean marker: fresh %v, err %v, %d restores", fresh, err, restoreCalls(b))
	}
	if readFile(t, b, rt, "local.txt") != "mine" {
		t.Fatal("the kept copy's files were touched")
	}
	if fresh, err := b.restoreHA(ctx, rt, markerView("b", "i-b", l1, 5, true), false); err != nil || fresh {
		t.Fatalf("another box's marker: fresh %v, err %v", fresh, err)
	}
	if restoreCalls(b) != 1 || !exists(dbPathOf(b, rt)+".stale") {
		t.Fatal("not set aside and restored")
	}
	if exists(recordPath(b.pathsFor(rt), rt.Host)) {
		t.Fatal("the release record of the set-aside copy is still beside the restored database")
	}
}

// Every reason that does not keep restores: a lifetime that is not the
// record's, an unclean marker, a txid the record does not carry, a
// changed tree.
func TestRestoreHARestoresOnEveryOtherReason(t *testing.T) {
	ctx := context.Background()
	for name, tc := range map[string]struct {
		view  func(l1 string) hafresh.View
		local func(t *testing.T, b *ExecBackend, rt registry.Route)
	}{
		"lifetime": {view: func(string) hafresh.View { return markerView("a", "i-a", "L0", 5, true) }},
		"unclean":  {view: func(l1 string) hafresh.View { return markerView("a", "i-a", l1, 5, false) }},
		"txid":     {view: func(l1 string) hafresh.View { return markerView("a", "i-a", l1, 6, true) }},
		"tree": {
			view: func(l1 string) hafresh.View { return markerView("a", "i-a", l1, 5, true) },
			local: func(t *testing.T, b *ExecBackend, rt registry.Route) {
				writeFiles(t, b, rt, map[string]string{"new.txt": "x"})
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			b, rt := haBackend(t, "shop.example.com")
			l1 := haFixOf(b).lifetime
			writeDBAndRecord(t, b, rt, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: l1, TXID: 5, Clean: true})
			if tc.local != nil {
				tc.local(t, b, rt)
			}
			if _, err := b.restoreHA(ctx, rt, tc.view(l1), false); err != nil {
				t.Fatal(err)
			}
			if restoreCalls(b) != 1 || !exists(dbPathOf(b, rt)+".stale") || exists(filepath.Join(filesDirOf(b, rt), "local.txt")) {
				t.Fatalf("%s: kept a copy without proof", name)
			}
		})
	}
}

func TestRestoreHAFilesIntoCleanTree(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	l1 := haFixOf(b).lifetime
	publishManifest(t, b, rt, map[string]string{"a.txt": "s3"}, "CARLOS_INSTANCE_KEY=k1\n")
	writeFiles(t, b, rt, map[string]string{"a.txt": "local", "stray.txt": "x"})
	if err := os.WriteFile(b.pathsFor(rt).envFile, []byte("CARLOS_INSTANCE_KEY=stale\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := b.restoreHA(ctx, rt, markerView("b", "i-b", l1, 5, true), false); err != nil {
		t.Fatal(err)
	}
	if readFile(t, b, rt, "a.txt") != "s3" || exists(filepath.Join(filesDirOf(b, rt), "stray.txt")) {
		t.Fatal("tree not clean")
	}
	if env, _ := os.ReadFile(b.pathsFor(rt).envFile); string(env) != "CARLOS_INSTANCE_KEY=k1\n" {
		t.Fatalf("env file %q, want the manifest's", env)
	}
	if exists(filesDirOf(b, rt) + restoreSuffix) {
		t.Fatal("the restore directory was left behind")
	}
}

// clearLocal removes the host's files directory and env file, as setAside
// moves them away before a restore.
func clearLocal(t *testing.T, b *ExecBackend, rt registry.Route) {
	t.Helper()
	if err := os.RemoveAll(filesDirOf(b, rt)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(b.pathsFor(rt).envFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
}

// restoredSecret is a restored file's bytes, failing unless it is a
// regular file of mode 0600.
func restoredSecret(t *testing.T, path string) string {
	t.Helper()
	st, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
		t.Fatalf("%s: mode %v, want a regular file of 0600", path, st.Mode())
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

// An HA wake restores the sealed env and trio as plaintext, mode 0600.
func TestRestoreFromASealedManifest(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	const env = "CARLOS_ADMIN_TOKEN=t1\nCARLOS_INSTANCE_KEY=k1\n"
	writeEnv(t, b, rt, env)
	writeFiles(t, b, rt, map[string]string{"a.txt": "app", "instance.key": "k1", "report.token": "r1"})
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := f.Final(ctx); err != nil {
		t.Fatal(err)
	}
	clearLocal(t, b, rt)
	if err := b.restoreFilesClean(ctx, rt); err != nil {
		t.Fatal(err)
	}
	dir := filesDirOf(b, rt)
	if got := restoredSecret(t, b.pathsFor(rt).envFile); got != env {
		t.Fatalf("env %q, want %q", got, env)
	}
	if got := restoredSecret(t, filepath.Join(dir, "instance.key")); got != "k1" {
		t.Fatalf("instance.key %q", got)
	}
	if got := restoredSecret(t, filepath.Join(dir, "report.token")); got != "r1" {
		t.Fatalf("report.token %q", got)
	}
	if readFile(t, b, rt, "a.txt") != "app" || exists(dir+restoreSuffix) {
		t.Fatal("the app's files were not restored cleanly")
	}
}

// A manifest an older box wrote (the raw env item and raw trio entries)
// restores both, as before.
func TestRestoreFromAnOlderRawManifest(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	const env = "CARLOS_ADMIN_TOKEN=t1\n"
	seedRawManifest(t, b, rt, env, map[string]string{"a.txt": "app", "instance.key": "k1", "report.token": "r1"})
	if err := os.MkdirAll(b.pathsFor(rt).dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := b.restoreFilesClean(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if got := restoredSecret(t, b.pathsFor(rt).envFile); got != env {
		t.Fatalf("env %q", got)
	}
	if readFile(t, b, rt, "instance.key") != "k1" || readFile(t, b, rt, "report.token") != "r1" || readFile(t, b, rt, "a.txt") != "app" {
		t.Fatal("the raw manifest's files were not restored")
	}
}

// A sealed commit tombstoned the raw instance key; the key is then removed
// and its sealed item deleted. A restore writes no instance.key: the raw
// entry an older box wrote is never resurrected.
func TestDeletedSealedTrioDoesNotResurrectTheRawEntry(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	const env = "CARLOS_ADMIN_TOKEN=t1\n"
	seedRawManifest(t, b, rt, env, map[string]string{"instance.key": "k1"})
	writeEnv(t, b, rt, env)
	writeFiles(t, b, rt, map[string]string{"instance.key": "k1"})
	f, err := b.openHostFiles(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	// The starting state: the first commit holds the key sealed, its
	// plaintext readable, and the raw entry tombstoned.
	first := loadManifest(t, b, rt)
	if body, err := hostfiles.ReadSealed(ctx, b.FilesStore, b.filesPrefix(rt.Host), first, "instance.key.sealed", nil, sealerOf(t, b, rt)); err != nil || string(body) != "k1" {
		t.Fatalf("the first sealed commit's instance key: %q, %v", body, err)
	}
	if e, ok := first.Entries["instance.key"]; !ok || !e.Deleted {
		t.Fatalf("the raw instance key after the first sealed commit: %+v (present %v), want a tombstone", e, ok)
	}
	if err := os.Remove(filepath.Join(filesDirOf(b, rt), "instance.key")); err != nil {
		t.Fatal(err)
	}
	if err := f.PublishPlatformNow(ctx); err != nil {
		t.Fatal(err)
	}
	if _, ok := loadManifest(t, b, rt).Platform["instance.key.sealed"]; ok {
		t.Fatal("the sealed instance key outlived the file")
	}
	clearLocal(t, b, rt)
	if err := b.restoreFilesClean(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if exists(filepath.Join(filesDirOf(b, rt), "instance.key")) {
		t.Fatal("a deleted instance key was restored from the raw entry")
	}
	if got := restoredSecret(t, b.pathsFor(rt).envFile); got != env {
		t.Fatalf("env %q", got)
	}
}

// seedMixedManifest publishes what a mixed fleet can leave: the raw env
// item and raw trio entries an older box wrote, beside the same secrets
// sealed by sealer as sealHost's (rt.Host's own, or another host's, whose
// digest is not this host's).
func seedMixedManifest(t *testing.T, b *ExecBackend, rt registry.Route, sealer *hostfiles.ItemSealer, sealHost string, rawEnv, sealedEnv string, rawTrio, sealedTrio map[string]string) hostfiles.Manifest {
	t.Helper()
	ctx := context.Background()
	p, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	for name, body := range rawTrio {
		if err := p.Stage(ctx, name, []byte(body), 0o600, false); err != nil {
			t.Fatal(err)
		}
	}
	if err := p.StagePlatform(ctx, hostfiles.EnvItem, []byte(rawEnv)); err != nil {
		t.Fatal(err)
	}
	stage := func(rel, plain string) {
		r, ok := pubclass.SealedPath(pubclass.Nested, sealHost, rel)
		if !ok {
			t.Fatalf("%s is not a sealed path", rel)
		}
		if err := p.StageSealed(ctx, r, []byte(plain), sealer); err != nil {
			t.Fatal(err)
		}
	}
	stage(sealHost+".env", sealedEnv)
	for name, body := range sealedTrio {
		stage(sealHost+"/"+name, body)
	}
	if _, err := p.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return loadManifest(t, b, rt)
}

// A sealed item shadows the raw entry of its name: a manifest holding both
// (an older box published raw after a sealed commit) restores from the
// sealed copy, and never fetches the raw object, so one that is missing or
// corrupt does not fail the wake.
func TestRestorePrefersTheSealedCopyOverAnUnreadableRaw(t *testing.T) {
	for _, damage := range []string{"missing", "corrupt"} {
		t.Run(damage, func(t *testing.T) {
			ctx := context.Background()
			b, rt := haBackend(t, "shop.example.com")
			const env = "CARLOS_ADMIN_TOKEN=sealed\n"
			m := seedMixedManifest(t, b, rt, sealerOf(t, b, rt), rt.Host, "CARLOS_ADMIN_TOKEN=raw\n", env,
				map[string]string{"instance.key": "raw-key", "report.token": "raw-token", "a.txt": "app"},
				map[string]string{"instance.key": "sealed-key", "report.token": "sealed-token"})
			for _, key := range []string{m.Entries["instance.key"].Object, m.Entries["report.token"].Object, m.Platform[hostfiles.EnvItem].Object} {
				switch damage {
				case "missing":
					if err := b.FilesStore.Delete(ctx, key); err != nil {
						t.Fatal(err)
					}
				case "corrupt":
					_, etag, err := b.FilesStore.Get(ctx, key)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := b.FilesStore.Put(ctx, key, []byte("not the bytes the manifest names"), etag); err != nil {
						t.Fatal(err)
					}
				}
			}
			if err := os.MkdirAll(b.pathsFor(rt).dataDir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := b.restoreFilesClean(ctx, rt); err != nil {
				t.Fatalf("a restore with the raw objects %s: %v", damage, err)
			}
			dir := filesDirOf(b, rt)
			if got := restoredSecret(t, filepath.Join(dir, "instance.key")); got != "sealed-key" {
				t.Fatalf("instance.key %q, want the sealed copy", got)
			}
			if got := restoredSecret(t, filepath.Join(dir, "report.token")); got != "sealed-token" {
				t.Fatalf("report.token %q, want the sealed copy", got)
			}
			if got := restoredSecret(t, b.pathsFor(rt).envFile); got != env {
				t.Fatalf("env %q, want the sealed copy", got)
			}
			if readFile(t, b, rt, "a.txt") != "app" {
				t.Fatal("the app's file was not restored")
			}
			// The publisher continues from the manifest as it was read.
			f, ok := b.wakeFiles(rt.Host)
			if !ok || f.pub.Gen() == "" || f.pub.Seq() != m.Seq {
				t.Fatalf("the wake's publisher is not on the manifest read (staged %v)", ok)
			}
		})
	}
}

// A sealed item this box cannot open (another deployment's key; a digest
// that is not this host's) fails the restoring wake through the service:
// the readable raw alternative beside it is never used, no secret is
// minted, and nothing launches.
func TestRestoreRefusesAnUnopenableSealedItem(t *testing.T) {
	for _, tc := range []struct {
		name string
		seal func(t *testing.T, s *haSvc) (*hostfiles.ItemSealer, string)
	}{
		{"wrong key", func(t *testing.T, s *haSvc) (*hostfiles.ItemSealer, string) {
			other, err := hostfiles.NewItemSealer(testEscrowKeys(t), appconfig.Binding{Account: release.RouteAccount(s.rt), App: s.rt.App}, s.rt.Host)
			if err != nil {
				t.Fatal(err)
			}
			return other, s.rt.Host
		}},
		{"digest mismatch", func(t *testing.T, s *haSvc) (*hostfiles.ItemSealer, string) {
			// This box's key and binding, so the envelope opens; the
			// digest names another host.
			const elsewhere = "other.example.com"
			other, err := hostfiles.NewItemSealer(s.b.EscrowKeys, appconfig.Binding{Account: release.RouteAccount(s.rt), App: s.rt.App}, elsewhere)
			if err != nil {
				t.Fatal(err)
			}
			return other, elsewhere
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			s := haService(t, "shop.example.com")
			sealer, sealHost := tc.seal(t, s)
			seedMixedManifest(t, s.b, s.rt, sealer, sealHost, "CARLOS_ADMIN_TOKEN=raw\n"+InstanceKeyVar+"=k1\n", "CARLOS_ADMIN_TOKEN=sealed\n"+InstanceKeyVar+"=k1\n",
				map[string]string{"instance.key": "raw-key"}, map[string]string{"instance.key": "sealed-key"})
			putLockFor(t, s.b, s.rt, markerBody(t, "b", "i-b", haFixOf(s.b).lifetime, 6, true))
			_, err := s.wakeForTest(ctx)
			if err == nil || !strings.Contains(err.Error(), `sealed item "instance.key.sealed"`) {
				t.Fatalf("the wake past a sealed item this box cannot open: %v, want the sealed item's refusal", err)
			}
			t.Logf("refused: %v", err)
			if n := spawns(s.b); n != 0 {
				t.Fatalf("%d launch(es) after a refused restore", n)
			}
			if envFileHas(t, s.b, s.rt, "CARLOS_ADMIN_TOKEN") || envFileHas(t, s.b, s.rt, InstanceKeyVar) {
				t.Fatal("a secret was written or minted after a refused restore")
			}
			if exists(filepath.Join(filesDirOf(s.b, s.rt), "instance.key")) {
				t.Fatal("the raw instance key was restored in place of the sealed one")
			}
		})
	}
}

// A no-marker restore (r P15): the stale <host>.env goes with the tree, and
// with no manifest nothing replaces it, so the next launch mints afresh.
func TestRestoreHANoMarkerRemovesStaleEnv(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	writeDBAndRecord(t, b, rt, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: haFixOf(b).lifetime, TXID: 5, Clean: true})
	own := hafresh.View{ETag: `"x"`, Lock: hafresh.Lock{Generation: 3, ExpiresAt: time.Now().Add(-time.Hour), Owner: hafresh.OwnerFor(hafresh.Self{Ref: "a", IID: "i-a"}, 7, true)}}
	if _, err := b.restoreHA(ctx, rt, own, false); err != nil {
		t.Fatal(err)
	}
	if exists(b.pathsFor(rt).envFile) {
		t.Fatal("the stale env file survived a no-marker restore")
	}
	if restoreCalls(b) != 1 {
		t.Fatal("no restore")
	}
}

// A start that is refused leaves the box's own copy where it is, however often
// it is tried: that one can be the only whole copy.
func TestRestoreHARefusedKeepsTheBoxsCopy(t *testing.T) {
	t.Run("newer files left out", func(t *testing.T) { refusedKeepsTheBoxsCopy(t, lease.ErrHiddenFiles) })
	t.Run("no first file", func(t *testing.T) {
		refusedKeepsTheBoxsCopy(t, lease.ErrNoChainStart, "/0009/", "/0000/0000000000000001-")
	})
	t.Run("a gap", func(t *testing.T) { refusedKeepsTheBoxsCopy(t, lease.ErrChainGap, "/0009/", "/0000/0000000000000003-") })
}

func refusedKeepsTheBoxsCopy(t *testing.T, want error, gone ...string) {
	t.Helper()
	b, rt := haBackend(t, "shop.example.com")
	writeDBAndRecord(t, b, rt, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: haFixOf(b).lifetime, TXID: 5, Clean: true})
	was, err := os.ReadFile(dbPathOf(b, rt))
	if err != nil {
		t.Fatal(err)
	}
	m := leasetest.NewVersionedBucket()
	m.AddBucket(b.Cfg.Bucket)
	for key := range leasetest.PutRefusedBackup(t, m, b.Cfg.Bucket, b.Cfg.hibernatePrefix(rt.Host), true) {
		if slices.ContainsFunc(gone, func(g string) bool { return strings.Contains(key, g) }) {
			m.BareDelete(b.Cfg.Bucket, key)
		}
	}
	handler, _ := leasetest.NewS3Server(m)
	s3 := httptest.NewServer(handler)
	t.Cleanup(s3.Close)
	t.Setenv("CARLOS_S3_ENDPOINT", s3.URL)
	setKnob(t, &restoreRootReplica, lease.RestoreRoot)
	for n := range 3 {
		if _, err := b.restoreHA(t.Context(), rt, markerView("b", "i-b", haFixOf(b).lifetime, 5, true), false); !errors.Is(err, want) || !errors.Is(err, lease.ErrNoRestorableBackup) {
			t.Fatalf("start %d: %v", n+1, err)
		}
		if now, err := os.ReadFile(dbPathOf(b, rt)); err != nil || !bytes.Equal(now, was) || exists(dbPathOf(b, rt)+".stale") {
			t.Fatalf("after start %d the box's copy isn't where it was: %v", n+1, err)
		}
	}
}

func TestRestoreHANestedRenameFailureFailsWake(t *testing.T) { // Review Focus 3
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	if l, _ := b.Layout(rt); l != LayoutNested {
		t.Fatalf("fixture: %s, not nested", l)
	}
	writeDBAndRecord(t, b, rt, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: haFixOf(b).lifetime, TXID: 5, Clean: true})
	// The stale name is a non-empty directory: neither removed nor renamed
	// over, by any user.
	if err := os.MkdirAll(filepath.Join(dbPathOf(b, rt)+".stale", "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := b.restoreHA(ctx, rt, markerView("b", "i-b", haFixOf(b).lifetime, 5, true), false); err == nil {
		t.Fatal("wake proceeded over an old tree")
	}
	if restoreCalls(b) != 0 {
		t.Fatal("restored over a copy that was not set aside")
	}
}

func TestHAHostRulesHoldWithSwitchOff(t *testing.T) { // Review Focus 5
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	t.Setenv("CARLOS_REGION_HA", "")
	l1 := haFixOf(b).lifetime
	writeDBAndRecord(t, b, rt, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: l1, TXID: 5, Clean: true})
	putLockFor(t, b, rt, markerBody(t, "b", "i-b", l1, 6, true))
	l, err := b.Acquire(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	if hl, ok := l.(haLease); !ok || !hl.HA() || hl.View().Lock.Release == nil {
		t.Fatalf("not an HA lease over the marker: %+v", l)
	}
	if fresh, err := b.Restore(ctx, rt); err != nil || fresh || restoreCalls(b) != 1 {
		t.Fatalf("stale copy reused with the switch off: fresh %v, err %v, %d restores", fresh, err, restoreCalls(b))
	}
}

func TestIndexMissReadsRecordBeforeAcquire(t *testing.T) { // Review Focus 1
	ctx := context.Background()
	b, rt := haBackendEmptyIndex(t, "shop.example.com") // the record in the deployment store says HA
	l, err := b.Acquire(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	if !lockIsHA(t, b, rt) || recordGets(b) != 1 {
		t.Fatalf("an HA host was treated as legacy after a restart (HA lock %v, %d record reads)", lockIsHA(t, b, rt), recordGets(b))
	}
	if got := wakeCeilingFor(rt); got != wakeBaseCeiling+haImageAllowance {
		t.Errorf("a wake that took an HA lease has %s in all, without the first upload's allowance", got)
	}
	// The first wake: fresh, with an empty tree, and the leftover local
	// copy set aside.
	if err := os.MkdirAll(b.pathsFor(rt).dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeMinimalSQLite(dbPathOf(b, rt)); err != nil {
		t.Fatal(err)
	}
	if fresh, err := b.Restore(ctx, rt); err != nil || !fresh || exists(dbPathOf(b, rt)) || restoreCalls(b) != 0 {
		t.Fatalf("first wake: fresh %v, err %v", fresh, err)
	}
}

func TestHAFirstWakeRefusesLeftoverFiles(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	haFixOf(b).fx.PutObject(b.filesPrefix(rt.Host)+"manifest.json", []byte("{}"))
	_, err := b.Acquire(ctx, rt)
	var refused *errLeaseRefused
	if !errors.As(err, &refused) || !strings.Contains(refused.reason, lease.ReasonLeftoverData) || lockWrites(t, b, rt) != 0 {
		t.Fatalf("first wake over a files tree: %v", err)
	}
}

type countingMirror struct {
	*fakeMirrorStore
	mu    sync.Mutex
	calls int
}

func (m *countingMirror) List(ctx context.Context, bucket, prefix string) (map[string]lease.MirrorObject, error) {
	m.mu.Lock()
	m.calls++
	m.mu.Unlock()
	return m.fakeMirrorStore.List(ctx, bucket, prefix)
}

func TestHAWakeSkipsStagingFallback(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	fm := &countingMirror{fakeMirrorStore: newFakeMirrorStore()}
	fm.put(b.Cfg.Bucket, MovesPrefix(rt.Host)+"generations/x", `"e"`)
	b.Mirror = fm
	if _, err := b.restoreHA(ctx, rt, markerView("b", "i-b", haFixOf(b).lifetime, 5, true), false); err != nil {
		t.Fatal(err)
	}
	// Through Restore too, after an HA acquire.
	putLockFor(t, b, rt, markerBody(t, "b", "i-b", haFixOf(b).lifetime, 6, true))
	l, err := b.Acquire(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	if _, err := b.Restore(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if fm.calls != 0 {
		t.Fatal("staging promoted for an HA host")
	}
}

func TestStaleNegativeIndexTakesHAPath(t *testing.T) { // r3.1: the index says legacy; the host was re-created born HA and B holds it
	ctx := context.Background()
	b, rt := haBackendIndexed(t, "shop.example.com")
	putLockFor(t, b, rt, leaseBody(t, hafresh.OwnerFor(hafresh.Self{Ref: "b", IID: "i-b"}, 9, true), time.Now().Add(-time.Hour))) // B hung past expiry
	_, err := b.Acquire(ctx, rt)
	var refused *errLeaseRefused
	if !errors.As(err, &refused) || !strings.Contains(refused.reason, "another box") || lockWrites(t, b, rt) != 0 {
		t.Fatalf("legacy took B's lock: %v", err)
	}
	if e, _ := b.Lifetimes.Lookup(rt.Host); !e.HA {
		t.Fatal("not marked HA")
	}
	if recordGets(b) != 0 {
		t.Fatal("an index hit read the record")
	}
}

func TestSidecarKeepsLegacyAcquireWithoutRecordRead(t *testing.T) { // r3.4
	ctx := context.Background()
	b, rt := haBackendEmptyIndex(t, "worker.shop.example.com")
	rt.Kind = "sidecar"
	failRecordReads(b)
	l, err := b.Acquire(ctx, rt)
	if err != nil || recordGets(b) != 0 {
		t.Fatalf("sidecar wake: %v, %d record reads", err, recordGets(b))
	}
	releaseHALease(t, l)
	if lockIsHA(t, b, rt) {
		t.Fatal("a sidecar took an HA lock")
	}
}

func TestUnprovisionedRouteKeepsLegacyAcquire(t *testing.T) { // r3.4: a hand-added hibernating route
	ctx := context.Background()
	b, rt := haBackendEmptyIndex(t, "hand.example.com")
	rt.Provisioned = false
	failRecordReads(b)
	l, err := b.Acquire(ctx, rt)
	if err != nil || recordGets(b) != 0 {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	if lockIsHA(t, b, rt) {
		t.Fatal("a hand-added route took an HA lock")
	}
	// Its restore stays the legacy one: the warm copy is used as it is.
	p := b.pathsFor(rt)
	if err := os.MkdirAll(p.dataDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := writeMinimalSQLite(p.dbPath); err != nil {
		t.Fatal(err)
	}
	if fresh, err := b.Restore(ctx, rt); err != nil || fresh || restoreCalls(b) != 0 || exists(p.dbPath+".stale") {
		t.Fatalf("legacy restore changed: fresh %v, err %v", fresh, err)
	}
}

// An HA-format lock under a route with no instance record refuses the
// wake, and nothing is written.
func TestLegacyRouteRefusesHALock(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackendEmptyIndex(t, "hand.example.com")
	rt.Provisioned = false
	putLockFor(t, b, rt, markerBody(t, "b", "i-b", "L1", 6, true))
	_, err := b.Acquire(ctx, rt)
	var refused *errLeaseRefused
	if !errors.As(err, &refused) || refused.reason != "ha lock on a route with no instance record" || lockWrites(t, b, rt) != 0 {
		t.Fatalf("%v", err)
	}
}

func TestProvisionedInstanceFailsClosedOnRecordRead(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackendEmptyIndex(t, "shop.example.com")
	failRecordReads(b)
	if _, err := b.Acquire(ctx, rt); err == nil || lockRequests(t, b, rt) != 0 {
		t.Fatal("wake went on without its record")
	}
}

func TestHAWakeRefusedOutsideNested(t *testing.T) { // r3.2, through the production Acquire
	ctx := context.Background()
	for name, mod := range map[string]func(*testing.T, *ExecBackend, *registry.Route){
		"flat": func(t *testing.T, b *ExecBackend, rt *registry.Route) { flattenRoute(t, b, rt) },
		"unit": func(_ *testing.T, _ *ExecBackend, rt *registry.Route) { rt.Backing = registry.BackingUnit },
		"no nested gate": func(_ *testing.T, b *ExecBackend, _ *registry.Route) {
			b.NestedOK = func() error { return errors.New("mounts") }
		},
		"no control": func(_ *testing.T, b *ExecBackend, _ *registry.Route) { b.Control = nil },
	} {
		t.Run(name, func(t *testing.T) {
			b, rt := haBackend(t, "shop.example.com")
			mod(t, b, &rt)
			_, err := b.Acquire(ctx, rt)
			var refused *errLeaseRefused
			if !errors.As(err, &refused) || !strings.HasPrefix(refused.reason, "high availability needs the nested layout") || lockRequests(t, b, rt) != 0 || spawns(b) != 0 {
				t.Errorf("%s: %v", name, err)
			}
		})
	}
}

// A unit-backed row reaches the unit backend, never ExecBackend.Acquire:
// the split backend asks the exec half first.
func TestSplitBackendRefusesHAUnitRow(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	rt.Backing = registry.BackingUnit
	s := &SplitBackend{Exec: b, Unit: &UnitBackend{OptDir: b.OptDir}}
	_, err := s.Acquire(ctx, rt)
	var refused *errLeaseRefused
	if !errors.As(err, &refused) {
		t.Fatalf("an HA unit row was acquired: %v", err)
	}
	// A legacy unit row is untouched and reads nothing.
	rt.Provisioned = false
	failRecordReads(b)
	if _, err := s.Acquire(ctx, rt); err != nil || recordGets(b) != 0 {
		t.Fatalf("legacy unit row: %v", err)
	}
}

// The admission is asked again before every spawn of a host acquired HA:
// a row converted out of the nested layout mid-life refuses the next one.
func TestHASpawnRefusedAfterLayoutChange(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	l, err := b.Acquire(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	flattenRoute(t, b, &rt)
	var refused *errLeaseRefused
	if _, _, err := b.Start(ctx, rt); !errors.As(err, &refused) {
		t.Fatalf("Start: %v", err)
	}
	if _, _, err := b.StartGen(ctx, rt, 1, true); !errors.As(err, &refused) {
		t.Fatalf("StartGen: %v", err)
	}
	if _, err := b.StartSidecar(ctx, rt); !errors.As(err, &refused) {
		t.Fatalf("StartSidecar: %v", err)
	}
	if err := b.Seed(ctx, rt); !errors.As(err, &refused) {
		t.Fatalf("Seed: %v", err)
	}
	// The staged starts that planned wakes, pinned starts and swaps use
	// (fix round 1, I1): refused before any preparation or dispatch.
	staged := Gen{N: 2, StagedPath: filepath.Join(b.OptDir, "versions", "v1", "app"), Build: "v1"}
	if _, proc, err := b.StartStaged(ctx, rt, staged); !errors.As(err, &refused) || proc != nil {
		t.Fatalf("StartStaged: %v, proc %v", err, proc)
	}
	if exists(b.flatGenSocket(rt.Host, staged.N)) || exists(filepath.Dir(b.flatGenSocket(rt.Host, staged.N))) {
		t.Fatal("StartStaged prepared a generation socket")
	}
	if _, err := b.StartSidecarGen(ctx, rt, staged); !errors.As(err, &refused) {
		t.Fatalf("StartSidecarGen: %v", err)
	}
	if spawns(b) != 0 {
		t.Fatal("something was started")
	}
}

// litestream's local state for the copy being set aside must go, checked
// (fix round 1, I2): state that survived would let replication resume from
// the discarded history. A metadata directory that cannot be removed fails
// the wake before anything is moved, restored or replicated.
func TestSetAsideFailsWhenLitestreamStateCannotBeRemoved(t *testing.T) {
	ctx := context.Background()
	orig := removeTreeBeneath
	t.Cleanup(func() { removeTreeBeneath = orig })
	for _, meta := range []func(db string) string{
		func(db string) string {
			return filepath.Join(filepath.Dir(db), ".activator-"+filepath.Base(db)+"-litestream")
		},
		func(db string) string { return db + "-litestream" },
	} {
		b, rt := haBackend(t, "shop.example.com")
		l1 := haFixOf(b).lifetime
		writeDBAndRecord(t, b, rt, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: l1, TXID: 5, Clean: true})
		dir := meta(dbPathOf(b, rt))
		if err := os.MkdirAll(filepath.Join(dir, "d"), 0o700); err != nil {
			t.Fatal(err)
		}
		// The removal refuses this tree, as it would one it cannot write,
		// for any user, root included. (A tree past 64 levels stood in for
		// that until the removal took any depth, F6.)
		prev := removeTreeBeneath
		removeTreeBeneath = func(d, name string) error {
			if name == filepath.Base(dir) {
				return errors.New("injected: cannot remove")
			}
			return prev(d, name)
		}
		putLockFor(t, b, rt, markerBody(t, "b", "i-b", l1, 6, true))
		l, err := b.Acquire(ctx, rt)
		if err != nil {
			t.Fatal(err)
		}
		releaseHALease(t, l)
		if _, err := b.Restore(ctx, rt); err == nil {
			t.Fatalf("%s: the wake went on over litestream state it could not remove", filepath.Base(dir))
		}
		removeTreeBeneath = prev
		if restoreCalls(b) != 0 || !exists(dbPathOf(b, rt)) || exists(dbPathOf(b, rt)+".stale") {
			t.Fatalf("%s: the copy was moved or restored over (%d restores)", filepath.Base(dir), restoreCalls(b))
		}
	}
	// Removable state goes with the set-aside copy.
	b, rt := haBackend(t, "shop.example.com")
	db := dbPathOf(b, rt)
	writeDBAndRecord(t, b, rt, hafresh.Marker{V: 1, Box: "a", IID: "i-a", Lifetime: haFixOf(b).lifetime, TXID: 5, Clean: true})
	for _, d := range []string{db + "-litestream", filepath.Join(filepath.Dir(db), ".activator-"+filepath.Base(db)+"-litestream")} {
		if err := os.MkdirAll(filepath.Join(d, "ltx", "0"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := b.restoreHA(ctx, rt, markerView("b", "i-b", haFixOf(b).lifetime, 5, true), false); err != nil {
		t.Fatal(err)
	}
	if exists(db+"-litestream") || exists(filepath.Join(filepath.Dir(db), ".activator-"+filepath.Base(db)+"-litestream")) {
		t.Fatal("litestream state of the set-aside copy survived")
	}
}

// An HA restore that imports the host's wake state records its replication
// class for the wake (fix round 1): the backend half.
func TestHARestoreRecordsImportedReplicationClass(t *testing.T) {
	ctx := context.Background()
	b, rt := haBackend(t, "shop.example.com")
	pub, err := hostfiles.Open(ctx, b.FilesStore, b.filesPrefix(rt.Host))
	if err != nil {
		t.Fatal(err)
	}
	if err := hostfiles.StageWake(ctx, pub, hostfiles.WakeState{V: 1, Host: rt.Host, Replication: replicationStream}); err != nil {
		t.Fatal(err)
	}
	if _, err := pub.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := b.Registry.SetReplication(rt.Host, replicationDaily); err != nil {
		t.Fatal(err)
	}
	putLockFor(t, b, rt, markerBody(t, "b", "i-b", haFixOf(b).lifetime, 6, true))
	l, err := b.Acquire(ctx, rt)
	if err != nil {
		t.Fatal(err)
	}
	releaseHALease(t, l)
	split := &SplitBackend{Exec: b, Unit: &UnitBackend{OptDir: b.OptDir}}
	if _, err := split.Restore(ctx, rt); err != nil {
		t.Fatal(err)
	}
	if c, ok := split.restoredReplication(rt); !ok || c != replicationStream {
		t.Fatalf("restored class %q %v, want %q", c, ok, replicationStream)
	}
	// The next Acquire starts a new wake: nothing carried over.
	if _, err := b.Acquire(ctx, rt); err == nil {
		t.Fatal("fixture: the lock should be held")
	}
	if _, ok := b.restoredReplication(rt); ok {
		t.Fatal("a restored class outlived its wake")
	}
}

// restoredClassBackend is the fake backend whose Restore imported class.
type restoredClassBackend struct {
	*fakeBackend
	class string
}

func (b *restoredClassBackend) restoredReplication(registry.Route) (string, bool) {
	return b.class, true
}

// The service half (fix round 1): the class the restore imported, not the
// row's older one, is the interval handed to Replicate, and the entry's
// route carries it.
func TestWakeReplicatesAtTheRestoredClass(t *testing.T) {
	fb := &fakeBackend{}
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	a := newTrackedService(t, Config{Bucket: "test-bucket", Idle: time.Minute}, &restoredClassBackend{fakeBackend: fb, class: replicationStream}, reg)
	rt := testRoute("shop.example.com")
	rt.Replication = replicationDaily
	release, err := a.beginRequest(context.Background(), rt)
	if err != nil {
		t.Fatal(err)
	}
	release()
	fb.mu.Lock()
	got := fb.syncIntervals[len(fb.syncIntervals)-1]
	fb.mu.Unlock()
	if got != replicationSyncInterval(replicationStream) {
		t.Fatalf("replicated every %v, want the restored stream class's %v", got, replicationSyncInterval(replicationStream))
	}
	a.mu.Lock()
	e := a.entries[rt.Host]
	a.mu.Unlock()
	if e == nil || e.route.Replication != replicationStream {
		t.Fatalf("the entry's route kept the old class")
	}
}

func TestLeaseRefusedAnswers503RetryAfter10(t *testing.T) {
	a := &Service{}
	w := httptest.NewRecorder()
	a.serveWakeError(w, httptest.NewRequest("GET", "/", nil), registry.Route{Host: "shop.example.com"},
		&errLeaseRefused{reason: "high availability needs the nested layout: the row's layout is flat"})
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") != "10" {
		t.Fatalf("%d, Retry-After %q", w.Code, w.Header().Get("Retry-After"))
	}
}

// F5: an HA fixture's lease process globals (the box it names, its
// obligation store) go back as they were once its test ends.
func TestHAFixtureRestoresLeaseGlobals(t *testing.T) {
	defer lease.ProcessStateForTest()()
	lease.SetSelf(hafresh.Self{Ref: "outer", IID: "i-outer", Account: "111122223333", Region: "eu-west-1"})
	t.Run("fixture", func(t *testing.T) {
		haBackend(t, "shop.example.com")
		if got := lease.CurrentSelf(); got.Ref != "a" {
			t.Fatalf("the fixture names %+v", got)
		}
	})
	if got := lease.CurrentSelf(); got.Ref != "outer" || got.IID != "i-outer" {
		t.Fatalf("after the fixture's test, the box is %+v", got)
	}
}
