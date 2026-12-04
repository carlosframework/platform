package console

import (
	"context"
	"crypto/sha256"
	"encoding/base32"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/provision/judgediff"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/seeds"
)

// The seed sweep judges no record when the pass lists no snapshot and no
// record body carries a Seed (S3 polling part 4, Task 6, spec §3.2): then
// nothing can be abandoned, finished or deleted. Otherwise it judges every
// record, as today. The selection is all or nothing, decided from the
// bodies before any slot read; an unread or undecodable body makes the
// strict walk judge everything (provision's selectForWalk).

// seedSweepFleet is the customer fleet a hub Spec's world has, owned by
// account 2, with that account's app0 placed on it.
const (
	seedSweepFleet       = "pi"
	seedSweepFleetRegion = "fleet/" + seedSweepFleet
	seedSweepPlacedApp   = "app0"
)

// seedSweepID is a valid seed id derived from key, so two worlds write the
// same Spec the same way.
func seedSweepID(key string) string {
	sum := sha256.Sum256([]byte("seed|" + key))
	id := "sd_" + base32.NewEncoding("abcdefghijklmnopqrstuvwxyz234567").WithPadding(base32.NoPadding).EncodeToString(sum[:16])
	if !seeds.ValidID(id) {
		panic("seedSweepID: not a seed id: " + id)
	}
	return id
}

// seedSweepFacts is what a world's writes put in the store, decided from
// the Spec alone: the snapshots a pass lists, the bodies that carry a Seed,
// and the bodies that do not decode at their path.
type seedSweepFacts struct {
	listed, seedBodies, undecodable int
}

// nothingToSweep is the one shape the filter judges nothing on.
func (f seedSweepFacts) nothingToSweep() bool {
	return f.listed == 0 && f.seedBodies == 0 && f.undecodable == 0
}

// seedSweepOnFleet reports whether a hub Spec's world places r on the
// customer fleet.
func seedSweepOnFleet(sp judgediff.Spec, r judgediff.RecordSpec) bool {
	return len(sp.Box.FleetOwners) > 0 && r.Fleet != "" && r.Account == domains.Sqid(2)
}

// seedSweepPlaced reports whether app is the one a hub Spec's world
// places on the fleet, whose fleet snapshots the pass lists.
func seedSweepPlaced(sp judgediff.Spec, acct, app string) bool {
	return len(sp.Box.FleetOwners) > 0 && acct == domains.Sqid(2) && app == seedSweepPlacedApp
}

// seedSweepSeed is the seed a valid seeded record's body carries, in one of
// the shapes the sweep treats differently, and whether its own snapshot is
// written. A fleet record's is a file seed.
func seedSweepSeed(r judgediff.RecordSpec, now time.Time, fleet bool) (seed *provision.SeedSource, own bool, ownAge time.Duration) {
	id := seedSweepID(r.Key())
	seed = &provision.SeedSource{ID: id, SHA256: strings.Repeat("a", 64), Bytes: 4, By: "alice@keymail.dev", At: now.Add(-time.Minute)}
	old, young := 3*time.Hour, 30*time.Minute
	if fleet {
		seed.Kind = seeds.KindFile
		switch runSweepVariant("fleet-seed|"+r.Key(), 5) {
		case 0: // stuck reserving: abandoned, its snapshot then deleted
			seed.State, seed.At = seeds.StateReserving, now.Add(-seedFileReserveTTL-time.Hour)
			return seed, true, old
		case 1: // placed: its snapshot deleted, listed or by record
			seed.State = seeds.StatePlaced
			return seed, true, old
		case 2: // aborted: condemned by record when its app is not listed
			seed.State = seeds.StateAborted
			return seed, false, 0
		case 3: // rolled back: finished
			seed.State = seeds.StateRolledBack
			return seed, true, old
		default: // ready: kept
			seed.State = seeds.StateReady
			return seed, true, young
		}
	}
	switch runSweepVariant("seed|"+r.Key(), 8) {
	case 0: // a --from seed reserving past its TTL: abandoned, then its snapshot
		seed.Kind, seed.State, seed.From, seed.At = seeds.KindReplica, seeds.StateReserving, "source.example.com", now.Add(-2*time.Hour)
		return seed, true, old
	case 1: // reserving within its TTL: kept
		seed.Kind, seed.State, seed.From, seed.At = seeds.KindReplica, seeds.StateReserving, "source.example.com", now.Add(-10*time.Minute)
		return seed, false, 0
	case 2: // an import waiting for its upload past its TTL: abandoned
		seed.Kind, seed.State, seed.At = seeds.KindImport, seeds.StateAwaitingUpload, now.Add(-seedImportTTL-time.Hour)
		return seed, false, 0
	case 3: // placed: its snapshot deleted
		seed.Kind, seed.State = seeds.KindImport, seeds.StatePlaced
		return seed, true, old
	case 4: // aborted, no snapshot left
		seed.Kind, seed.State = seeds.KindImport, seeds.StateAborted
		return seed, false, 0
	case 5: // rolled back: finished
		seed.Kind, seed.State = seeds.KindImport, seeds.StateRolledBack
		return seed, true, old
	case 6: // committed: a superseded snapshot of its host goes
		seed.Kind, seed.State = seeds.KindReplica, seeds.StateCommitted
		return seed, false, 0
	default: // ready, its young snapshot kept
		seed.Kind, seed.State = seeds.KindImport, seeds.StateReady
		return seed, true, young
	}
}

