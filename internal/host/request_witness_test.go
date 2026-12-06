package host

// Request witnesses (S3 polling part 3 spec §3.3): each bulk reader the box
// runs is driven once cold and once warm with nothing written in between, on
// a counting DirStore shaped like the bucket, and the warm call's S3 requests
// are pinned per operation and key class. The pins are today's counts: later
// work may only lower them, and a new bulk caller fails here first.

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/release/requestwitness"
	"github.com/carlosframework/platform/internal/status"
)

// bucketShapedDirStore is a DirStore that says its ListDirs answers in the
// bucket's shape, as the S3 store does, so the record walks take
// production's per-account, per-app listing path (provision's
// listAppSubtree, the record view's walk). Embedding the concrete store
// keeps every optional interface DirStore implements. Its witness reads the
// store's request counts and the ListDirs prefixes (requestwitness).
type bucketShapedDirStore struct {
	*release.DirStore
	wit *requestwitness.Witness
}

// newBucketShapedDirStore counts d's requests and wraps it.
func newBucketShapedDirStore(d *release.DirStore) *bucketShapedDirStore {
	d.Requests = &release.RequestCounter{}
	return &bucketShapedDirStore{DirStore: d, wit: requestwitness.New(d.Requests)}
}

func (s *bucketShapedDirStore) BucketShapedListDirs() bool { return true }

func (s *bucketShapedDirStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	s.wit.NoteDirs(prefix)
	return s.DirStore.ListDirs(ctx, prefix)
}

// witnessWorld is the witness fixture: 4 accounts of 5 apps each, 2
// instance records per app (40 hosts) with live slots, an instance
// catch-all on the first app of each account (so its 2 hosts share a
// label), a retention record on every app, and 2 boxes publishing status,
// edges files, metrics chunks and alerts. The store has the change index
// on and counts requests; nothing written here is counted.
type witnessWorld struct {
	s      *bucketShapedDirStore
	root   string // the DirStore's root
	accts  []string
	apps   [][2]string // account, app
	hosts  []string
	now    time.Time
	region string // every fixture record's region ("" by default)
}

func newWitnessWorld(t *testing.T) *witnessWorld {
	t.Helper()
	return newWitnessWorldIn(t, "", 0)
}

// newWitnessWorldIn is the witness fixture with its records in region,
// plus remote records in another region, in apps of their own, that no
// box row names (two per app, spread over the accounts).
func newWitnessWorldIn(t *testing.T, region string, remote int) *witnessWorld {
	t.Helper()
	t.Setenv("CARLOS_HOST_CLAIM", "") // claims off: the appconfig and provision guards read the process env
	root := t.TempDir()
	d := release.NewDirStore(root)
	d.EnableChangeIndex()
	w := &witnessWorld{s: newBucketShapedDirStore(d), root: root, now: time.Now().UTC(), region: region}
	ctx := context.Background()
	for i := range 4 {
		id := int64(i + 1)
		acct := domains.Sqid(id)
		w.accts = append(w.accts, acct)
		w.putJSON(t, domains.AccountManifestKey(acct), domains.AccountManifest{ID: id, Sqid: acct, Name: "witness", CreatedAt: w.now})
		for j := range 5 {
			app := fmt.Sprintf("app%02d", i*5+j+1)
			w.apps = append(w.apps, [2]string{acct, app})
			if err := provision.PutManifest(ctx, w.s, acct, app, provision.Manifest{Schema: 1, App: app, Domain: app + ".example.net"}); err != nil {
				t.Fatal(err)
			}
			if err := release.SetRetention(ctx, w.s, acct, app, 20, "witness", w.now); err != nil {
				t.Fatal(err)
			}
			for _, tld := range []string{"net", "org"} {
				w.record(t, acct, app, "web."+app+".example."+tld)
			}
			if j == 0 {
				w.putJSON(t, domains.ClaimKey(app+".example.com"), domains.Claim{Schema: 1, Host: app + ".example.com", Account: acct, App: app})
				w.putJSON(t, domains.ClaimKey("*."+app+".example.com"), domains.Claim{Schema: 1, Host: "*." + app + ".example.com", Account: acct, App: app, Instances: true})
			}
		}
	}
	for i, tld := range []string{"net", "org"} {
		w.box(t, "box-"+tld, fmt.Sprintf("203.0.113.%d", i+1), "."+tld)
	}
	for i := range remote {
		acct, app := w.accts[(i/2)%len(w.accts)], fmt.Sprintf("far%02d", i/2+1)
		host := fmt.Sprintf("web%d.%s.example.net", i%2, app)
		w.recordIn(t, acct, app, host, "region-remote")
	}
	settleObjects(t, root, w.now.Add(-time.Hour))
	w.s.wit.Reset()
	return w
}

