package host

import (
	"context"
	"crypto/ed25519"
	"database/sql"
	"encoding/json"
	"errors"
	"io/fs"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// nestedRow and flatRow (systemapply_test.go) are an activator-managed
// instance row at the nested and the flat defaults under a data dir.

// nestedRootfsRow is a rootfs app's row (rootfs apps #366): an ordinary
// nested instance row that differs only in Route.Runtime "rootfs-v1". The
// table still wants it nested (ruling C14: never key on Runtime).
func nestedRootfsRow(dataDir, host string) registry.Route {
	rt := nestedRow(dataDir, host)
	rt.Runtime = registry.RuntimeRootfsV1
	return rt
}

func TestBoxWhollyNestedTable(t *testing.T) {
	t.Parallel()
	dd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dd, "layout"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(provision.LayoutJournalPath(dd, "moving.example.com"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	a, b := nestedRow(dd, "shop-a.example.com"), nestedRow(dd, "shop-b.example.com")
	foreign := nestedRow(dd, "odd.example.com")
	foreign.DBPath = "/srv/odd.db"
	external := registry.Route{Host: "ext.example.com", Kind: "instance", Socket: "/run/ext/app.sock"}
	sidecar := registry.Route{Host: "worker.example.com", Kind: "sidecar", App: "shop"}
	static := registry.Route{Host: "files.example.com", Kind: "static"}
	unit := registry.Route{Host: "unit.example.com", Kind: "instance", Hibernate: true, Addr: "127.0.0.1:8090", Backing: registry.BackingUnit}
	tunnel := nestedRow(dd, "tun.example.com")
	tunnel.Tunnel = "fleet/pi"
	addrExec := registry.Route{Host: "tcp.example.com", Kind: "instance", Hibernate: true, Addr: "127.0.0.1:9000"}
	service := registry.Route{Host: "svc.example.com", Kind: "service", Addr: "127.0.0.1:7000"}
	unknown := registry.Route{Host: "new.example.com", Kind: "machine"}
	oddBacking := nestedRow(dd, "odd-backing.example.com")
	oddBacking.Backing = "vm"
	appUnit := registry.Route{Host: "app.example.com", Kind: "instance", Hibernate: true, Socket: provision.NestedSocket("app.example.com"),
		Backing: registry.BackingUnit, Unit: "carlos-app@app.example.com.service"}
	console := registry.Route{Host: "console.example.com", Kind: "instance", Addr: "127.0.0.1:8090", Backing: registry.BackingUnit, Unit: "console.service"}
	agentUnit := registry.Route{Host: "agentish.example.com", Kind: "instance", Addr: "127.0.0.1:8091", Unit: "agentish.service"}
	agentService := registry.Route{Host: "svc-agent.example.com", Kind: "service", Addr: "127.0.0.1:7001", Unit: "agentish.service"}
	unreadable := registry.Route{Host: "dark.example.com", Kind: "service", Addr: "127.0.0.1:7002", Unit: "dark.service"}
	// The fake unit reader: agentish.service runs as the agent's user,
	// dark.service cannot be read, every other unit runs as someone else.
	unitAsAgent := func(unit string) (bool, error) {
		switch unit {
		case "agentish.service":
			return true, nil
		case "dark.service":
			return false, errors.New("Failed to connect to bus")
		}
		return false, nil
	}

	for _, tc := range []struct {
		name   string
		rows   []registry.Route
		ok     bool
		reason string // a substring the reason must hold
	}{
		{"empty box", nil, true, ""},
		{"all nested", []registry.Route{a, b}, true, ""},
		{"a rootfs row is nested", []registry.Route{a, nestedRootfsRow(dd, "image.example.com")}, true, ""},
		{"an external unflagged socket row does not count", []registry.Route{a, external}, true, ""},
		{"a static row runs nothing", []registry.Route{a, static}, true, ""},
		{"one flat", []registry.Route{a, flatRow(dd, "old.example.com"), b}, false, "old.example.com is flat"},
		{"one fenced by a journal", []registry.Route{a, nestedRow(dd, "moving.example.com")}, false, "moving.example.com is fenced: layout migration in flight"},
		{"one foreign", []registry.Route{a, foreign}, false, "odd.example.com is foreign"},
		{"a sidecar member alone", []registry.Route{sidecar}, false, "worker.example.com is a sidecar member"},
		{"a sidecar member beside nested rows", []registry.Route{a, sidecar, b}, false, "worker.example.com is a sidecar member"},
		{"a carlos-app@ unit row", []registry.Route{a, unit}, true, ""},
		{"a carlos-app@ unit row naming its unit", []registry.Route{a, appUnit}, true, ""},
		{"a console unit route not run as the agent", []registry.Route{a, console}, true, ""},
		{"a tunnel-served row", []registry.Route{a, tunnel}, true, ""},
		{"an addr-only row", []registry.Route{a, addrExec}, true, ""},
		{"a service row", []registry.Route{a, service}, true, ""},
		{"a named unit run as the agent's user", []registry.Route{a, agentUnit}, false, "agentish.example.com runs as agentish.service, which runs as the agent's user"},
		{"a service row on a unit run as the agent's user", []registry.Route{a, agentService}, false, "svc-agent.example.com runs as agentish.service"},
		{"a named unit whose user cannot be read", []registry.Route{a, unreadable}, false, "dark.example.com runs as dark.service, whose user could not be read"},
		{"an unknown backing", []registry.Route{a, oddBacking}, false, "odd-backing.example.com"},
		{"an unknown kind", []registry.Route{a, unknown}, false, "new.example.com"},
		{"the first failing row is named", []registry.Route{a, flatRow(dd, "first.example.com"), sidecar}, false, "first.example.com is flat"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ok, reason := boxWhollyNested(tc.rows, dd, unitAsAgent)
			if ok != tc.ok {
				t.Fatalf("boxWhollyNested = %v (%q), want %v", ok, reason, tc.ok)
			}
			if tc.ok && reason != "" {
				t.Fatalf("a wholly nested box has a reason: %q", reason)
			}
			if !strings.Contains(reason, tc.reason) {
				t.Fatalf("reason %q does not hold %q", reason, tc.reason)
			}
		})
	}
}

// TestBoxWhollyNestedRefusesAnInvalidHost: the registry is the agent's
// file and does not validate Host, and the journal check builds
// <dataDir>/layout/<host>.json from it. A host that is not a host name is
// refused by its shape before any filesystem access: a file planted where
// the traversal lands would otherwise fence the row with a reason naming
// that path, an existence oracle for root. The reason names neither the
// host nor a path.
func TestBoxWhollyNestedRefusesAnInvalidHost(t *testing.T) {
	t.Parallel()
	dd := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dd, "layout"), 0o755); err != nil {
		t.Fatal(err)
	}
	// "../planted" lands on <dd>/planted.json, which exists.
	if err := os.WriteFile(filepath.Join(dd, "planted.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	unitAsAgent := func(string) (bool, error) {
		t.Fatal("a row with an invalid host reached the unit reader")
		return false, nil
	}
	for _, host := range []string{"../planted", "../../etc/x", "a/b.example.com", "", "UPPER.example.com"} {
		bad := nestedRow(dd, "shop.example.com")
		bad.Host = host
		bad.Unit = "never-read.service"
		ok, reason := boxWhollyNested([]registry.Route{nestedRow(dd, "shop-a.example.com"), bad}, dd, unitAsAgent)
		if ok {
			t.Fatalf("host %q: boxWhollyNested passed", host)
		}
		if reason != "a row's host is not a valid host name" {
			t.Fatalf("host %q: reason %q, want the shape refusal", host, reason)
		}
		if strings.Contains(reason, dd) || (host != "" && strings.Contains(reason, host)) {
			t.Fatalf("host %q: reason %q echoes the host or a path", host, reason)
		}
	}
}

// egressRegistry is a temp registry in its own data dir (the package's
// testRegistry: <dataDir>/registry.db) holding rows, with policy columns
// set by SetPolicy, the agent's writer.
//
// Its files are made 0640 and its directory 0750, as a fresh bootstrap
// makes them, so the rail's permission check (railEvidence) passes
// whatever the umask.
func egressRegistry(t *testing.T) (*registry.Registry, string) {
	t.Helper()
	reg := testRegistry(t)
	privateRegistryFiles(t, reg.Path())
	return reg, filepath.Dir(reg.Path())
}

// privateRegistryFiles makes registry.db and its journal files 0640 and
// their directory 0750, as bootstrap makes /data.
func privateRegistryFiles(t *testing.T, path string) {
	t.Helper()
	if err := os.Chmod(filepath.Dir(path), 0o750); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{path, path + "-wal", path + "-shm", path + "-journal"} {
		if err := os.Chmod(p, 0o640); err != nil && !errors.Is(err, fs.ErrNotExist) {
			t.Fatal(err)
		}
	}
}

// testEgressSource is registryEgressSource as the unit tests run it: the
// production registry read, behind the rail with its systemd and user
// database answered by a fakeUnitShow (no running service) and fakeUsers,
// and an empty cgroup tree, so no test reads the box's own systemd.
func testEgressSource(t *testing.T, dataDir string, now func() time.Time) instancectl.EgressSource {
	t.Helper()
	return testRegistrySource(t, dataDir, now, &fakeUnitShow{units: map[string]string{}}).read
}

func testRegistrySource(t *testing.T, dataDir string, now func() time.Time, units *fakeUnitShow) *registrySource {
	t.Helper()
	path := filepath.Join(dataDir, "registry.db")
	rs := newRegistrySource(dataDir, now, func() ([]registry.Route, error) { return listRegistryReadOnly(path) }, units.run)
	rs.lookupUID = fakeUsers
	rs.cgroupRoot = t.TempDir()
	return rs
}

func upsertRows(t *testing.T, reg *registry.Registry, rows ...registry.Route) {
	t.Helper()
	for _, rt := range rows {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
}

func setAllow(t *testing.T, reg *registry.Registry, host, allow string, expires string) {
	t.Helper()
	if err := reg.SetPolicy(host, allow, "", "", expires); err != nil {
		t.Fatal(err)
	}
}

// testClock is a clock the test moves.
type testClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *testClock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *testClock) Set(t time.Time) { c.mu.Lock(); c.now = t; c.mu.Unlock() }

func unixText(t time.Time) string { return strconv.FormatInt(t.Unix(), 10) }

func readPolicy(t *testing.T, src instancectl.EgressSource, host string) instancectl.EgressPolicy {
	t.Helper()
	p, err := src(context.Background(), host)
	if err != nil {
		t.Fatalf("source(%s): %v", host, err)
	}
	return p
}

// wantPolicy compares got with want, all but the row's tenant (Account,
// App), which TestRegistryEgressSourceCarriesTheRowTenant checks on every
// branch.
func wantPolicy(t *testing.T, got, want instancectl.EgressPolicy) {
	t.Helper()
	got.Account, got.App = want.Account, want.App
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("policy = %+v, want %+v", got, want)
	}
}