// writeSeedSweepObjects writes what the seed sweep acts on beyond
// Materialize's records and slots: each valid seeded record's body with a
// seed (seedSweepSeed, or override's for its key) and its own snapshot,
// and each Spec snapshot as one of four shapes (another seed's at a record
// host, old or young; an orphan host's, old or young), in the data bucket
// or, for the placed app's, as a fleet seed's in the deployment bucket. On
// a hub, account 2's fleet records are placed on the fleet. put writes key
// in the data bucket (data) or the deployment bucket, last modified age
// before sp.Now (0: not stamped).
func writeSeedSweepObjects(t testing.TB, sp judgediff.Spec, override map[string]*provision.SeedSource, put func(data bool, key string, body []byte, age time.Duration)) (f seedSweepFacts) {
	t.Helper()
	listed := map[string]bool{}
	// snapshot writes one; a key that does not parse (a host of bad shape)
	// is not one the pass lists.
	snapshot := func(acct, app, host, id string, age time.Duration) {
		if seedSweepPlaced(sp, acct, app) {
			key := seeds.FleetSnapshotKey(acct, app, host, id)
			put(false, key, []byte("snap"), age)
			if _, _, _, _, ok := seeds.ParseFleetSnapshotKey(key); ok {
				listed[key] = true
			}
			return
		}
		if acct == domains.Sqid(2) && len(sp.Box.FleetOwners) > 0 && seedSweepOnFleetApp(sp, acct, app) {
			// An unplaced app's fleet snapshot: not listed; only a record
			// naming it reaches it.
			put(false, seeds.FleetSnapshotKey(acct, app, host, id), []byte("snap"), age)
			return
		}
		key := seeds.SnapshotKey(host, id)
		put(true, key, []byte("snap"), age)
		if _, _, ok := seeds.ParseSnapshotKey(key); ok {
			listed[key] = true
		}
	}
	defer func() { f.listed = len(listed) }() // the deduplicated count, set on return
	firstHost := map[[2]string]string{}
	for _, r := range sp.Records {
		if r.Body != judgediff.BodyValid {
			f.undecodable++
			continue
		}
		if _, ok := firstHost[[2]string{r.Account, r.App}]; !ok && provision.ValidHostShape(r.Host) {
			firstHost[[2]string{r.Account, r.App}] = r.Host
		}
		fleet := seedSweepOnFleet(sp, r)
		seed, seeded := override[r.Key()]
		if !seeded && !r.Seed && !fleet {
			continue
		}
		rec := r.Record(sp.Now)
		rec.Seed = nil
		if fleet {
			rec.Region = seedSweepFleetRegion
		}
		switch {
		case seeded:
			rec.Seed = seed
		case r.Seed:
			var own bool
			var age time.Duration
			rec.Seed, own, age = seedSweepSeed(r, sp.Now, fleet)
			if own {
				snapshot(r.Account, r.App, r.Host, rec.Seed.ID, age)
			}
		}
		if rec.Seed != nil {
			f.seedBodies++
		}
		body, err := json.Marshal(rec)
		if err != nil {
			t.Fatal(err)
		}
		put(false, r.Key(), body, 0)
	}
	for _, s := range sp.Snapshots {
		host := "orphan-" + s.Name + ".example.com"
		v := runSweepVariant("snap|"+s.Name, 4)
		if h, ok := firstHost[[2]string{s.Account, s.App}]; ok && v < 2 {
			host = h
		}
		age := 3 * time.Hour
		if v%2 == 1 {
			age = 30 * time.Minute
		}
		snapshot(s.Account, s.App, host, seedSweepID("snap|"+s.Account+"|"+s.App+"|"+s.Name), age)
	}
	return f
}

// seedSweepOnFleetApp reports whether any of acct/app's records is placed
// on the fleet (its snapshots are fleet seeds').
func seedSweepOnFleetApp(sp judgediff.Spec, acct, app string) bool {
	for _, r := range sp.Records {
		if r.Account == acct && r.App == app && seedSweepOnFleet(sp, r) {
			return true
		}
	}
	return false
}

// seedSweepWorld is one materialized Spec on a claims-off console with
// lifetimes on, a data bucket for seeds, every Spec account in the
// console, on a hub the customer fleet with account 2's app0 placed on
// it, and the record view armed when the Spec says so.
type seedSweepWorld struct {
	sp             judgediff.Spec
	world          *judgediff.World
	s              *bucketShapedDirStore
	root, dataRoot string
	fx             *consoleFixture
	facts          seedSweepFacts
}