// settleObjects stamps every object under root with mod, as a deployment's
// objects are long settled: a reader that trusts only a settled stamp (the
// claim cache's modSettle) then reads warm as it does in production,
// whatever the test's own timing.
func settleObjects(t *testing.T, root string, mod time.Time) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		return os.Chtimes(p, mod, mod)
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (w *witnessWorld) putJSON(t *testing.T, key string, v any) {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.s.Put(context.Background(), key, body, ""); err != nil {
		t.Fatal(err)
	}
}

// record writes host's instance record at incarnation 1 and its live slot.
func (w *witnessWorld) record(t *testing.T, acct, app, host string) {
	t.Helper()
	w.recordIn(t, acct, app, host, w.region)
	w.hosts = append(w.hosts, host)
}

// recordIn writes host's record in region and its live slot; the host is
// not one of the box's (w.hosts).
func (w *witnessWorld) recordIn(t *testing.T, acct, app, host, region string) {
	t.Helper()
	ctx := context.Background()
	rec := provision.Record{Schema: 1, Host: host, Slug: strings.SplitN(host, ".", 2)[0], Account: acct, App: app,
		Region: region, Channel: "stable", CreatedAt: w.now, Incarnation: 1}
	if err := provision.CreateRecord(ctx, w.s, rec); err != nil {
		t.Fatal(err)
	}
	slot := provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: acct, App: app}
	if _, err := provision.WriteHostIncarnation(ctx, w.s, host, slot, ""); err != nil {
		t.Fatal(err)
	}
}

// box publishes box's status, naming the build state of every fixture
// host ending in suffix (the hosts it runs), its edges file, the last three
// hours' metrics chunks and its alert state.
func (w *witnessWorld) box(t *testing.T, box, eip, suffix string) {
	t.Helper()
	ctx := context.Background()
	pins := map[string]status.BuildStatePins{}
	for i, h := range w.hosts {
		if strings.HasSuffix(h, suffix) {
			a := w.apps[i/2]
			pins[h] = status.BuildStatePins{Account: a[0], App: a[1], Complete: true}
		}
	}
	if err := status.WriteBox(ctx, w.s, status.Box{GeneratedAt: w.now, Label: box, Metrics: &status.BoxMetrics{BuildStates: pins}}); err != nil {
		t.Fatal(err)
	}
	// The edges file as a box at the lifetimes floor publishes it.
	w.putJSON(t, edgesfile.Key(box), map[string]any{"v": 1, "box": box, "eip": eip, "hosts": map[string]any{}, "capabilities": []string{"lifetimes-1"}})
	for h := range 3 {
		hour := metrics.HourOf(w.now.Add(-time.Duration(h) * time.Hour))
		if err := metrics.WriteRaw(ctx, w.s, metrics.RawChunk{V: 1, Box: box, Hour: hour,
			Samples: []metrics.Sample{{At: w.now.Add(-time.Duration(h) * time.Hour)}}}); err != nil {
			t.Fatal(err)
		}
	}
	w.putJSON(t, metrics.AlertKey(box), metrics.AlertState{V: 1, Box: box, UpdatedAt: w.now, Rules: map[string]metrics.RuleState{}})
}