func TestRegistryEgressSourceReadsTheColumn(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	upsertRows(t, reg, nestedRow(dd, "shop-a.example.com"), nestedRow(dd, "shop-b.example.com"))
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20 fd00:5::20", unixText(clock.Now().Add(time.Hour)))
	src := testEgressSource(t, dd, clock.Now)

	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), instancectl.EgressPolicy{Allow: []string{"10.0.5.20", "fd00:5::20"}})
	// A row with no policy, and a host with no row: no allow, and nothing to say.
	wantPolicy(t, readPolicy(t, src, "shop-b.example.com"), instancectl.EgressPolicy{})
	wantPolicy(t, readPolicy(t, src, "gone.example.com"), instancectl.EgressPolicy{})
}

func TestRegistryEgressSourceClosesOnAMixedBox(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	upsertRows(t, reg, nestedRow(dd, "shop-a.example.com"))
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20", unixText(clock.Now().Add(time.Hour)))
	src := testEgressSource(t, dd, clock.Now)
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})

	upsertRows(t, reg, flatRow(dd, "old.example.com"))
	got := readPolicy(t, src, "shop-a.example.com")
	if got.Closed != instancectl.EgressNotNested || len(got.Allow) != 0 || !strings.Contains(got.Detail, "old.example.com is flat") {
		t.Fatalf("a mixed box: %+v, want closed %q naming old.example.com", got, instancectl.EgressNotNested)
	}
	// A host without a policy on the same box has nothing to close.
	wantPolicy(t, readPolicy(t, src, "old.example.com"), instancectl.EgressPolicy{})

	// A sidecar member makes the box mixed on its own.
	if err := reg.Delete("old.example.com"); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})
	upsertRows(t, reg, registry.Route{Host: "worker.example.com", Kind: "sidecar", App: "shop"})
	got = readPolicy(t, src, "shop-a.example.com")
	if got.Closed != instancectl.EgressNotNested || !strings.Contains(got.Detail, "worker.example.com is a sidecar member") {
		t.Fatalf("a box with a sidecar member: %+v, want closed %q naming it", got, instancectl.EgressNotNested)
	}
}