func newSeedSweepWorld(t *testing.T, sp judgediff.Spec, override map[string]*provision.SeedSource) *seedSweepWorld {
	t.Helper()
	// Building the world logs; only the pass's own lines are compared.
	out := log.Writer()
	log.SetOutput(io.Discard)
	defer log.SetOutput(out)

	clock := useLifetimesClock(t)
	t.Cleanup(provision.SetRecordMigrationWaitForTest(20*time.Millisecond, 5*time.Millisecond))
	root, dataRoot := t.TempDir(), t.TempDir()
	d := release.NewDirStore(root)
	d.EnableChangeIndex()
	s := newBucketShapedDirStore(d)
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{WithKey: true, Releases: s})
	fx.srv.cfg.SeedData = release.NewDirStore(dataRoot)
	b := judgediff.Backend{
		Put:        func(key string, body []byte) error { return rawPut(root, key, body) },
		SetGetHook: func(h func(string) error) { d.GetHook = h },
	}
	world := judgediff.Materialize(t, sp, b, nil)
	facts := writeSeedSweepObjects(t, sp, override, func(data bool, key string, body []byte, age time.Duration) {
		t.Helper()
		r := root
		if data {
			r = dataRoot
		}
		if err := rawPut(r, key, body); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		if age > 0 {
			at := sp.Now.Add(-age)
			if err := os.Chtimes(filepath.Join(r, filepath.FromSlash(key)), at, at); err != nil {
				t.Fatal(err)
			}
		}
	})
	for _, a := range sp.Accounts {
		if err := fx.st.CreateAccount(a.ID, a.Sqid, "judgediff", "paul@keymail.dev", sp.Now); err != nil {
			t.Fatal(err)
		}
	}
	if len(sp.Box.FleetOwners) > 0 {
		reg, err := openRegistry(fx.regPath)
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := reg.CreateFleet(registry.Fleet{Name: seedSweepFleet, Account: domains.Sqid(2), Bucket: "pi-data"}); err != nil || !ok {
			t.Fatalf("create fleet: %v %v", ok, err)
		}
		if _, err := fx.st.CreateAppIn(2, seedSweepPlacedApp, "judgediff", sp.Now); err != nil {
			t.Fatal(err)
		}
		if err := fx.st.SetAppPlacement(2, seedSweepPlacedApp, seedSweepFleetRegion); err != nil {
			t.Fatal(err)
		}
	}
	turnLifetimesOn(t, fx.srv, clock)
	if sp.RecordViewArmed {
		fx.srv.SetRecordView(provision.NewRecordView(s, release.NewChangeWatch(s)))
	}
	return &seedSweepWorld{sp: sp, world: world, s: s, root: root, dataRoot: dataRoot, fx: fx, facts: facts}
}

// seedSweepOutcome is one pass: what its walk returned, and everything it
// did, as a delta from both buckets, the audit table and the job's status.
type seedSweepOutcome struct {
	sp    judgediff.Spec
	facts seedSweepFacts

	snapshots  int // listed by the pass
	recs       []provision.Record
	unreadable map[string]bool
	cov        provision.Coverage
	walkErr    error

	store    map[string]string // "deploy:<key>" or "data:<key>" -> body after the pass ("<deleted>" when gone)
	events   []string
	jobState JobState
	jobErr   string

	ref func() seedSweepRef // the off run's reference, in the differential
}

func (o seedSweepOutcome) PassFacts() judgediff.PassFacts {
	return judgediff.PassFacts{Snapshots: o.snapshots, SeedBodies: o.facts.seedBodies}
}