// witnessArm arms the change index over the world's store, as RunAgent
// does (armView), and returns the box's claims-off judge and a pass config
// as the provisioning loops build it (ciReconcileConfig).
func witnessArm(t *testing.T, w *witnessWorld) (*provision.LifetimeJudge, provision.ReconcileConfig) {
	t.Helper()
	armView(t, w.s)
	judge := newBoxJudge(func(string) string { return "" })
	if judge == nil {
		t.Fatal("fixture: a claims-off box has no judge")
	}
	cfg := ciReconcileConfig(t)
	cfg.Judge = judge
	return judge, cfg
}

// witnessRoutes runs one reconcile so the registry holds every fixture
// host's route, as a box's would; nothing it reads is counted.
func witnessRoutes(t *testing.T, w *witnessWorld, reg *registry.Registry, cfg provision.ReconcileConfig) {
	t.Helper()
	if err := reconcileSerialized(context.Background(), w.s, reg, cfg); err != nil {
		t.Fatal(err)
	}
	for _, h := range w.hosts {
		if rt, err := reg.Get(h); err != nil || rt == nil {
			t.Fatalf("fixture: no route for %s after the reconcile: %v", h, err)
		}
	}
	w.s.wit.Reset()
}

// witnessColdWarm runs call cold, checks the bucket-shaped walk when walks
// is set, then runs it warm and returns the warm counts.
func witnessColdWarm(t *testing.T, w *witnessWorld, walks bool, call func()) map[string]int {
	t.Helper()
	if !release.HasBucketListDirs(w.s) {
		t.Fatal("fixture: the store does not say it is bucket-shaped")
	}
	w.s.wit.Reset()
	call()
	if walks {
		w.s.wit.RequireBucketWalk(t, w.accts, 0)
	}
	w.s.wit.Reset()
	call()
	return w.s.wit.Counts()
}

// One reconcile through the agent's own entry (reconcileSerialized: the
// record scan over the record view, judged), then the moves pass, whose
// idle check lists the view's records under the judge (movesIdle).
func TestRequestWitnessReconcileAndMovesIdle(t *testing.T) {
	w := newWitnessWorld(t)
	judge, cfg := witnessArm(t, w)
	reg := restartTestRegistry(t)
	mw := newMovesWorker(moveCfg{Judge: judge})
	ctx := context.Background()

	got := witnessColdWarm(t, w, true, func() {
		if err := reconcileSerialized(ctx, w.s, reg, cfg); err != nil {
			t.Fatal(err)
		}
	})
	requestwitness.Require(t, "reconcile", got, map[string]int{
		"GetObject control": 1,  // the change index poll
		"GetObject slots":   40, // baseline 2026-11-27; part 4 lowers slots
	})

	got = witnessColdWarm(t, w, true, func() {
		if err := movesPass(ctx, w.s, mw); err != nil {
			t.Fatal(err)
		}
	})
	if !mw.walkedIdle {
		t.Fatal("fixture: the moves pass found move work")
	}
	requestwitness.Require(t, "moves idle", got, map[string]int{
		"GetObject control": 1, // the change index poll
		// No fixture record carries a move, so the idle check judges none
		// (movesIdleSelector, part 4); the baseline 2026-11-27 was 40.
	})
}

// A regional box (S3 polling part 4, spec §3.1): the witness fixture's 40
// records in the box's region and 20 more in another region, in apps of
// their own, with no row here. The agent's pass judges the box's own
// records only: warm slot GETs fall from 60 to 40. (Every record of the
// fixture above is local, so its reconcile pin stays 40.)
func TestRequestWitnessReconcileRegionalBox(t *testing.T) {
	w := newWitnessWorldIn(t, "region-a", 20)
	_, cfg := witnessArm(t, w)
	cfg.Region = "region-a"
	reg := restartTestRegistry(t)
	ctx := context.Background()

	got := witnessColdWarm(t, w, true, func() {
		if err := reconcileSerialized(ctx, w.s, reg, cfg); err != nil {
			t.Fatal(err)
		}
	})
	requestwitness.Require(t, "reconcile, regional box", got, map[string]int{
		"GetObject control": 1,  // the change index poll
		"GetObject slots":   40, // the box's own records; today 60
	})
	for _, h := range w.hosts {
		if rt, err := reg.Get(h); err != nil || rt == nil {
			t.Fatalf("no route for %s: %v", h, err)
		}
	}
}