// treeState is every file and directory under root: mode, size, mtime and
// bytes.
func treeState(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		s := fi.Mode().String() + " " + strconv.FormatInt(fi.Size(), 10) + " " + fi.ModTime().Format(time.RFC3339Nano)
		if !d.IsDir() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			s += " " + string(b)
		}
		out[p] = s
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRegistryEgressSourceWritesNothing(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	if err := os.MkdirAll(filepath.Join(dd, "layout"), 0o755); err != nil {
		t.Fatal(err)
	}
	// A journal for a host that is not on this box, and a temp file.
	if err := os.WriteFile(provision.LayoutJournalPath(dd, "elsewhere.example.com"), []byte(`{"host":"elsewhere.example.com"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dd, "layout", ".tmp-1"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	upsertRows(t, reg, nestedRow(dd, "shop-a.example.com"))
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20", unixText(clock.Now().Add(time.Hour)))
	src := testEgressSource(t, dd, clock.Now)

	check := func(phase string, call func()) {
		t.Helper()
		// Let any earlier write's mtime settle into the past, so a write
		// during call shows as a change.
		time.Sleep(20 * time.Millisecond)
		before := treeState(t, filepath.Join(dd, "layout"))
		db := treeState(t, reg.Path())
		call()
		if after := treeState(t, filepath.Join(dd, "layout")); !reflect.DeepEqual(before, after) {
			t.Fatalf("%s: the layout tree changed:\n  before %v\n  after  %v", phase, before, after)
		}
		if after := treeState(t, reg.Path()); !reflect.DeepEqual(db, after) {
			t.Fatalf("%s: registry.db changed:\n  before %v\n  after  %v", phase, db, after)
		}
	}
	check("an allow", func() {
		wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})
		wantPolicy(t, readPolicy(t, src, "gone.example.com"), instancectl.EgressPolicy{})
	})
	upsertRows(t, reg, flatRow(dd, "old.example.com"))
	check("a mixed box", func() {
		if got := readPolicy(t, src, "shop-a.example.com"); got.Closed != instancectl.EgressNotNested {
			t.Fatalf("a mixed box: %+v", got)
		}
	})
	clock.Set(clock.Now().Add(2 * time.Hour))
	if err := reg.Delete("old.example.com"); err != nil {
		t.Fatal(err)
	}
	check("an expired allow", func() {
		if got := readPolicy(t, src, "shop-a.example.com"); got.Closed != instancectl.EgressExpired {
			t.Fatalf("an expired allow: %+v", got)
		}
	})
}

func TestRegistryEgressSourceClosesAtTheRecordedExpiry(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	t0 := time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)
	exp := t0.Add(time.Hour)
	clock := &testClock{now: t0}
	upsertRows(t, reg, nestedRow(dd, "shop-a.example.com"))
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20", unixText(exp))
	src := testEgressSource(t, dd, clock.Now)
	allow := instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}}
	expired := instancectl.EgressPolicy{Closed: instancectl.EgressExpired, Detail: "the policy expired at 2026-10-25T10:00:00Z"}
	noExpiry := instancectl.EgressPolicy{Closed: instancectl.EgressExpired, Detail: "no expiry recorded"}

	// Ahead: the allow. At the expiry itself and one second past: expired.
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), allow)
	clock.Set(exp.Add(-time.Second))
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), allow)
	clock.Set(exp)
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), expired)
	clock.Set(exp.Add(time.Second))
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), expired)

	// An allow with no usable expiry closes (ruling C1).
	clock.Set(t0)
	for _, col := range []string{"0", "", "soon", "-5"} {
		setAllow(t, reg, "shop-a.example.com", "10.0.5.20", col)
		wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), noExpiry)
	}

	// A fresh source over the same registry, as after a restart of the
	// control service, with the clock past: expired.
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20", unixText(exp))
	clock.Set(exp.Add(time.Minute))
	wantPolicy(t, readPolicy(t, testEgressSource(t, dd, clock.Now), "shop-a.example.com"), expired)

	// An allowed read, then the registry cannot be read: an error (the
	// asserter keeps the last allow) only until the expiry it was read
	// under, then expired, never the error.
	clock.Set(t0)
	src = testEgressSource(t, dd, clock.Now)
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), allow)
	if err := os.Rename(reg.Path(), reg.Path()+".away"); err != nil {
		t.Fatal(err)
	}
	if _, err := src(context.Background(), "shop-a.example.com"); err == nil {
		t.Fatal("an unreadable registry inside the expiry: no error")
	}
	if _, err := src(context.Background(), "shop-b.example.com"); err == nil {
		t.Fatal("an unreadable registry, a host never read: no error")
	}
	clock.Set(exp.Add(time.Second))
	got, err := src(context.Background(), "shop-a.example.com")
	if err != nil {
		t.Fatalf("an unreadable registry past the expiry: %v, want %+v", err, expired)
	}
	wantPolicy(t, got, expired)
	if _, err := src(context.Background(), "shop-b.example.com"); err == nil {
		t.Fatal("an unreadable registry, a host never read, past the expiry: no error")
	}
}

// failingPolicyStore is a DirStore whose app-policy reads fail with a
// transient error once fail is set: a store outage, as the agent sees it.
type failingPolicyStore struct {
	*release.DirStore
	fail atomic.Bool
}

var errStoreOutage = errors.New("connection reset by peer")

func (s *failingPolicyStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if s.fail.Load() && strings.HasPrefix(key, apppolicy.Prefix) {
		return nil, "", errStoreOutage
	}
	return s.DirStore.Get(ctx, key)
}

func (s *failingPolicyStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if s.fail.Load() && strings.HasPrefix(prefix, apppolicy.Prefix) {
		return nil, errStoreOutage
	}
	return s.DirStore.ListETags(ctx, prefix)
}

// seedShopInstance writes what one converge pass needs to mint host's
// instance row: account 2's manifest, the app shop's manifest on
// example.com, and host's record in region ie, created a day before now.
// It returns the account's sqid and a fresh release key pair, which the
// test signs shop's policy with and hands the pass.
func seedShopInstance(t *testing.T, store release.Store, host string, now time.Time) (string, ed25519.PrivateKey, ed25519.PublicKey) {
	t.Helper()
	ctx := context.Background()
	sqid := domains.Sqid(2)
	manifest, err := json.Marshal(map[string]any{"id": 2, "sqid": sqid, "name": "fixture", "created_at": now})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, "accounts/"+sqid+"/account.json", manifest, ""); err != nil {
		t.Fatal(err)
	}
	if err := provision.PutManifest(ctx, store, sqid, "shop", provision.Manifest{Schema: 1, App: "shop", Domain: "example.com"}); err != nil {
		t.Fatal(err)
	}
	slug, _, _ := strings.Cut(host, ".")
	if err := provision.CreateRecord(ctx, store, provision.Record{Schema: 1, Host: host, Slug: slug, App: "shop", Account: sqid,
		Region: "ie", Channel: "stable", CreatedAt: now.Add(-24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	seed, pubB64, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	priv, err := release.ParseSigningKey(seed, "test")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := release.ParsePublicKey(pubB64, "test")
	if err != nil {
		t.Fatal(err)
	}
	return sqid, priv, pub
}

// TestPreClaimAllowClosesWhenAStoreOutageOutlastsTheRecord is Astra plan
// R1-3 through the agent's real converge: provision.Reconcile writes the
// row from a policy the release key signed, the store then fails every
// policy read, and once the clock passes SignedAt + apppolicy.Lifetime
// root's source closes the allow from the row alone, whether or not the
// agent ever runs again.
func TestPreClaimAllowClosesWhenAStoreOutageOutlastsTheRecord(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg, dd := egressRegistry(t)
	store := &failingPolicyStore{DirStore: release.NewDirStore(t.TempDir())}
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	const host = "shop-a.example.com"
	sqid, priv, pub := seedShopInstance(t, store, host, clock.Now())
	signedAt := clock.Now()
	if err := apppolicy.PutIfMatch(ctx, store, priv, apppolicy.Policy{V: 1, Account: sqid, App: "shop", Revision: 1,
		SignedAt: signedAt, EgressAllow: []string{"10.0.5.20"}}, ""); err != nil {
		t.Fatal(err)
	}
	cfg := provision.ReconcileConfig{Region: "ie", DataDir: dd, ReleasePub: pub, Now: clock.Now,
		Layout: func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
	reconcile := func() {
		t.Helper()
		if err := provision.Reconcile(ctx, store, reg, cfg); err != nil {
			t.Fatal(err)
		}
	}
	reconcile()
	rt, err := reg.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("the converge minted no row: %v", err)
	}
	if want := unixText(signedAt.Add(apppolicy.Lifetime)); rt.EgressAllow != "10.0.5.20" || rt.PolicyExpiresAt != want {
		t.Fatalf("converged row: egress %q expires %q, want %q %q", rt.EgressAllow, rt.PolicyExpiresAt, "10.0.5.20", want)
	}
	src := testEgressSource(t, dd, clock.Now)
	wantPolicy(t, readPolicy(t, src, host), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})

	// The outage: the agent's passes keep the row while its expiry is ahead.
	store.fail.Store(true)
	clock.Set(signedAt.Add(apppolicy.Lifetime - time.Hour))
	reconcile()
	wantPolicy(t, readPolicy(t, src, host), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})

	// The outage outlasts the record, and the agent has not run since.
	clock.Set(signedAt.Add(apppolicy.Lifetime + time.Second))
	wantExpired := instancectl.EgressPolicy{Closed: instancectl.EgressExpired,
		Detail: "the policy expired at " + signedAt.Add(apppolicy.Lifetime).UTC().Format(time.RFC3339)}
	wantPolicy(t, readPolicy(t, src, host), wantExpired)
	wantPolicy(t, readPolicy(t, testEgressSource(t, dd, clock.Now), host), wantExpired)

	// When the agent does run, it clears the row: still no allow.
	reconcile()
	wantPolicy(t, readPolicy(t, src, host), instancectl.EgressPolicy{})
}

func TestRegistryEgressHostsListsTheRows(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	upsertRows(t, reg, nestedRow(dd, "shop-b.example.com"), nestedRow(dd, "shop-a.example.com"),
		registry.Route{Host: "worker.example.com", Kind: "sidecar", App: "shop"})
	hosts, err := registryEgressHosts(dd)()
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(hosts)
	if want := []string{"shop-a.example.com", "shop-b.example.com", "worker.example.com"}; !slices.Equal(hosts, want) {
		t.Fatalf("hosts = %v, want %v", hosts, want)
	}
	if _, err := registryEgressHosts(filepath.Join(dd, "missing"))(); err == nil {
		t.Fatal("no registry: no error")
	}
}

// fakeUnitShow answers the rail's batched show (railShowArgs) with
// services, the units running on the box, and `systemctl show -p User -p
// DynamicUser <unit>` from
// a table the test changes, and counts every call.
type fakeUnitShow struct {
	mu       sync.Mutex
	units    map[string]string // unit -> systemctl show's output; missing: an error
	services []string          // the batched show's blocks, in order
	failAll  bool              // the batched show fails
	calls    []string
}

func (f *fakeUnitShow) set(unit, out string) { f.mu.Lock(); f.units[unit] = out; f.mu.Unlock() }

func (f *fakeUnitShow) run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, strings.Join(args, " "))
	if slices.Equal(args, railShowArgs) {
		if f.failAll {
			return "Failed to connect to bus: No such file or directory\n", errors.New("exit status 1")
		}
		return strings.Join(f.services, "\n\n"), nil
	}
	if len(args) != 6 || args[0] != "show" || args[1] != "-p" || args[2] != "User" || args[3] != "-p" || args[4] != "DynamicUser" {
		return "", errors.New("unexpected systemctl call")
	}
	out, ok := f.units[args[5]]
	if !ok {
		return "Failed to connect to bus: No such file or directory\n", errors.New("exit status 1")
	}
	return out, nil
}

// fakeUsers is a user database: carlos (the agent) is 1001, alias is
// another name for 1001, console is 1002; broken cannot be read; every
// other name does not exist.
func fakeUsers(name string) (string, bool, error) {
	switch name {
	case "carlos", "alias":
		return "1001", true, nil
	case "console":
		return "1002", true, nil
	case "broken":
		return "", false, errors.New("nss: timed out")
	}
	return "", false, nil
}

func TestUnitRunsAsAgent(t *testing.T) {
	t.Parallel()
	f := &fakeUnitShow{units: map[string]string{
		"agent.service":         "User=carlos\nDynamicUser=no\n",
		"dynamic.service":       "User=carlos\nDynamicUser=yes\n",
		"alias.service":         "User=alias\nDynamicUser=no\n",
		"alias-dynamic.service": "User=alias\nDynamicUser=yes\n",
		"uid.service":           "User=1001\nDynamicUser=no\n",
		"uid-dynamic.service":   "User=1001\nDynamicUser=yes\n",
		"otheruid.service":      "User=1002\nDynamicUser=no\n",
		"console.service":       "User=console\nDynamicUser=no\n",
		"fresh.service":         "User=\nDynamicUser=yes\n",
		"fresh-named.service":   "User=shop-worker\nDynamicUser=yes\n",
		"ghost.service":         "User=shop-worker\nDynamicUser=no\n",
		"broken.service":        "User=broken\nDynamicUser=yes\n",
		"root.service":          "User=\nDynamicUser=no\n",
		"odd.service":           "User=carlos\nDynamicUser=maybe\n",
		"short.service":         "DynamicUser=no\n",
		"junk.service":          "Unit console.service could not be found.\n",
	}}
	for _, tc := range []struct {
		unit    string
		asAgent bool
		err     bool
	}{
		{"agent.service", true, false},
		// systemd reuses an existing static user even with DynamicUser=yes:
		// User=carlos runs as the agent's user either way.
		{"dynamic.service", true, false},
		{"alias.service", true, false},
		{"alias-dynamic.service", true, false},
		{"uid.service", true, false},
		{"uid-dynamic.service", true, false},
		{"otheruid.service", false, false},
		{"console.service", false, false},
		{"fresh.service", false, false},       // a fresh dynamic user
		{"fresh-named.service", false, false}, // no static account: systemd allocates one
		{"ghost.service", false, true},        // no such account, DynamicUser=no
		{"broken.service", false, true},
		{"root.service", false, false},
		{"odd.service", false, true},
		{"short.service", false, true},
		{"junk.service", false, true},
		{"missing.service", false, true},
	} {
		asAgent, err := unitRunsAsAgent(context.Background(), f.run, fakeUsers, tc.unit)
		if asAgent != tc.asAgent || (err != nil) != tc.err {
			t.Errorf("%s: as agent %v, err %v; want %v, error %v", tc.unit, asAgent, err, tc.asAgent, tc.err)
		}
	}
	// Not a unit name: refused before systemctl is asked.
	f.calls = nil
	for _, bad := range []string{"", "--all", "a b.service", "../x.service"} {
		if _, err := unitRunsAsAgent(context.Background(), f.run, fakeUsers, bad); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if len(f.calls) != 0 {
		t.Fatalf("systemctl asked about a bad name: %q", f.calls)
	}
}

func TestRegistryEgressSourceUnitRows(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	upsertRows(t, reg, nestedRow(dd, "shop-a.example.com"),
		registry.Route{Host: "app.example.com", Kind: "instance", App: "app", Hibernate: true, Socket: provision.NestedSocket("app.example.com"),
			Backing: registry.BackingUnit, Unit: "carlos-app@app.example.com.service"},
		registry.Route{Host: "console.example.com", Kind: "instance", App: "console", Addr: "127.0.0.1:8090", Backing: registry.BackingUnit, Unit: "console.service"})
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20", unixText(clock.Now().Add(time.Hour)))
	f := &fakeUnitShow{units: map[string]string{
		"carlos-app@app.example.com.service": "User=\nDynamicUser=yes\n",
		"console.service":                    "User=console\nDynamicUser=no\n",
	}}
	src := testRegistrySource(t, dd, clock.Now, f).read

	// A carlos-app@ tenant and a console unit run as another user: the allow.
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})

	// The console's unit run as the agent's user: closed.
	f.set("console.service", "User=carlos\nDynamicUser=no\n")
	got := readPolicy(t, src, "shop-a.example.com")
	if got.Closed != instancectl.EgressNotNested || !strings.Contains(got.Detail, "console.example.com runs as console.service, which runs as the agent's user") {
		t.Fatalf("a unit run as the agent's user: %+v", got)
	}

	// Its user cannot be read: closed.
	f.mu.Lock()
	delete(f.units, "console.service")
	f.mu.Unlock()
	got = readPolicy(t, src, "shop-a.example.com")
	if got.Closed != instancectl.EgressNotNested || !strings.Contains(got.Detail, "whose user could not be read") {
		t.Fatalf("a unit whose user cannot be read: %+v", got)
	}

	// A tunnel-served, an addr-only and a static row do not block.
	f.set("console.service", "User=console\nDynamicUser=no\n")
	tunnel := nestedRow(dd, "tun.example.com")
	upsertRows(t, reg, tunnel,
		registry.Route{Host: "tcp.example.com", Kind: "instance", App: "tcp", Addr: "127.0.0.1:9000"},
		registry.Route{Host: "files.example.com", Kind: "static", App: "files"})
	if err := reg.SetTunnel("tun.example.com", "fleet/pi"); err != nil {
		t.Fatal(err)
	}
	wantPolicy(t, readPolicy(t, src, "shop-a.example.com"), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})
}