// abandoned is the record keys whose seed the pass moved to aborted.
func (o seedSweepOutcome) abandoned() []string {
	var out []string
	for k, v := range o.store {
		key, ok := strings.CutPrefix(k, "deploy:")
		if !ok || !strings.HasSuffix(key, ".json") || !strings.Contains(key, "/instances/") || v == "<deleted>" {
			continue
		}
		var rec provision.Record
		if json.Unmarshal([]byte(v), &rec) == nil && rec.Seed != nil && rec.Seed.State == seeds.StateAborted {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// finished is the record keys the pass deleted or retired (a finish).
func (o seedSweepOutcome) finished() []string {
	var out []string
	for k, v := range o.store {
		key, ok := strings.CutPrefix(k, "deploy:")
		if !ok || !strings.Contains(key, "/instances/") {
			continue
		}
		var rec provision.Record
		if v == "<deleted>" || json.Unmarshal([]byte(v), &rec) == nil && rec.Retired {
			out = append(out, key)
		}
	}
	slices.Sort(out)
	return out
}

// snapshotDeletes is the data bucket's snapshots the pass deleted, and the
// deployment bucket's fleet seed snapshots.
func (o seedSweepOutcome) snapshotDeletes() (region, fleet []string) {
	for k, v := range o.store {
		if v != "<deleted>" {
			continue
		}
		if key, ok := strings.CutPrefix(k, "data:"); ok && strings.HasPrefix(key, seeds.Prefix) {
			region = append(region, key)
		}
		if key, ok := strings.CutPrefix(k, "deploy:"); ok && strings.Contains(key, "/seeds/") {
			fleet = append(fleet, key)
		}
	}
	slices.Sort(region)
	slices.Sort(fleet)
	return region, fleet
}

// pass runs one seeds pass as seedsIteration does (one admitted unit, one
// job run) at sp.Now, and returns its outcome.
func (x *seedSweepWorld) pass(t *testing.T) seedSweepOutcome {
	t.Helper()
	out := seedSweepOutcome{sp: x.sp, facts: x.facts}
	trees := func() map[string]string {
		m := map[string]string{}
		for k, v := range storeTree(t, x.root) {
			m["deploy:"+k] = v
		}
		for k, v := range storeTree(t, x.dataRoot) {
			m["data:"+k] = v
		}
		return m
	}
	before := trees()
	var auditFrom int64
	if err := x.fx.st.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM audit`).Scan(&auditFrom); err != nil {
		t.Fatal(err)
	}
	walked := false
	seedsPassWalked = func(snapshots int, recs []provision.Record, unreadable map[string]bool, cov provision.Coverage, err error) {
		walked = true
		out.snapshots, out.recs, out.unreadable, out.cov, out.walkErr = snapshots, recs, unreadable, cov, err
	}
	defer func() { seedsPassWalked = nil }()
	wall := time.Now().Add(-time.Second)
	srv := x.fx.srv
	if !srv.lifetimesIteration(context.Background(), "seeds pass", true, false, func(ctx context.Context) {
		_ = srv.jobs.Run(ctx, "StartSeedsPass", func(ctx context.Context) error {
			srv.seedsPass(ctx, x.sp.Now)
			return nil
		})
	}) {
		t.Fatal("fixture: the seeds pass was not admitted")
	}
	if !walked {
		t.Fatal("fixture: the pass did not walk the records")
	}
	wallEnd := time.Now().Add(time.Second)
	norm := func(s string) string {
		s = seedSweepIntent.ReplaceAllString(s, "${1}<intent>")
		return normalizeWall(strings.ReplaceAll(s, srv.bootID, runSweepThisBoot), wall, wallEnd)
	}
	after := trees()
	out.store = map[string]string{}
	for k, v := range after {
		if before[k] != v {
			out.store[k] = norm(v)
		}
	}
	for k := range before {
		if _, ok := after[k]; !ok {
			out.store[k] = "<deleted>"
		}
	}
	rows, err := x.fx.st.db.Query(`SELECT account_id, app, address, action, target_type, target, message, detail FROM audit WHERE id > ?`, auditFrom)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var acct int64
		var app, address, action, tt, target, msg, detail string
		if err := rows.Scan(&acct, &app, &address, &action, &tt, &target, &msg, &detail); err != nil {
			t.Fatal(err)
		}
		out.events = append(out.events, norm(fmt.Sprintf("%d %s %s %s %s %s %q %s", acct, app, address, action, tt, target, msg, detail)))
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out.events)
	for _, j := range srv.jobs.Snapshot() {
		if j.Name == "StartSeedsPass" {
			out.jobState, out.jobErr = j.State, j.Err
		}
	}
	return out
}

// seedSweepIntent matches a random intent token a finish stamps in a slot
// (retireRecordWithLifetime): two worlds mint different ones.
var seedSweepIntent = regexp.MustCompile(`("intent":"[a-z-]+ )[0-9a-f]{32}`)

// storeTree is every object under root (the change index and the store's
// own write scratch aside): key -> body.
func storeTree(t *testing.T, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if strings.HasPrefix(e.Name(), ".carlos-write-") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(p, ".tmp") {
			return nil
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		if key == "control/changes.json" {
			return nil // the change index: bumped by every write, in write order
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[key] = string(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// seedSweepRef is a full tolerant judged walk of a fresh copy of the Spec's
// deployment bucket (with the same failures), made apart from both runs:
// the records the slots vouch for, the hosts whose body is corrupt, and the
// first key in walk order whose observation failed, with its error.
type seedSweepRef struct {
	recs       []provision.Record
	unreadable map[string]bool
	firstFail  string // "provision: read record <key>: <err>", or ""
}

var seedSweepRefLine = regexp.MustCompile(`^provision: skipping record (\S+): unreadable: (.*)$`)

func seedSweepReference(t *testing.T, sp judgediff.Spec, override map[string]*provision.SeedSource) seedSweepRef {
	t.Helper()
	root := t.TempDir()
	d := release.NewDirStore(root)
	s := newBucketShapedDirStore(d)
	b := judgediff.Backend{
		Put:        func(key string, body []byte) error { return rawPut(root, key, body) },
		SetGetHook: func(h func(string) error) { d.GetHook = h },
	}
	judgediff.Materialize(t, sp, b, nil)
	writeSeedSweepObjects(t, sp, override, func(data bool, key string, body []byte, _ time.Duration) {
		if !data {
			if err := rawPut(root, key, body); err != nil {
				t.Fatal(err)
			}
		}
	})
	logs := judgediff.CaptureLogs(t)
	recs, _, unreadable, cov, err := provision.ListAllRecordsSelected(context.Background(), s, provision.NewLifetimeJudge(), false, nil, nil)
	lines := logs.Lines()
	if err != nil || cov.Filtered() {
		t.Fatalf("seed %d: reference walk: %v %+v", sp.Seed, err, cov)
	}
	ref := seedSweepRef{recs: recs, unreadable: unreadable}
	for _, l := range lines {
		if m := seedSweepRefLine.FindStringSubmatch(l); m != nil {
			ref.firstFail = "provision: read record " + m[1] + ": " + m[2]
			break
		}
	}
	return ref
}

// strictErr is the error a strict walk judging every key returns: the
// first failure in walk order, or nil.
func (r seedSweepRef) strictErr() error {
	if r.firstFail == "" {
		return nil
	}
	return errors.New(r.firstFail)
}

// Equal is the outcome rule. The selection is checked against the Spec's
// writes: nothing judged exactly when the pass lists no snapshot and no
// body carries a Seed or fails to decode; otherwise every key. Each run's
// walk is the independent reference's: every record and corrupt host for a
// run that judged everything and did not fail, nothing for one that judged
// nothing; a failing walk's error is the reference's first failure. The
// filtered run's error is nil when it judged nothing, the reference's
// otherwise (StrictErrorAllowedWithReference). Every action (both
// buckets' changes, whole bodies: abandonments, finishes, snapshot and
// fleet snapshot deletions) and the audit rows are the filter-off run's
// exactly. The job's status is too, except that the off run's walk error
// may fail the job where the filtered run, judging nothing, succeeds. Log
// lines are DiffLogs' (seedSweepAllowedLogs).
func (off seedSweepOutcome) Equal(o judgediff.Outcome) error {
	on := o.(seedSweepOutcome)
	if off.ref == nil {
		return errors.New("the full run carries no reference")
	}
	if off.cov.Filtered() || off.cov.Judged != off.cov.Listed {
		return fmt.Errorf("the full run filtered: %+v", off.cov)
	}
	if on.snapshots != on.facts.listed || off.snapshots != off.facts.listed {
		return fmt.Errorf("fixture: the passes listed %d and %d snapshots, the writes %d", off.snapshots, on.snapshots, on.facts.listed)
	}
	nothing := on.facts.nothingToSweep()
	switch {
	case nothing && (on.cov.Judged != 0 || len(on.cov.Skipped) != on.cov.Listed):
		return fmt.Errorf("nothing to sweep, but the filtered run judged %d of %d", on.cov.Judged, on.cov.Listed)
	case !nothing && (on.cov.Filtered() || on.cov.Judged != on.cov.Listed):
		return fmt.Errorf("%d snapshots, %d seed bodies, %d undecodable, but the filtered run judged %d of %d",
			on.facts.listed, on.facts.seedBodies, on.facts.undecodable, on.cov.Judged, on.cov.Listed)
	}
	ref := off.ref()
	for _, run := range []struct {
		name string
		out  seedSweepOutcome
	}{{"full", off}, {"filtered", on}} {
		out := run.out
		if out.cov.Judged == 0 {
			if len(out.recs) != 0 || len(out.unreadable) != 0 || out.walkErr != nil {
				return fmt.Errorf("the %s run judged nothing but walked %d records, unreadable %v, error %v", run.name, len(out.recs), out.unreadable, out.walkErr)
			}
			continue
		}
		if seedSweepErrText(out.walkErr) != seedSweepErrText(ref.strictErr()) {
			return fmt.Errorf("the %s run's walk error is %v, the reference predicts %v", run.name, out.walkErr, ref.strictErr())
		}
		if out.walkErr != nil {
			continue
		}
		if !reflect.DeepEqual(out.recs, ref.recs) {
			return fmt.Errorf("the %s run walked %d records, the reference %d:\n got %+v\nwant %+v", run.name, len(out.recs), len(ref.recs), out.recs, ref.recs)
		}
		if !maps.Equal(out.unreadable, ref.unreadable) {
			return fmt.Errorf("the %s run's unreadable hosts %v, the reference's %v", run.name, out.unreadable, ref.unreadable)
		}
	}
	var wantOn error
	if !nothing {
		wantOn = ref.strictErr()
	}
	skipped := map[string]bool{}
	maps.Copy(skipped, on.cov.Skipped)
	maps.Copy(skipped, on.cov.SkippedHosts)
	if err := judgediff.StrictErrorAllowedWithReference(off.walkErr, on.walkErr, wantOn, skipped); err != nil {
		return err
	}
	if !maps.Equal(off.store, on.store) {
		var diff []string
		for _, k := range slices.Sorted(maps.Keys(off.store)) {
			if on.store[k] != off.store[k] {
				diff = append(diff, fmt.Sprintf("%s: off %q, on %q", k, off.store[k], on.store[k]))
			}
		}
		for _, k := range slices.Sorted(maps.Keys(on.store)) {
			if _, ok := off.store[k]; !ok {
				diff = append(diff, fmt.Sprintf("%s: only on, %q", k, on.store[k]))
			}
		}
		return fmt.Errorf("the buckets' changes differ:\n  %s", strings.Join(diff, "\n  "))
	}
	if !slices.Equal(off.events, on.events) {
		return fmt.Errorf("audit rows differ:\n off %q\n  on %q", off.events, on.events)
	}
	if seedSweepErrText(off.walkErr) == seedSweepErrText(on.walkErr) {
		if off.jobState != on.jobState || off.jobErr != on.jobErr {
			return fmt.Errorf("job status: off %v %q, on %v %q", off.jobState, off.jobErr, on.jobState, on.jobErr)
		}
		return nil
	}
	// The one job difference G2 allows: today's walk failed on a record the
	// filtered run does not read, and that failure was the job's.
	want := "seeds pass: list records: " + off.walkErr.Error() + " (nothing swept this pass)"
	if off.jobState != JobFailed || off.jobErr != want || on.jobState != JobOK || on.jobErr != "" {
		return fmt.Errorf("job status: off %v %q, on %v %q; want off failed by its walk (%q), on ok", off.jobState, off.jobErr, on.jobState, on.jobErr, want)
	}
	return nil
}

func seedSweepErrText(err error) string {
	if err == nil {
		return ""
	}
	return "error: " + err.Error()
}

// seedSweepAllowedLogs is the seed sweep's G2 allowlist: the pass's "list
// records" failure, which may go only on a pass that lists no snapshot and
// reads no Seed body (so judges nothing), only when a skipped record's slot
// failed, and only for a line naming that record.
var seedSweepAllowedLogs = []judgediff.Allowed{{
	Pattern:             regexp.MustCompile(`^console: seeds pass: list records: .* \(nothing swept this pass\)$`),
	PerRecord:           true,
	NeedsSkippedFailure: true,
	When:                func(f judgediff.PassFacts) bool { return f.Snapshots == 0 && f.SeedBodies == 0 },
	Why:                 "G2: with no snapshot and no seed the sweep reads no slot, so a skipped record's slot failure no longer fails the walk",
}}

func init() { judgediff.Allowances.Register("seed-sweep", seedSweepAllowedLogs) }

// seedSweepSpec is one account (in the console) with n records, five to an
// app, at h<i>.example.com, each with a live slot, none seeded.
func seedSweepSpec(n int) judgediff.Spec {
	sp := runSweepSpec(n, nil, nil)
	sp.Seed = 0
	return sp
}

// seedSweepPair is one Spec's pass from two fresh worlds, the filter forced
// off then on, with each run's log lines; the off outcome carries the
// reference.
type seedSweepPair struct {
	off, on         seedSweepOutcome
	offLogs, onLogs []string
	offSlots        map[string]bool
	onSlots         map[string]bool
}

func runSeedSweep(t *testing.T, sp judgediff.Spec, override map[string]*provision.SeedSource) seedSweepPair {
	t.Helper()
	var p seedSweepPair
	func() {
		defer provision.ForceJudgeAllForTest(true)()
		x := newSeedSweepWorld(t, sp, override)
		x.world.ResetReads()
		l := judgediff.CaptureLogs(t)
		p.off = x.pass(t)
		p.offLogs = l.Lines()
		p.offSlots = x.world.SlotReads()
	}()
	p.off.ref = func() seedSweepRef { return seedSweepReference(t, sp, override) }
	x := newSeedSweepWorld(t, sp, override)
	x.world.ResetReads()
	l := judgediff.CaptureLogs(t)
	p.on = x.pass(t)
	p.onLogs = l.Lines()
	p.onSlots = x.world.SlotReads()
	return p
}

// check is the pair's outcome rule and log oracle.
func (p seedSweepPair) check(t *testing.T) {
	t.Helper()
	if err := p.off.Equal(p.on); err != nil {
		t.Fatal(err)
	}
	skipped := map[string]bool{}
	maps.Copy(skipped, p.on.cov.Skipped)
	maps.Copy(skipped, p.on.cov.SkippedHosts)
	facts := p.on.PassFacts()
	facts.SkippedFailures = len(p.on.sp.FailSlots)
	if err := judgediff.DiffLogs(judgediff.LogsOf(p.offLogs...), judgediff.LogsOf(p.onLogs...), skipped, facts, seedSweepAllowedLogs); err != nil {
		t.Fatal(err)
	}
}

// staleReservation is a --from seed of key's record stuck reserving for two
// hours: the sweep abandons it.
func staleReservation(key string, now time.Time) *provision.SeedSource {
	return &provision.SeedSource{ID: seedSweepID(key), Kind: seeds.KindReplica, From: "source.example.com", SHA256: strings.Repeat("a", 64),
		State: seeds.StateReserving, By: "alice@keymail.dev", At: now.Add(-2 * time.Hour)}
}

// No snapshot and no seed: a pass reads no slot, from the bucket or from
// the record view, decides nothing, and its job is ok; today's pass read
// every slot to the same end.
func TestSeedSweepNoSeedsNoSnapshotsJudgesNothing(t *testing.T) {
	for _, armed := range []bool{false, true} {
		t.Run(fmt.Sprintf("view=%v", armed), func(t *testing.T) {
			sp := seedSweepSpec(20)
			sp.RecordViewArmed = armed
			x := newSeedSweepWorld(t, sp, nil)
			x.pass(t) // cold: the view builds
			x.world.ResetReads()
			x.s.wit.Reset()
			out := x.pass(t)
			if n := x.s.wit.Counts()["GetObject slots"]; n != 0 || len(x.world.SlotReads()) != 0 {
				t.Fatalf("a pass with nothing to sweep made %d slot GETs (%v)", n, slices.Sorted(maps.Keys(x.world.SlotReads())))
			}
			if out.jobState != JobOK || out.jobErr != "" || out.walkErr != nil {
				t.Fatalf("job %v %q, walk %v; want ok", out.jobState, out.jobErr, out.walkErr)
			}
			if out.cov.Listed != 20 || out.cov.Judged != 0 || len(out.recs) != 0 || len(out.store) != 0 {
				t.Fatalf("coverage %+v, %d records walked, changes %v; want nothing judged or changed", out.cov, len(out.recs), out.store)
			}
			p := runSeedSweep(t, sp, nil)
			p.check(t)
			if len(p.offSlots) != 20 || len(p.onSlots) != 0 {
				t.Fatalf("slot reads: today's pass %d, filtered %d; want 20 and 0", len(p.offSlots), len(p.onSlots))
			}
		})
	}
}

// One record carries a seed, and no snapshot is listed: every record is
// judged, as today, and the stale seed is abandoned exactly as today.
func TestSeedSweepOneSeedJudgesEverything(t *testing.T) {
	sp := seedSweepSpec(10)
	key := sp.Records[3].Key()
	p := runSeedSweep(t, sp, map[string]*provision.SeedSource{key: staleReservation(key, sp.Now)})
	p.check(t)
	if p.on.cov.Filtered() || p.on.cov.Judged != 10 || len(p.onSlots) != 10 {
		t.Fatalf("coverage %+v, %d slots read; want all 10 judged", p.on.cov, len(p.onSlots))
	}
	if got := p.on.abandoned(); !slices.Equal(got, []string{key}) || !slices.Equal(p.off.abandoned(), got) {
		t.Fatalf("abandoned: filtered %v, today %v; want %s", got, p.off.abandoned(), key)
	}
}

// Two records hold one host, one with a stale seed, and no snapshot (codex
// 3): the walk is full, held(host) keeps the seed from abandonment and says
// why, exactly as today.
func TestSeedSweepDuplicateSeedHostsNoSnapshot(t *testing.T) {
	sp := seedSweepSpec(10)
	dup := sp.Records[0].Host
	sp.Records[5].Host = dup // app1's record of app0's host
	// Both pre-lifetime with no slot, so the judge vouches for both, as it
	// does for two such records today.
	sp.Records[0].Incarnation, sp.Records[5].Incarnation = 0, 0
	sp.Slots = slices.DeleteFunc(sp.Slots, func(s judgediff.SlotSpec) bool { return s.Host == dup || s.Host == "h5.example.com" })
	key := sp.Records[0].Key()
	p := runSeedSweep(t, sp, map[string]*provision.SeedSource{key: staleReservation(key, sp.Now)})
	p.check(t)
	if p.on.cov.Filtered() || p.on.cov.Judged != 10 {
		t.Fatalf("coverage %+v; want every record judged", p.on.cov)
	}
	if got := p.on.abandoned(); len(got) != 0 || len(p.on.store) != 0 {
		t.Fatalf("a host two records hold had its seed abandoned: %v (changes %v)", got, p.on.store)
	}
	if !slices.ContainsFunc(p.onLogs, func(l string) bool { return strings.Contains(l, "OPERATOR: 2 records hold "+dup) }) {
		t.Fatalf("no duplicate-host line in %q", p.onLogs)
	}
}

// No seeds or snapshots, and one record's slot does not read (codex R2-2):
// today's walk fails on it and the job fails; the filtered pass reads no
// slot and its job is ok. Nothing else differs, and that line may go only
// on such a pass.
func TestSeedSweepNoSeedsUnreadableSlotJobOK(t *testing.T) {
	sp := seedSweepSpec(10)
	sp.FailSlots = map[string]bool{sp.Records[7].Host: true}
	p := runSeedSweep(t, sp, nil)
	if p.off.jobState != JobFailed || !strings.Contains(p.off.jobErr, "list records") || !strings.Contains(p.off.jobErr, sp.Records[7].Key()) {
		t.Fatalf("today's job %v %q; want failed on %s", p.off.jobState, p.off.jobErr, sp.Records[7].Key())
	}
	if p.on.jobState != JobOK || p.on.walkErr != nil {
		t.Fatalf("filtered job %v %q, walk %v; want ok", p.on.jobState, p.on.jobErr, p.on.walkErr)
	}
	p.check(t)
	skipped := map[string]bool{}
	maps.Copy(skipped, p.on.cov.Skipped)
	maps.Copy(skipped, p.on.cov.SkippedHosts)
	for _, facts := range []judgediff.PassFacts{{Snapshots: 1, SkippedFailures: 1}, {SeedBodies: 1, SkippedFailures: 1}} {
		if judgediff.DiffLogs(judgediff.LogsOf(p.offLogs...), judgediff.LogsOf(p.onLogs...), skipped, facts, seedSweepAllowedLogs) == nil {
			t.Fatalf("the allowlist let the list-records line go on a pass with %+v", facts)
		}
	}
}

// No seeds or snapshots, one corrupt body: the walk is full, as today, so
// its host is unreadable and its line logged, as today.
func TestSeedSweepCorruptBodyStillUnreadable(t *testing.T) {
	sp := seedSweepSpec(10)
	sp.Records[4].Body = judgediff.BodyUndecodable
	p := runSeedSweep(t, sp, nil)
	p.check(t)
	if p.on.cov.Filtered() || p.on.cov.Judged != 10 {
		t.Fatalf("coverage %+v; want every record judged", p.on.cov)
	}
	if !p.on.unreadable[sp.Records[4].Host] || len(p.on.unreadable) != 1 {
		t.Fatalf("unreadable %v; want %s", p.on.unreadable, sp.Records[4].Host)
	}
	if !slices.ContainsFunc(p.onLogs, func(l string) bool {
		return strings.HasPrefix(l, "provision: skipping record "+sp.Records[4].Key()+": malformed")
	}) {
		t.Fatalf("no malformed line for %s in %q", sp.Records[4].Key(), p.onLogs)
	}
}

// No seeds or snapshots; key A (app0) reads but its slot fails, and a later
// key B (app1) is corrupt (plan R3-1): the strict walk is full, so it stops
// at A with today's error and never logs B, exactly as today.
func TestSeedSweepFailingSlotThenCorruptBody(t *testing.T) {
	sp := seedSweepSpec(10)
	a, b := sp.Records[2], sp.Records[7]
	sp.FailSlots = map[string]bool{a.Host: true}
	sp.Records[7].Body = judgediff.BodyUndecodable
	p := runSeedSweep(t, sp, nil)
	if p.on.cov.Filtered() || p.on.cov.Judged != 10 {
		t.Fatalf("coverage %+v; want every record judged", p.on.cov)
	}
	if p.on.walkErr == nil || !strings.Contains(p.on.walkErr.Error(), "read record "+a.Key()+":") {
		t.Fatalf("walk error %v; want today's, on %s", p.on.walkErr, a.Key())
	}
	if seedSweepErrText(p.on.walkErr) != seedSweepErrText(p.off.walkErr) || p.on.jobState != JobFailed {
		t.Fatalf("filtered walk %v job %v; today %v job %v", p.on.walkErr, p.on.jobState, p.off.walkErr, p.off.jobState)
	}
	for _, l := range p.onLogs {
		if judgediff.Names(l, b.Host) || judgediff.Names(l, b.Key()) {
			t.Fatalf("the walk logged the later corrupt key: %q", l)
		}
	}
	if !slices.Equal(p.offLogs, p.onLogs) {
		t.Fatalf("logs differ:\n off %q\n  on %q", p.offLogs, p.onLogs)
	}
	p.check(t)
}

// seedSweepDiffOptions weights the Spec for the seed sweep. Sparse, about
// one Spec in four has no snapshot, no seed and no undecodable body (the
// filter judges nothing); seeded, most carry seeds and snapshots of every
// shape, so the actions are exercised.
func seedSweepDiffOptions(seeded bool) judgediff.Options {
	o := judgediff.DefaultOptions()
	o.Seed, o.Snapshot = 0.04, 0.04
	o.Undecodable, o.WrongPath, o.InvalidHost = 0.01, 0.01, 0.01
	o.Fleet, o.Hub = 0.3, 0.5
	if seeded {
		o.Seed, o.Snapshot, o.Fleet, o.Hub = 0.4, 0.3, 0.5, 0.7
	}
	o.Journal, o.ReplicaPending, o.RouteRow, o.Release, o.OrphanRun, o.OrphanGrant = 0, 0, 0, 0, 0, 0
	return o
}

// The seed sweep filtered against the filter forced off (spec §4), with slot
// failures only on records the filter skips: sparse Specs, where the filter
// often judges nothing, and seeded ones, where every action is taken.
func TestSeedSweepJudgeSelectionDifferential(t *testing.T) {
	for _, seeded := range []bool{false, true} {
		t.Run(fmt.Sprintf("seeded=%v", seeded), func(t *testing.T) { seedSweepDifferential(t, seeded) })
	}
}

func seedSweepDifferential(t *testing.T, seeded bool) {
	var mu sync.Mutex
	filtered, failed, acted, deleted := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	abandoned, finished, fleetDeleted := map[int64]bool{}, map[int64]bool{}, map[int64]bool{}
	t.Cleanup(func() {
		n := len(judgediff.Seeds(t))
		t.Logf("%d of %d seeds judged nothing, %d failed a skipped slot, %d acted: %d abandoned, %d finished, %d deleted snapshots, %d fleet snapshots",
			len(filtered), n, len(failed), len(acted), len(abandoned), len(finished), len(deleted), len(fleetDeleted))
		if n <= 1 {
			return
		}
		thin := len(filtered) < n/10 || len(failed) < n/10
		if seeded {
			thin = len(acted) < n/2 || len(abandoned) < n/5 || len(finished) < n/5 || len(deleted) < n/5 || len(fleetDeleted) < n/10
		}
		if thin {
			t.Errorf("the seeds exercise too little: %d judged nothing, %d failed, %d acted (%d abandoned, %d finished, %d deleted, %d fleet) of %d",
				len(filtered), len(failed), len(acted), len(abandoned), len(finished), len(deleted), len(fleetDeleted), n)
		}
	})
	judgediff.Run(t, "seed-sweep", seedSweepDiffOptions(seeded), func(t *testing.T, sp judgediff.Spec, on bool) (judgediff.Outcome, provision.Coverage) {
		out := newSeedSweepWorld(t, sp, nil).pass(t)
		if !on {
			out.ref = func() seedSweepRef { return seedSweepReference(t, sp, nil) }
		}
		if on && sp.FailSlots != nil {
			mu.Lock()
			if out.cov.Filtered() {
				filtered[sp.Seed] = true
			}
			if len(sp.FailSlots) > 0 {
				failed[sp.Seed] = true
			}
			if len(out.store) > 0 {
				acted[sp.Seed] = true
			}
			r, f := out.snapshotDeletes()
			if len(r) > 0 {
				deleted[sp.Seed] = true
			}
			if len(f) > 0 {
				fleetDeleted[sp.Seed] = true
			}
			if len(out.abandoned()) > 0 {
				abandoned[sp.Seed] = true
			}
			if len(out.finished()) > 0 {
				finished[sp.Seed] = true
			}
			mu.Unlock()
		}
		return out, out.cov
	})
}