// The steering pass reads the edges files and the steered records through
// the record view (steeringPass); converge is a no-op here.
func TestRequestWitnessSteering(t *testing.T) {
	w := newWitnessWorld(t)
	judge, _ := witnessArm(t, w)
	ctx := provision.WithLifetimes(context.Background(), judge)
	got := witnessColdWarm(t, w, true, func() {
		if err := steeringPass(ctx, w.s, func(context.Context, []registry.Route, [][]byte) error { return nil }); err != nil {
			t.Fatal(err)
		}
	})
	requestwitness.Require(t, "steering", got, map[string]int{
		"GetObject control":     3,  // the change index poll and 2 edges files
		"ListObjectsV2 control": 1,  // control/edges/
		"GetObject slots":       40, // baseline 2026-11-27; part 4 lowers slots
	})
}

// The retention pass, under the box's judge as retentionLoop runs it, over
// a registry holding every fixture host's route. It reads the box reports
// from the deployment store (a deployment with no separate status bucket).
func TestRequestWitnessRetention(t *testing.T) {
	w := newWitnessWorld(t)
	judge, cfg := witnessArm(t, w)
	reg := restartTestRegistry(t)
	witnessRoutes(t, w, reg, cfg)
	pub, _, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	ctx := provision.WithLifetimes(context.Background(), judge)
	reports := &boxReports{status: w.s}
	// The retention pass lists records per app (appRecords), never by
	// account, and only for an app with a version it could prune.
	got := witnessColdWarm(t, w, false, func() {
		if err := retentionPass(ctx, w.s, reports, pub, reg); err != nil {
			t.Fatal(err)
		}
	})
	// No app has a version to prune (none is shipped), so no app's records,
	// and so no slot, are read (S3 polling part 4, Task 8): the instances/
	// listings and record GETs left the apps rows, and the slot row went
	// from 40 to 0 (re-measured 2026-12-01).
	requestwitness.Require(t, "retention", got, map[string]int{
		"ListObjectsV2 other": 2,  // status/boxes/ and fleets/
		"GetObject other":     2,  // 2 box reports
		"ListObjectsV2 apps":  60, // each app's releases/, channels/ and tags/ (was 80 with instances/)
		"GetObject apps":      20, // each app's retention record (was 60 with 2 instance records)
	})
}

// The alias pass (aliasPassReporting, as the fast converge loop runs it):
// each instance catch-all counts its app's labels, and a label two hosts
// share is judged host by host (domains.InstanceLabelCountsJudged).
func TestRequestWitnessAliasLabelCounts(t *testing.T) {
	w := newWitnessWorld(t)
	judge, cfg := witnessArm(t, w)
	reg := restartTestRegistry(t)
	witnessRoutes(t, w, reg, cfg)
	ctx := provision.WithLifetimes(context.Background(), judge)
	cache := &domains.ClaimCache{}
	auth := newAssetAuthority(time.Now)
	// The alias pass lists each catch-all app's records, never by account.
	got := witnessColdWarm(t, w, false, func() {
		if err := aliasPassReporting(ctx, w.s, reg, cache, auth, ""); err != nil {
			t.Fatal(err)
		}
	})
	requestwitness.Require(t, "alias label counts", got, map[string]int{
		"ListObjectsV2 other":   2, // status/boxes/ and domains/ (claims unchanged: no GET)
		"GetObject other":       2, // 2 box reports
		"ListObjectsV2 control": 1, // control/edges/
		"GetObject control":     2, // 2 edges files
		"ListObjectsV2 apps":    4, // each catch-all app's instances/
		"GetObject apps":        8, // the 2 records behind each shared label
		"GetObject slots":       8, // baseline 2026-11-27; part 4 lowers slots
	})
}

// topWitnessStore is the bucket-shaped store with the S3 store's ListTop
// (release.TopLister): one delimited ListObjectsV2 per call, counted through
// the DirStore's own ListDirs and answered as S3 would.
type topWitnessStore struct {
	*bucketShapedDirStore
	root string
}