// egressCountingStore records every request a store answers, by key or
// prefix, so a test can pin that nothing under control/app-policy/ is read.
type egressCountingStore struct {
	release.Store
	mu   sync.Mutex
	seen []string
}

func (s *egressCountingStore) note(op, key string) {
	s.mu.Lock()
	s.seen = append(s.seen, op+" "+key)
	s.mu.Unlock()
}

// under is every request whose key or prefix starts with prefix.
func (s *egressCountingStore) under(prefix string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []string
	for _, r := range s.seen {
		if _, key, _ := strings.Cut(r, " "); strings.HasPrefix(key, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func (s *egressCountingStore) total() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.seen) }

func (s *egressCountingStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.note("GET", key)
	return s.Store.Get(ctx, key)
}

func (s *egressCountingStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	s.note("PUT", key)
	return s.Store.Put(ctx, key, body, ifMatch)
}

func (s *egressCountingStore) List(ctx context.Context, prefix string) ([]string, error) {
	s.note("LIST", prefix)
	return s.Store.List(ctx, prefix)
}

func (s *egressCountingStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.note("LIST", prefix)
	return s.Store.ListDirs(ctx, prefix)
}

func (s *egressCountingStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	s.note("LIST", prefix)
	l, ok := s.Store.(interface {
		ListETags(context.Context, string) ([]release.KeyETag, error)
	})
	if !ok {
		return nil, errors.New("the wrapped store does not list ETags")
	}
	return l.ListETags(ctx, prefix)
}

func (s *egressCountingStore) Delete(ctx context.Context, key string) error {
	s.note("DELETE", key)
	return s.Store.Delete(ctx, key)
}

// TestClaimsEgressSourceClosesEveryHost: under claims (ruling 9) every
// host is closed under_claims with the one detail, whatever the registry
// row or the store's signed policy say. The source takes neither: a
// counting store holding a policy and a registry row carrying an allow sit
// beside it, and after 100 reads neither was touched.
func TestClaimsEgressSourceClosesEveryHost(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	reg, dd := egressRegistry(t)
	const host = "shop-a.example.com"
	upsertRows(t, reg, nestedRow(dd, host))
	setAllow(t, reg, host, "10.0.5.20", unixText(time.Now().Add(time.Hour)))
	store := &egressCountingStore{Store: release.NewDirStore(t.TempDir())}
	_, priv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := apppolicy.PutIfMatch(ctx, store.Store, priv, apppolicy.Policy{V: 1, Account: "abc", App: "shop", Revision: 1,
		SignedAt: time.Now(), EgressAllow: []string{"10.0.5.20"}}, ""); err != nil {
		t.Fatal(err)
	}
	before := treeState(t, dd)

	src := claimsEgressSource()
	if e := claimsEgressAsserter(nil); !e.UnderClaims {
		t.Fatal("the claims asserter is not marked UnderClaims: an unnamed slice's reset would nudge claim units")
	}
	if e := newEgressAsserter(src, nil); e.UnderClaims {
		t.Fatal("the pre-claim asserter is marked UnderClaims")
	}
	want := instancectl.EgressPolicy{Closed: instancectl.EgressUnderClaims, Detail: claimsEgressDetail}
	hosts := []string{host, "shop-b.example.com", "nowhere.example.com"}
	for i := range 100 {
		wantPolicy(t, readPolicy(t, src, hosts[i%len(hosts)]), want)
	}
	if claimsEgressDetail != "host claims are on, so this box did not apply the allow" {
		t.Fatalf("detail = %q", claimsEgressDetail)
	}
	if n := store.total(); n != 0 {
		t.Fatalf("the claims source made %d store requests: %v", n, store.under(""))
	}
	if after := treeState(t, dd); !reflect.DeepEqual(before, after) {
		t.Fatalf("the registry's directory changed:\nbefore %v\nafter  %v", before, after)
	}
}

// TestEgressAssertersKeepOwedChangesUnderRun pins final review F1's
// wiring: root's asserters, pre-claim and under claims, keep what a slice
// owes its running services in instancectl.EgressDueDir, in root's
// control directory under /run, so a control service that exits between
// a slice write and the per-unit step leaves it for the next one.
func TestEgressAssertersKeepOwedChangesUnderRun(t *testing.T) {
	t.Parallel()
	if want := "/run/carlos-control/egress-due"; instancectl.EgressDueDir != want {
		t.Fatalf("EgressDueDir = %q, want %q", instancectl.EgressDueDir, want)
	}
	for name, e := range map[string]*instancectl.EgressAsserter{
		"pre-claim":    newEgressAsserter(claimsEgressSource(), nil),
		"under claims": claimsEgressAsserter(nil),
	} {
		if e.DueDir != instancectl.EgressDueDir {
			t.Errorf("%s: DueDir = %q, want %q", name, e.DueDir, instancectl.EgressDueDir)
		}
	}
}

// TestRegistryEgressSourceCarriesTheRowTenant: every answer about a row
// carries the row's account and app (final review F3), so root's report
// can be told from one about an earlier holder of the host name; a host
// with no row carries none, and so does the claims source, which reads no
// row.
func TestRegistryEgressSourceCarriesTheRowTenant(t *testing.T) {
	t.Parallel()
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 25, 9, 0, 0, 0, time.UTC)}
	row := func(host string) registry.Route {
		rt := nestedRow(dd, host)
		rt.Account, rt.App = "abc", "shop"
		return rt
	}
	upsertRows(t, reg, row("shop-a.example.com"), row("shop-b.example.com"), row("shop-c.example.com"))
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20", unixText(clock.Now().Add(time.Hour)))
	setAllow(t, reg, "shop-c.example.com", "10.0.5.20", unixText(clock.Now().Add(-time.Hour)))
	src := testEgressSource(t, dd, clock.Now)
	tenant := func(step string, p instancectl.EgressPolicy, account, app string) {
		t.Helper()
		if p.Account != account || p.App != app {
			t.Fatalf("%s: %+v carries tenant %q/%q, want %q/%q", step, p, p.Account, p.App, account, app)
		}
	}
	tenant("an allow", readPolicy(t, src, "shop-a.example.com"), "abc", "shop")
	tenant("no allow", readPolicy(t, src, "shop-b.example.com"), "abc", "shop")
	tenant("expired", readPolicy(t, src, "shop-c.example.com"), "abc", "shop")
	tenant("no row", readPolicy(t, src, "gone.example.com"), "", "")
	upsertRows(t, reg, flatRow(dd, "old.example.com"))
	p := readPolicy(t, src, "shop-a.example.com")
	if p.Closed != instancectl.EgressNotNested {
		t.Fatalf("fixture: %+v, want not nested", p)
	}
	tenant("not nested", p, "abc", "shop")
	tenant("under claims", readPolicy(t, claimsEgressSource(), "shop-a.example.com"), "", "")
}

