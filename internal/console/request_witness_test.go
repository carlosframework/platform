package console

// Request witnesses (S3 polling part 3 spec §3.3): each bulk reader the
// console runs is driven once cold and once warm with nothing written in
// between, on a counting DirStore shaped like the bucket, and the warm
// call's S3 requests are pinned per operation and key class. The pins are
// today's counts: later work may only lower them, and a new bulk caller
// fails here first.

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
	"github.com/carlosframework/platform/internal/metrics"
	"github.com/carlosframework/platform/internal/provision"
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

// witnessFleet is the customer fleet the second account's apps are placed
// on, so the fleet inventory has records to read.
const witnessFleet = "pi"

// witnessWorld is the witness fixture: a claims-off console with lifetimes
// on and the record view armed, an operator's CLI token, and a bucket of 4
// accounts of 5 apps each (claimed in the console), 2 instance records per
// app (40 hosts) with live slots, the second account's apps placed on fleet
// pi, and 2 boxes publishing status, edges files, metrics chunks and
// alerts. The store has the change index on and counts requests; nothing
// written here is counted.
type witnessWorld struct {
	fx    *consoleFixture
	s     *bucketShapedDirStore
	accts []string
	apps  [][2]string // account, app
	now   time.Time
	token string // paul's CLI token: an operator, owner of the ops account
	root  string // the DirStore's directory, for bulk filler written uncounted
}

func newWitnessWorld(t *testing.T) *witnessWorld {
	t.Helper()
	clock := useLifetimesClock(t)
	root := t.TempDir()
	d := release.NewDirStore(root)
	d.EnableChangeIndex()
	s := newBucketShapedDirStore(d)
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Releases: s})
	w := &witnessWorld{fx: fx, s: s, now: time.Now().UTC(), root: root}
	if err := fx.st.SetOperator("paul@keymail.dev", true); err != nil {
		t.Fatal(err)
	}
	w.token = cliToken(t, fx, "paul@keymail.dev", "code-request-witness")
	for i, id := range []int64{OpsAccountID, 101, 102, 103} {
		acct := domains.Sqid(id)
		w.accts = append(w.accts, acct)
		if id != OpsAccountID {
			if err := fx.st.CreateAccount(id, acct, fmt.Sprintf("witness %d", i), "paul@keymail.dev", w.now); err != nil {
				t.Fatal(err)
			}
		}
		w.putJSON(t, domains.AccountManifestKey(acct), domains.AccountManifest{ID: id, Sqid: acct, Name: "witness", CreatedAt: w.now})
		for j := range 5 {
			app := fmt.Sprintf("app%02d", i*5+j+1)
			w.app(t, id, acct, app, i == 1)
		}
	}
	for i, tld := range []string{"net", "org"} {
		w.box(t, "box-"+tld, fmt.Sprintf("203.0.113.%d", i+1))
	}
	turnLifetimesOn(t, fx.srv, clock)
	fx.srv.SetRecordView(provision.NewRecordView(s, release.NewChangeWatch(s)))
	settleObjects(t, root, w.now.Add(-time.Hour))
	s.wit.Reset()
	return w
}