func (s *topWitnessStore) ListTop(ctx context.Context, prefix string) (files, dirs []string, err error) {
	if _, err := s.DirStore.ListDirs(ctx, prefix); err != nil {
		return nil, nil, err
	}
	return requestwitness.TopLevel(s.root, prefix)
}

// The domains reconcile, armed as domainsLoop arms it (armDomainsIndex):
// cold, one flat apps/ walk (the build); warm and idle, no apps/ listing;
// one moved app, at most 2 listings. Disarmed, the flat walk every pass.
func TestRequestWitnessDomainsReconcile(t *testing.T) {
	w := newWitnessWorld(t)
	armView(t, w.s)
	ctx := context.Background()
	s := &topWitnessStore{bucketShapedDirStore: w.s, root: w.root}
	reg := restartTestRegistry(t)
	t.Setenv("CARLOS_CHANGE_INDEX", "read")
	cfg := domains.Config{AppsDomain: "oncarlos.test", Now: time.Now}
	armDomainsIndex(&cfg, os.Getenv)
	if cfg.Index == nil || cfg.Watch == nil {
		t.Fatal("armed, the domains pass has no app index")
	}
	// The agent's tick polls the watch before the domains loop's first pass.
	if _, err := armedChangeWatch.Load().Poll(ctx); err != nil {
		t.Fatal(err)
	}
	all, err := w.s.DirStore.List(ctx, "apps/")
	if err != nil || len(all) == 0 {
		t.Fatalf("fixture: apps/ = %d keys, %v", len(all), err)
	}
	pages := (len(all) + 999) / 1000
	pass := func(cfg domains.Config) map[string]int {
		t.Helper()
		w.s.wit.Reset()
		if err := domains.Reconcile(ctx, s, reg, cfg); err != nil {
			t.Fatal(err)
		}
		return w.s.wit.Counts()
	}
	unchanged := map[string]int{
		"GetObject control":      1, // the change index poll
		"ListObjectsV2 accounts": 1, // accounts/, as today
		"GetObject accounts":     4, // 4 account manifests, as today
	}

	cold := pass(cfg)
	if got := cold["ListObjectsV2 apps-flat"]; got == 0 || got != pages {
		t.Fatalf("cold: %d flat apps/ pages, want the fixture's %d", got, pages)
	}
	requestwitness.Require(t, "domains reconcile cold", cold, map[string]int{
		"GetObject control":       1,
		"ListObjectsV2 accounts":  1,
		"GetObject accounts":      4,
		"ListObjectsV2 apps-flat": pages, // the build
	})
	requestwitness.Require(t, "domains reconcile warm idle", pass(cfg), unchanged)

	a := w.apps[0]
	w.putJSON(t, "apps/"+a[0]+"/"+a[1]+"/channels/canary/beta.json", map[string]any{})
	moved := pass(cfg)
	if n := moved["ListObjectsV2 apps"]; n == 0 || n > 2 {
		t.Fatalf("one moved app: %d listings, want 1 or 2", n)
	}
	requestwitness.Require(t, "domains reconcile one moved app", moved, map[string]int{
		"GetObject control":      1,
		"ListObjectsV2 accounts": 1,
		"GetObject accounts":     4,
		"ListObjectsV2 apps":     2, // the app's one level, then its channels/canary/
	})
	requestwitness.Require(t, "domains reconcile warm idle again", pass(cfg), unchanged)

	t.Setenv("CARLOS_CHANGE_INDEX", "")
	flat := domains.Config{AppsDomain: "oncarlos.test", Now: time.Now}
	armDomainsIndex(&flat, os.Getenv)
	if flat.Index != nil {
		t.Fatal("disarmed, the domains pass has an app index")
	}
	for i := range 2 {
		got := pass(flat)
		if got["ListObjectsV2 apps-flat"] != pages || got["ListObjectsV2 apps"] != 0 {
			t.Fatalf("disarmed pass %d: %v, want the flat walk", i+1, got)
		}
	}
}