// #433: at the upgrade to region HA P1a root named slices from the
// registry before the new agent's migration added routes.ha, and logged
// "egress: naming slices: ... no such column: ha". Root's reads (the
// slice names and the allow source) work on a registry the old agent
// left, without the column.
func TestRootEgressReadsARegistryWithoutTheHAColumn(t *testing.T) {
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 10, 26, 21, 30, 0, 0, time.UTC)}
	upsertRows(t, reg, nestedRow(dd, "shop-a.example.com"), nestedRow(dd, "shop-b.example.com"))
	setAllow(t, reg, "shop-a.example.com", "10.0.5.20", unixText(clock.Now().Add(time.Hour)))
	db, err := sql.Open("sqlite", reg.Path())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TRIGGER IF EXISTS ha_route_update`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`ALTER TABLE routes DROP COLUMN ha`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	hosts, err := registryEgressHosts(dd)()
	if err != nil {
		t.Fatalf("naming slices without routes.ha: %v", err)
	}
	if want := []string{"shop-a.example.com", "shop-b.example.com"}; !reflect.DeepEqual(hosts, want) {
		t.Fatalf("hosts = %v, want %v", hosts, want)
	}
	wantPolicy(t, readPolicy(t, testEgressSource(t, dd, clock.Now), "shop-a.example.com"), instancectl.EgressPolicy{Allow: []string{"10.0.5.20"}})
}

func TestRegistryEgressSourceRefusesFormerDemo(t *testing.T) {
	for _, marker := range []registry.Route{{DemoID: "id"}, {DemoHost: "shop.example.com"}, {DemoLifetime: "life"}, {DemoExpiresAt: 1}} {
		marker.Host = "shop.example.com"
		reads := 0
		src := newRegistrySource(t.TempDir(), time.Now, func() ([]registry.Route, error) {
			reads++
			return []registry.Route{marker}, nil
		}, func(context.Context, ...string) (string, error) {
			t.Fatal("demo row reached systemd rail")
			return "", nil
		})
		pol, err := src.read(t.Context(), marker.Host)
		if err != nil || pol.Closed != "DEMO-POLICY" || len(pol.Allow) != 0 || reads != 1 {
			t.Fatalf("policy=%+v err=%v registry reads=%d", pol, err, reads)
		}
	}
}

// TestRegistryPrefixColumnReachesTheSliceExactly is #1357's production
// wiring: a registry egress column holding a prefix and a single goes
// through root's real source (registryEgressSource) into root's asserter
// (newEgressAsserter), which writes exactly those two prefixes, with only
// systemctl, the box's addresses and the cgroup tree faked.
func TestRegistryPrefixColumnReachesTheSliceExactly(t *testing.T) {
	t.Parallel()
	const host = "shop-a.example.com"
	reg, dd := egressRegistry(t)
	clock := &testClock{now: time.Date(2026, 11, 22, 9, 0, 0, 0, time.UTC)}
	upsertRows(t, reg, nestedRow(dd, host))
	setAllow(t, reg, host, "10.0.64.0/20 10.0.5.20", unixText(clock.Now().Add(time.Hour)))

	var mu sync.Mutex
	var sets []string
	held := ""
	slice := instancectl.SliceName(host)
	e := newEgressAsserter(testEgressSource(t, dd, clock.Now), nil)
	e.Systemctl = func(_ context.Context, args ...string) (string, error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case len(args) == 5 && args[0] == "show" && args[4] == slice:
			return held + "\n", nil
		case len(args) == 5 && args[0] == "show":
			return "\n", nil // the parent holds nothing
		case len(args) >= 4 && args[0] == "set-property" && args[2] == slice:
			sets = append(sets, strings.Join(args, " "))
			held = strings.TrimPrefix(args[len(args)-1], "IPAddressAllow=")
			return "", nil
		}
		return "", errors.New("unexpected call: " + strings.Join(args, " "))
	}
	e.LocalAddrs = func() ([]netip.Prefix, error) { return []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, nil }
	e.CgroupRoot = t.TempDir()
	e.Logf = func(string, ...any) {}
	e.DueDir = ""

	if err := e.Assert(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	want := []string{"set-property --runtime " + slice + " IPAddressAllow= IPAddressAllow=10.0.5.20/32 10.0.64.0/20"}
	if !slices.Equal(sets, want) {
		t.Fatalf("writes = %q, want %q", sets, want)
	}
	if rep := e.Reports()[host]; rep.State != "" || !slices.Equal(rep.Allowed, []string{"10.0.5.20", "10.0.64.0/20"}) {
		t.Fatalf("report = %+v, want both in force", rep)
	}
	// Asserted again: in force as read back, nothing written.
	if err := e.Assert(context.Background(), host); err != nil {
		t.Fatal(err)
	}
	if len(sets) != 1 {
		t.Fatalf("writes = %q, want the one write", sets)
	}
}