// app claims app in the console and writes its manifest and its two
// instance records, at incarnation 1 with live slots; onFleet places it,
// and them, on witnessFleet.
func (w *witnessWorld) app(t *testing.T, id int64, acct, app string, onFleet bool) {
	t.Helper()
	ctx := context.Background()
	if _, err := w.fx.st.CreateAppIn(id, app, "paul@keymail.dev", w.now); err != nil {
		t.Fatal(err)
	}
	region := ""
	if onFleet {
		region = "fleet/" + witnessFleet
		if err := w.fx.st.SetAppPlacement(id, app, region); err != nil {
			t.Fatal(err)
		}
	}
	w.apps = append(w.apps, [2]string{acct, app})
	if err := provision.PutManifest(ctx, w.s, acct, app, provision.Manifest{Schema: 1, App: app, Domain: app + ".example.net"}); err != nil {
		t.Fatal(err)
	}
	for _, tld := range []string{"net", "org"} {
		host := "web." + app + ".example." + tld
		rec := provision.Record{Schema: 1, Host: host, Slug: "web", Account: acct, App: app, Region: region,
			Channel: "stable", CreatedAt: w.now, Incarnation: 1}
		if err := provision.CreateRecord(ctx, w.s, rec); err != nil {
			t.Fatal(err)
		}
		slot := provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: acct, App: app}
		if _, err := provision.WriteHostIncarnation(ctx, w.s, host, slot, ""); err != nil {
			t.Fatal(err)
		}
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

// box publishes box's status, its edges file, the last three hours' metrics
// chunks and its alert state.
func (w *witnessWorld) box(t *testing.T, box, eip string) {
	t.Helper()
	ctx := context.Background()
	if err := status.WriteBox(ctx, w.s, status.Box{GeneratedAt: w.now, Label: box}); err != nil {
		t.Fatal(err)
	}
	// The edges file as a box at the lifetimes floor publishes it.
	w.putJSON(t, edgesfile.Key(box), map[string]any{"v": 1, "box": box, "eip": eip, "hosts": map[string]any{}, "capabilities": []string{"lifetimes-1"}})
	for h := range 3 {
		at := w.now.Add(-time.Duration(h) * time.Hour)
		if err := metrics.WriteRaw(ctx, w.s, metrics.RawChunk{V: 1, Box: box, Hour: metrics.HourOf(at),
			Samples: []metrics.Sample{{At: at}}}); err != nil {
			t.Fatal(err)
		}
	}
	w.putJSON(t, metrics.AlertKey(box), metrics.AlertState{V: 1, Box: box, UpdatedAt: w.now, Rules: map[string]metrics.RuleState{}})
}

// settleObjects stamps every object under root with mod, as a deployment's
// objects are long settled: a reader that trusts only a settled stamp then
// reads warm as it does in production, whatever the test's own timing.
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

// witnessColdWarm runs call cold, checks the bucket-shaped walk when walks
// is set, then runs it warm and returns the warm counts.
func witnessColdWarm(t *testing.T, w *witnessWorld, walks bool, call func()) map[string]int {
	t.Helper()
	if !release.HasBucketListDirs(w.fx.srv.cfg.Releases) {
		t.Fatal("fixture: the console's store does not say it is bucket-shaped")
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

// admitted runs read as one unit of record work: admitted (lifetimes on,
// so the context carries the console's judge, as a request's or a worker
// iteration's does) and ended when it returns.
func (w *witnessWorld) admitted(t *testing.T, name string, mutating bool, read func(context.Context)) {
	t.Helper()
	if !w.fx.srv.lifetimesIteration(context.Background(), name, mutating, false, read) {
		t.Fatalf("fixture: %s was not admitted", name)
	}
}

// get is a GET of path with the operator's token; anything but a 200 fails.
func (w *witnessWorld) get(t *testing.T, path string) {
	t.Helper()
	if code, _, body := rawReq(t, http.MethodGet, w.fx.ts.URL+path, w.token, ""); code != http.StatusOK {
		t.Fatalf("GET %s = %d:\n%s", path, code, body)
	}
}

// The run sweep's every-pass shape and its housekeeping shape (every 20th
// pass), as StartRunSweep runs them.
func TestRequestWitnessRunSweep(t *testing.T) {
	w := newWitnessWorld(t)
	now := w.now
	for _, c := range []struct {
		housekeeping bool
		want         map[string]int
	}{
		// Between housekeeping passes only records with a run or a session
		// marker are judged (part 4, Task 5): the fixture has none.
		{false, map[string]int{
			"GetObject control": 1, // the change index poll
		}},
		// Warm, a day's full orphan sweep has run (cold), so only apps with a
		// recent run start are listed: none here.
		{true, map[string]int{
			"GetObject control": 1,  // the change index poll
			"GetObject slots":   40, // a housekeeping pass judges every record
		}},
	} {
		got := witnessColdWarm(t, w, true, func() {
			// StartRunSweep's iteration.
			w.admitted(t, "run sweep", true, func(ctx context.Context) {
				_ = w.fx.srv.jobs.Run(ctx, "StartRunSweep", func(ctx context.Context) error {
					w.fx.srv.runSweepPass(ctx, now, c.housekeeping)
					return nil
				})
			})
		})
		requestwitness.Require(t, fmt.Sprintf("run sweep (housekeeping %v)", c.housekeeping), got, c.want)
		w.fx.srv.SetRecordView(provision.NewRecordView(w.s, release.NewChangeWatch(w.s))) // the next shape starts cold
	}
}

// The seeds pass with no snapshot anywhere and no record carrying a seed:
// it has nothing to sweep, so it judges no record and reads no slot (part
// 4, Task 6; the baseline 2026-11-27 was 40 slot GETs).
func TestRequestWitnessSeedSweep(t *testing.T) {
	w := newWitnessWorld(t)
	got := witnessColdWarm(t, w, true, func() { w.fx.srv.seedsIteration(context.Background()) })
	requestwitness.Require(t, "seed sweep", got, map[string]int{
		"GetObject control": 1, // the change index poll; no slot GETs
	})
}

// The lifetime migration worker's idle walk: every record already has its
// lifetime, so the pass attempts nothing, and it walks the bucket itself.
// It judges only pre-lifetime bodies (part 4, Task 7), and there are none,
// so it reads no slot (the baseline 2026-11-27 was 40 slot GETs).
func TestRequestWitnessMigrationIdleWalk(t *testing.T) {
	w := newWitnessWorld(t)
	w.fx.srv.cfg.LifetimesMigrate = true
	got := witnessColdWarm(t, w, true, func() {
		if ran, n := w.fx.srv.incarnationMigrationPass(context.Background()); !ran || n != 0 {
			t.Fatalf("migration pass ran %v with %d attempts, want an idle pass", ran, n)
		}
	})
	requestwitness.Require(t, "migration idle walk", got, map[string]int{
		"ListObjectsV2 accounts": 1,  // accounts/
		"GetObject accounts":     4,  // the account manifests
		"ListObjectsV2 apps":     25, // apps/, each account's app directories and each app's instances/
		"GetObject apps":         40, // every instance record; no slot GETs
	})
}

// GET /api/cli/status/instances: its record walk (appNames) and its
// registry join. The metrics sweep has its own witness, so the warm request
// is made with the metrics cache fresh, as it is for a minute after any
// sweep.
func TestRequestWitnessStatusInstances(t *testing.T) {
	w := newWitnessWorld(t)
	got := witnessColdWarm(t, w, true, func() {
		c := &w.fx.srv.metricsCache
		c.mu.Lock()
		if !c.at.IsZero() {
			c.at = time.Now()
		}
		c.mu.Unlock()
		w.get(t, "/api/cli/status/instances")
	})
	requestwitness.Require(t, "status instances", got, map[string]int{
		"GetObject control": 1,  // the change index poll
		"GetObject slots":   40, // baseline 2026-11-27; part 4 lowers slots
	})
}

// GET /api/cli/apps/{account}/{app}/instances for one app: its own hosts'
// records and slots, live, plus the joins the list makes.
func TestRequestWitnessAppInstances(t *testing.T) {
	w := newWitnessWorld(t)
	a := w.apps[0]
	// One app's records are listed by its own prefix, never by account.
	got := witnessColdWarm(t, w, false, func() { w.get(t, "/api/cli/apps/"+a[0]+"/"+a[1]+"/instances") })
	requestwitness.Require(t, "app instances", got, map[string]int{
		"ListObjectsV2 other":   1, // status/boxes/ (the rollout join)
		"GetObject other":       2, // 2 box reports
		"ListObjectsV2 control": 1, // control/edges/
		"GetObject control":     2, // 2 edges files
		"ListObjectsV2 apps":    1, // the app's instances/
		"GetObject apps":        3, // its 2 records and its manifest
		"GetObject slots":       2, // baseline 2026-11-27; part 4 lowers slots
	})
}

// One load of fleet pi's inventory (fleetInventoryFor, under the judge as a
// request reads it): each placed app's records are listed with their ETags
// and judged again, the cached bodies standing in for unchanged records.
func TestRequestWitnessFleetInventory(t *testing.T) {
	w := newWitnessWorld(t)
	// The inventory lists each placed app's records, never by account.
	got := witnessColdWarm(t, w, false, func() {
		w.admitted(t, "fleet inventory", false, func(ctx context.Context) {
			recs, _, complete, err := w.fx.srv.fleetInventoryFor(ctx, witnessFleet)
			if err != nil || !complete || len(recs) != 10 {
				t.Fatalf("fleet inventory: %d records, complete %v, %v; want the 10 placed", len(recs), complete, err)
			}
		})
	})
	requestwitness.Require(t, "fleet inventory", got, map[string]int{
		"ListObjectsV2 apps": 10, // each placed app's instances/ and sidecars/ (unchanged records: no GET)
		"GetObject slots":    10, // baseline 2026-11-27; part 4 lowers slots
	})
}

// The hourly economics pass, as StartEconomicsPass runs it (no unit, so no
// judge), an hour after the day's first pass.
func TestRequestWitnessEconomicsPass(t *testing.T) {
	w := newWitnessWorld(t)
	// The bill pull answers from here, not from AWS.
	w.fx.srv.ceCosts = func(context.Context, ceQuery) (map[string]float64, error) {
		return map[string]float64{"AmazonEC2": 1}, nil
	}
	at := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	got := witnessColdWarm(t, w, true, func() {
		if err := w.fx.srv.jobs.Run(context.Background(), "StartEconomicsPass", func(ctx context.Context) error {
			return w.fx.srv.economicsPass(ctx, at)
		}); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Hour)
	})
	// The census day is already written, so the warm pass walks no record.
	requestwitness.Require(t, "economics pass", got, map[string]int{
		"ListObjectsV2 metrics": 1,  // metrics/boxes/
		"GetObject metrics":     54, // each box's day rollups, month to date (27 days)
		"ListObjectsV2 other":   1,
		"GetObject other":       89, // the census and storage days, month to date, the bills and statements
		"PutObject other":       4,  // each account's month statement, rewritten
	})
}

// The metrics sweep (sweepAll, what LoadMetrics runs when its cache is
// stale): one flat listing of metrics/boxes/ with each chunk's ETag, no raw
// chunk GET when no ETag moved (#336; before, 48 hourly GETs per box), and
// the alerts listing and its GETs.
func TestRequestWitnessMetricsSweep(t *testing.T) {
	w := newWitnessWorld(t)
	// The sweep reads metrics and alerts, never records.
	got := witnessColdWarm(t, w, false, func() {
		boxes, _, err := w.fx.srv.sweepAll(context.Background())
		if err != nil || len(boxes) != 2 {
			t.Fatalf("metrics sweep: %d boxes, %v; want both", len(boxes), err)
		}
	})
	requestwitness.Require(t, "metrics sweep", got, map[string]int{
		"ListObjectsV2 metrics": 1, // metrics/boxes/, flat
		// No GetObject metrics: every raw chunk's listed ETag is the one
		// its cached read returned (#336; was 96, 48 hours for each box).
		"ListObjectsV2 other": 1, // alerts: alerts/boxes/
		"GetObject other":     2, // alerts: each box's alert state
	})
}

// One relay reconcile tick with nothing changed, as StartRelay runs it
// while it holds the writer lease. Armed (the record view's change watch,
// as serve hands it to SetChangeWatch), a tick after a full pass with
// nothing moved under apps/ reads only the change index. A full pass, as
// every disarmed tick and an armed one at the backstop run, reads every
// app's relay record and the aggregate's etag, and writes nothing.
func TestRequestWitnessRelayReconcile(t *testing.T) {
	for _, c := range []struct {
		name  string
		armed bool
		want  map[string]int
	}{
		{"armed", true, map[string]int{
			"GetObject control": 1, // control/changes.json, conditional (#336)
		}},
		{"disarmed", false, map[string]int{
			"ListObjectsV2 apps": 10, // apps/ and each account's app directories, twice
			"GetObject apps":     40, // each app's relay record, twice
			"GetObject control":  1,  // control/relay.json, its etag read first
			// No PutObject: an unchanged aggregate is neither rewritten nor
			// announced with a serial bump (#336).
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			w := newWitnessWorld(t)
			armRelay(t, w.fx)
			if c.armed {
				w.fx.srv.SetChangeWatch(w.fx.srv.recordView.Watch())
			}
			got := witnessColdWarm(t, w, true, func() {
				if err := w.fx.srv.jobs.Run(context.Background(), "StartRelay", w.fx.srv.relayReconcileTick); err != nil {
					t.Fatal(err)
				}
			})
			requestwitness.Require(t, "relay reconcile "+c.name, got, c.want)
		})
	}
}

// The expiry pass with every temporary row agreeing with its marker, so
// nothing settles, expires or purges (spec 2026-11-28-s3-polling-5-tier1
// §3.1). The bucket holds over 1,000 keys under apps/, so a flat walk would
// cost two pages: the evidence probe stops at the first page's first key
// that is not a marker, and each non-restoring temporary row costs one
// marker GET.
func TestRequestWitnessExpiryPass(t *testing.T) {
	w := newWitnessWorld(t)
	ctx := context.Background()
	acct := w.accts[0]
	for _, app := range []string{"tmp-a", "tmp-b", "tmp-c"} {
		if ok, err := w.fx.st.CreateTemporaryAppIn(OpsAccountID, app, "paul@keymail.dev", w.now, w.now.Add(24*time.Hour)); err != nil || !ok {
			t.Fatalf("CreateTemporaryAppIn(%s) = %v %v", app, ok, err)
		}
		w.putJSON(t, "apps/"+acct+"/"+app+"/channels/edge.json", map[string]any{})
	}
	// tmp-c is in the trash, row and marker agreeing, its purge not due.
	trashedAt := w.now.Add(-time.Hour).Truncate(time.Second)
	if err := release.TrashApp(ctx, w.s, acct, "tmp-c", "paul@keymail.dev", trashedAt); err != nil {
		t.Fatal(err)
	}
	if ok, err := w.fx.st.ExpireAppRow(OpsAccountID, "tmp-c", trashedAt); err != nil || !ok {
		t.Fatal(ok, err)
	}
	for i := range 1000 {
		p := filepath.Join(w.root, "apps", acct, "app01", "assets", fmt.Sprintf("f%04d.txt", i))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	settleObjects(t, w.root, w.now.Add(-time.Hour))
	if keys, err := w.s.List(ctx, "apps/"); err != nil || len(keys) <= 1000 {
		t.Fatalf("fixture: apps/ holds %d keys (%v); want more than one page", len(keys), err)
	}
	if !release.HasBucketListDirs(w.fx.srv.cfg.Releases) {
		t.Fatal("fixture: the console's store does not say it is bucket-shaped")
	}
	// The pass's own requests are the same cold and warm. A fresh console's
	// first pass also runs the hourly trash sweep it defers, whose refresh is
	// the record view's first build (pinned on its own in
	// TestTrashSweepFromViewColdWarm): still no flat walk of apps/. The warm
	// pass, expiryPassInterval later, is inside the sweep's hour.
	own := map[string]int{
		"ListObjectsV2 apps-flat": 1, // the evidence probe: one page of apps/, not the walk (was 2)
		"GetObject apps":          3, // each non-restoring temporary row's trash marker
	}
	wants := map[string]map[string]int{
		"cold": {
			"ListObjectsV2 apps-flat": 1,
			"GetObject apps":          3 + 109, // the markers, and the view's walk
			"ListObjectsV2 accounts":  1,       // the view's walk: accounts/
			"GetObject accounts":      4,       // each account manifest
			"ListObjectsV2 apps":      51,      // apps/, each account's apps, each app's dirs
			"GetObject control":       1,       // the change index poll
		},
		"warm idle": own,
	}
	at := w.now
	for _, phase := range []string{"cold", "warm idle"} {
		w.s.wit.Reset()
		if err := w.fx.srv.jobs.Run(ctx, "StartExpiryPass", func(ctx context.Context) error {
			w.fx.srv.expiryPass(ctx, at)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		at = at.Add(expiryPassInterval)
		for _, app := range []string{"tmp-a", "tmp-b"} {
			if l, err := w.fx.st.AppLife(OpsAccountID, app); err != nil || l == nil || l.Trashed() {
				t.Fatalf("%s: %s = %+v, %v; want live", phase, app, l, err)
			}
		}
		requestwitness.Require(t, "expiry pass "+phase, w.s.wit.Counts(), wants[phase])
	}
}

// trashViewWorld is the witness world with three apps in the trash, the
// first (the ops account's) past release.TrashCooloff and marked as the
// control plane, so a purge of it stops after its live marker re-read. The
// record view is armed and has not been built; the counts are reset.
func trashViewWorld(t *testing.T) (*witnessWorld, [2]string) {
	t.Helper()
	w := newWitnessWorld(t)
	ctx := context.Background()
	old := w.apps[0]
	for i, a := range [][2]string{old, w.apps[5], w.apps[10]} {
		at := w.now.Add(-time.Hour)
		if i == 0 {
			at = w.now.Add(-release.TrashCooloff - time.Hour)
		}
		if err := release.TrashApp(ctx, w.s, a[0], a[1], "paul@keymail.dev", at); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.fx.st.SetAppControlPlane(OpsAccountID, old[1], true); err != nil {
		t.Fatal(err)
	}
	settleObjects(t, w.root, w.now.Add(-time.Hour))
	w.s.wit.Reset()
	return w, old
}

// The hourly trash sweep nominates from the armed record view (spec
// 2026-11-28-s3-polling-5-tier1 §3.4), cold (the view's first build) and
// warm. Each phase is counted on its own: the view's build or refresh, the
// nomination over the snapshot (no request at all, cold or warm), and the
// purge's live marker re-read under the app lock.
func TestTrashSweepFromViewNoRequests(t *testing.T) {
	w, old := trashViewWorld(t)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		view map[string]int
	}{
		{"cold", map[string]int{
			"ListObjectsV2 accounts": 1,   // the view's first walk: accounts/
			"GetObject accounts":     4,   // each account manifest
			"ListObjectsV2 apps":     45,  // apps/, each account's apps, each app's instances/ and sidecars/
			"GetObject apps":         100, // 40 records, and each app's manifest, sidecar manifest and marker
			"GetObject control":      1,   // the change index poll
		}},
		{"warm", map[string]int{
			"GetObject control": 1, // the change index poll
		}},
	} {
		w.s.wit.Reset()
		st, ok := w.fx.srv.recordWalkStore(ctx, w.fx.srv.cfg.Releases)
		if !ok {
			t.Fatalf("%s: the record view did not vouch", c.name)
		}
		requestwitness.Require(t, c.name+" record view", w.s.wit.Counts(), c.view)

		w.s.wit.Reset()
		got, err := release.ExpiredTrashAppsByDirs(ctx, st, w.now)
		if err != nil || len(got) != 1 || got[0].Account != old[0] || got[0].App != old[1] {
			t.Fatalf("%s: nominated %+v, %v; want %s/%s alone", c.name, got, err, old[0], old[1])
		}
		requestwitness.Require(t, c.name+" trash sweep nomination", w.s.wit.Counts(), map[string]int{})

		w.s.wit.Reset()
		w.fx.srv.sweepTrashedApp(ctx, got[0], w.now)
		requestwitness.Require(t, c.name+" trash sweep live marker read", w.s.wit.Counts(), map[string]int{
			"GetObject apps": 1, // the marker, re-read live under the app lock
		})
	}
}

// The whole hourly sweep, cold on a fresh console (its refresh is the
// view's first build) and then warm: no listing of apps/ either way, only
// the view's reads and the nominated app's marker, live.
func TestTrashSweepFromViewColdWarm(t *testing.T) {
	w, _ := trashViewWorld(t)
	ctx := context.Background()
	for _, c := range []struct {
		name string
		at   time.Time
		want map[string]int
	}{
		{"cold", w.now, map[string]int{
			"ListObjectsV2 accounts": 1,   // the view's first walk: accounts/
			"GetObject accounts":     4,   // each account manifest
			"ListObjectsV2 apps":     45,  // apps/, each account's apps, each app's instances/ and sidecars/
			"GetObject apps":         101, // the walk's 100, and the nominated app's marker, live
			"GetObject control":      1,   // the change index poll
		}},
		{"warm", w.now.Add(trashSweepEvery), map[string]int{
			"GetObject control": 1, // the change index poll
			"GetObject apps":    1, // the nominated app's marker, live
		}},
	} {
		w.s.wit.Reset()
		w.fx.srv.trashSweep(ctx, c.at)
		requestwitness.Require(t, c.name+" trash sweep", w.s.wit.Counts(), c.want)
	}
}
