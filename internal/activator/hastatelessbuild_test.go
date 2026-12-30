package activator

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/instancectl"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// An HA instance runs every build under its lock, one that keeps no
// database included (#2202): the box takes the lock, restores, replicates
// and releases as for any build, and only the launch differs.

// stageManifest puts a build's manifest beside its staged file, as staging
// does; digest is the artifact it names.
func stageManifest(t *testing.T, app, version, exe, digest string, stateless bool) {
	t.Helper()
	body := fmt.Sprintf(`{"app":%q,"version":%q,"stateless":%v,"artifacts":{%q:{"sha256":%q}}}`, app, version, stateless, runtime.GOOS+"-"+runtime.GOARCH, digest)
	if err := os.WriteFile(exe+".manifest.json", []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func stageStatelessManifest(t *testing.T, app, version, exe string) {
	t.Helper()
	sum, err := release.FileSHA256Cached(exe)
	if err != nil {
		t.Fatal(err)
	}
	stageManifest(t, app, version, exe, sum, true)
}

// buildsWithoutDB makes the named versions stateless builds of s's app, as
// their verified manifests would, and has the fake app open a database only
// when its launch names one.
func buildsWithoutDB(t *testing.T, s *haSvc, versions ...string) {
	t.Helper()
	s.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
		return slices.Contains(versions, id.Version), "manifest-" + id.Version, nil
	}
	for _, v := range versions {
		stageStatelessManifest(t, s.rt.App, v, filepath.Join(s.b.OptDir, "versions", v, "app"))
	}
	s.ctl.onStart = func() {
		if db := launchDB(readLaunchFile(t, s.b, s.rt, instancectl.RoleRun)); db != "" {
			if err := ensureDB(db); err != nil {
				t.Error(err)
			}
		}
		s.unit.started("inv1")
		t.Cleanup(serveOK(t, s.rt.Socket))
	}
}

// launchDB is the database a launch names, in its arguments or its
// environment.
func launchDB(l instancectl.Launch) string {
	if i := slices.Index(l.Argv, "--db"); i >= 0 {
		return l.Argv[i+1]
	}
	for _, v := range l.Env {
		if db, ok := strings.CutPrefix(v, "CARLOS_DB="); ok {
			return db
		}
	}
	return ""
}

func (s *haSvc) ship(t *testing.T, version string) {
	t.Helper()
	stageLive(t, s.b, s.rt.Host, version)
}

// reread is the row as the box has it now.
func (s *haSvc) reread(t *testing.T) {
	t.Helper()
	row, err := s.b.Registry.Get(s.rt.Host)
	if err != nil || row == nil {
		t.Fatalf("row %v: %v", row, err)
	}
	s.rt = *row
}

// underLock checks e is awake as an HA instance is, under its own lock,
// and was launched with a database or without one.
func (s *haSvc) underLock(t *testing.T, e *actEntry, version string, db bool) {
	t.Helper()
	if v := s.lockView(t); v.Absent || v.Lock.Release != nil {
		t.Fatalf("lock %+v while %s runs, want it held", v, version)
	}
	s.a.mu.Lock()
	g, rep := e.gen, e.rep
	s.a.mu.Unlock()
	if g.Build != version || g.Stateless || g.NoDatabase == db || rep == nil {
		t.Fatalf("%s runs as %+v (replica %v), want database %v and a replica", version, g, rep != nil, db)
	}
	l := readLaunchFile(t, s.b, s.rt, instancectl.RoleRun)
	if got := launchDB(l); (got != "") != db {
		t.Fatalf("%s was launched with %v, env %v; want a database: %v", version, l.Argv, l.Env, db)
	}
}

func (s *haSvc) cleanRelease(t *testing.T) {
	t.Helper()
	if r := s.lockView(t).Lock.Release; r == nil || !r.Clean {
		t.Fatalf("the sleep's release %+v, want a clean marker", r)
	}
}

// The database outlives a build that doesn't use it: the same rows are
// there for the next build that does.
func TestHAStatelessBuildRunsUnderTheLock(t *testing.T) {
	for _, gens := range []string{"", "single"} {
		t.Run("generations "+gens, func(t *testing.T) {
			ctx := context.Background()
			fixedBox(t, gens)
			s := haService(t, "shop.example.com")
			s.ship(t, "v2")
			s.ship(t, "v1")
			buildsWithoutDB(t, s, "v2")
			wake := func(version string, db bool) *actEntry {
				t.Helper()
				e, err := s.wakeForTest(ctx)
				if err != nil {
					t.Fatalf("wake on %s: %v", version, err)
				}
				s.underLock(t, e, version, db)
				return e
			}
			e := wake("v1", true)
			s.insertRows(t, 0, 5)
			s.stopForTest(e)
			s.cleanRelease(t)

			s.ship(t, "v2")
			for range 2 {
				e = wake("v2", false)
				requireRows(t, s, 5)
				s.stopForTest(e)
				s.cleanRelease(t)
			}
			// The fixture's restore without generations is a stand-in.
			away := func() {
				if gens != "" {
					s.loseLocalDB(t)
				}
			}
			away()
			e = wake("v2", false)
			requireRows(t, s, 5)
			s.stopForTest(e)
			s.cleanRelease(t)

			s.ship(t, "v1")
			e = wake("v1", true)
			requireRows(t, s, 5)
			s.insertRows(t, 5, 1)
			s.stopForTest(e)
			away()
			e = wake("v1", true)
			requireRows(t, s, 6)
			s.stopForTest(e)
		})
	}
}

// An app that never had a database wakes, sleeps and wakes again, with the
// row a new instance on such a build is seeded with, and its first build
// with a database finds none before it.
func TestHAInstanceWithoutAnyDatabase(t *testing.T) {
	for _, gens := range []string{"", "single"} {
		t.Run("generations "+gens, func(t *testing.T) {
			fixedBox(t, gens)
			s := haService(t, "shop.example.com")
			setKnob(t, &restoreRootReplica, nothingStored)
			s.ship(t, "v1")
			s.ship(t, "v2")
			buildsWithoutDB(t, s, "v2")
			s.reread(t)
			if err := s.b.Registry.SeedStateless(s.rt, true); err != nil {
				t.Fatal(err)
			}
			s.reread(t)
			for i := range 3 {
				e, err := s.wakeForTest(context.Background())
				if err != nil {
					t.Fatalf("wake %d: %v", i+1, err)
				}
				s.underLock(t, e, "v2", false)
				s.stopForTest(e)
				s.cleanRelease(t)
				s.noDatabase(t)
				s.reread(t)
			}
			s.ship(t, "v1")
			e, err := s.wakeForTest(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			s.underLock(t, e, "v1", true)
			s.insertRows(t, 0, 2)
			s.stopForTest(e)
			if gens != "" {
				s.loseLocalDB(t)
			}
			if e, err = s.wakeForTest(context.Background()); err != nil {
				t.Fatal(err)
			}
			requireRows(t, s, 2)
			s.stopForTest(e)
		})
	}
}

// A swap to such a build keeps the instance's one lease and replica, in
// either mode, and runs nothing beside them. One back from it is a hold
// whatever the policy asks: only a whole wake readies the database.
func TestHASwapToAStatelessBuildKeepsTheLease(t *testing.T) {
	for _, mode := range []SwapMode{ModeOverlap, ModeHold} {
		for _, first := range []bool{false, true} { // whether v1 keeps no database
			t.Run(fmt.Sprintf("%s, first stateless %v", mode, first), func(t *testing.T) {
				r := newWakeRelRig(t)
				wireStatelessRig(r)
				r.rt.HA = true
				r.routes.set(r.rt)
				r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
					return (id.Version == "v1") == first, "manifest-" + id.Version, nil
				}
				if first { // the row's good build, as the box keeps it: with its manifest beside it
					stageStatelessManifest(t, r.rt.App, r.good.Version, r.good.StagedPath)
				}
				r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
				r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
				serving := func(build string, noDB bool) (Rep, Gen) {
					t.Helper()
					r.a.mu.Lock()
					defer r.a.mu.Unlock()
					e := r.a.entries[r.rt.Host]
					if e == nil {
						t.Fatalf("nothing serves %s", build)
					}
					if e.gen.Build != build || e.gen.Stateless || e.gen.NoDatabase != noDB || e.rep == nil {
						t.Fatalf("serving %+v (replica %v), want %s under the lease, without a database: %v", e.gen, e.rep != nil, build, noDB)
					}
					return e.rep, e.gen
				}
				if err := waitErr(t, r.wake(r.a)); err != nil {
					t.Fatal(err)
				}
				rep, _ := serving("v1", first)
				at := r.toNext()
				at.Mode = r.a.EffectiveMode(at.Host, mode)
				want := mode
				if first {
					want = ModeHold
				}
				res := r.a.Swap(context.Background(), at, func(string) uint64 { return 1 })
				if res.Outcome != SwapDone || res.Mode != want {
					t.Fatalf("swap: %+v, want it done in %s", res, want)
				}
				after, _ := serving("v2", !first)
				if want == ModeOverlap && after != rep {
					t.Fatal("an overlap changed the replica")
				}
				acquires, _, _ := r.b.counts()
				if n := map[SwapMode]int{ModeOverlap: 1, ModeHold: 2}[want]; acquires != n {
					t.Fatalf("%d leases taken, want %d", acquires, n)
				}
			})
		}
	}
}

// A box whose row still says ordinary starts nothing beside the lock once
// the record says HA, and its next wake takes the lock.
func TestStatelessStartFromARowBehindAnHARecord(t *testing.T) {
	for _, seen := range []string{"at the release", "at the exec"} {
		t.Run(seen, func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			observed, exec := r.a.cfg.ReplicaRecord, r.a.cfg.Record
			ha := func(read func(context.Context, registry.Route) (RecordFacts, error)) func(context.Context, registry.Route) (RecordFacts, error) {
				return func(ctx context.Context, rt registry.Route) (RecordFacts, error) {
					f, err := read(ctx, rt)
					f.HA = true
					return f, err
				}
			}
			r.a.cfg.Record = ha(exec)
			if seen == "at the release" {
				r.a.cfg.ReplicaRecord = ha(observed)
			}
			marked := &haMarkBackend{statelessWakeBackend: &statelessWakeBackend{r.b, &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}}}
			r.a.backend = marked
			r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
			if err := waitErr(t, r.wake(r.a)); !errors.Is(err, ErrFenced) {
				t.Fatalf("the wake: %v, want ErrFenced", err)
			}
			if n := len(r.b.started()); n != 0 {
				t.Fatalf("%d starts beside the lock", n)
			}
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			if acquires, _, _ := r.b.counts(); acquires != 1 {
				t.Fatalf("%d leases taken by the next wake, want 1", acquires)
			}
		})
	}
}

// haMarkBackend classifies as ExecBackend does: the row, or a mark.
type haMarkBackend struct {
	*statelessWakeBackend
	marked atomic.Bool
}

func (b *haMarkBackend) MarkHA(string) { b.marked.Store(true) }
func (b *haMarkBackend) IsHA(_ context.Context, rt registry.Route) (bool, error) {
	return rt.HA || b.marked.Load(), nil
}

// An HA instance is started with a database only on evidence that its build
// uses one: a build that doesn't would refuse the argument.
func TestHABuildNeedsEvidenceOfItsDatabase(t *testing.T) {
	const canonical, sibling = "canonical-digest", "sibling-digest"
	ordinary := func(rt *registry.Route) { rt.HA = false }
	for _, tc := range []struct {
		name    string
		row     func(*registry.Route)
		marked  bool   // HA on this box, though the row says ordinary
		sibling string // the manifest staged beside the build
		read    error  // the canonical manifest's read
		says    bool   // that manifest's declaration
		planned bool   // the planner looked, and found no manifest
		other   bool   // the sibling names other bytes
		want    storage
		wantErr error
	}{
		{name: "sibling gone", says: true, want: storage{ha: true, noDatabase: true, digest: canonical}},
		{name: "sibling gone, planned without a manifest", says: true, planned: true, want: storage{ha: true, noDatabase: true, digest: canonical}},
		{name: "sibling says stateless", sibling: "true", read: errors.New("not asked for"), want: storage{ha: true, noDatabase: true, digest: sibling}},
		{name: "marked here, the row behind", row: ordinary, marked: true, sibling: "true", want: storage{ha: true, noDatabase: true, digest: sibling}},
		{name: "sibling says it has one", sibling: "false", read: errors.New("not asked for"), want: storage{ha: true, digest: sibling}},
		{name: "sibling of other bytes", sibling: "false", other: true, says: true, want: storage{ha: true, noDatabase: true, digest: canonical}},
		{name: "sibling of other bytes, the store has none", sibling: "false", other: true, read: fmt.Errorf("read: %w", os.ErrNotExist), wantErr: errStorageDeclaration},
		{name: "sibling gone, the store has one with a database", want: storage{ha: true, digest: canonical}},
		{name: "a build from before manifests", read: fmt.Errorf("read: %w", os.ErrNotExist), want: storage{ha: true}},
		{name: "nothing can be read", read: errors.New("store down"), wantErr: errStorageDeclaration},
		{name: "ordinary, nothing can be read", row: ordinary, read: errors.New("store down")},
	} {
		for _, wake := range []string{"good build", "unplanned", "first"} {
			t.Run(tc.name+", "+wake, func(t *testing.T) {
				r := newWakeRelRig(t)
				rt, id := r.rt, r.good
				rt.HA = true
				if tc.row != nil {
					tc.row(&rt)
				}
				b := &haMarkBackend{statelessWakeBackend: &statelessWakeBackend{r.b, &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}}}
				b.marked.Store(tc.marked)
				r.a.backend = b
				want := tc.want
				if tc.sibling != "" {
					digest := id.Digest
					if tc.other {
						digest = strings.Repeat("0", 64)
					}
					stageManifest(t, rt.App, id.Version, id.StagedPath, digest, tc.sibling == "true")
					sum, err := release.FileSHA256Cached(id.StagedPath + ".manifest.json")
					if err != nil {
						t.Fatal(err)
					}
					if want.digest == sibling {
						want.digest = sum
					}
				}
				r.a.StorageDeclaration = func(_ context.Context, asked registry.Route, _ release.StagedIdentity) (bool, string, error) {
					if tc.read != nil {
						if !asked.Stateless { // as storageDeclaration answers for a row that says ordinary
							return false, "", nil
						}
						return false, "", tc.read
					}
					return tc.says, canonical, nil
				}
				ctx := context.Background()
				if wake != "good build" {
					rt.GoodVersion, rt.GoodDigest = "", ""
				}
				if wake == "unplanned" {
					ctx = context.WithValue(ctx, unplannedStorageKey{}, true)
				}
				if tc.planned {
					ctx = withDeclarations(ctx, rt, []release.RuntimeSelection{{Identity: id}})
				}
				got, err := r.a.storageMode(ctx, rt, id)
				if !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) || got != want {
					t.Fatalf("%+v, %v; want %+v, %v", got, err, want, tc.wantErr)
				}
			})
		}
	}
}

// A seed is for the first build that uses the database: one that doesn't
// starts without running it, and leaves it to the build that does.
func TestHASeedWaitsForABuildWithADatabase(t *testing.T) {
	for _, gens := range []string{"", "single"} {
		t.Run("generations "+gens, func(t *testing.T) {
			fixedBox(t, gens)
			s := haService(t, "shop.example.com")
			setKnob(t, &restoreRootReplica, nothingStored)
			s.ship(t, "v1")
			s.ship(t, "v2")
			buildsWithoutDB(t, s, "v2")
			s.rt.Seed = `["seed"]`
			if err := s.b.Registry.Upsert(s.rt); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				e, err := s.wakeForTest(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				s.underLock(t, e, "v2", false)
				s.stopForTest(e)
				s.noDatabase(t)
			}
			s.ship(t, "v1")
			if _, err := s.wakeForTest(context.Background()); err == nil || !strings.Contains(err.Error(), "seed "+s.rt.Host) {
				t.Fatalf("the first build with a database: %v, want its seed run (this rig's fails)", err)
			}
		})
	}
}

// noDatabase checks the box holds no database for s's host.
func (s *haSvc) noDatabase(t *testing.T) {
	t.Helper()
	if _, err := os.Lstat(s.b.pathsFor(s.rt).dbPath); !os.IsNotExist(err) {
		t.Fatalf("a database was made for a build that keeps none: %v", err)
	}
}

// The lock, not the row, can be what says HA: the classification read
// before the acquire is not kept past it.
func TestAStorageAnswerEndsWithItsClassification(t *testing.T) {
	r := newWakeRelRig(t)
	rt, id := r.rt, r.good
	b := &haMarkBackend{statelessWakeBackend: &statelessWakeBackend{r.b, &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}}}
	r.a.backend = b
	r.a.StorageDeclaration = func(_ context.Context, asked registry.Route, _ release.StagedIdentity) (bool, string, error) {
		return true, "canonical-digest", nil
	}
	ctx := withStorageMode(context.Background(), rt, id, storage{}) // as a good build's shortcut answers for an ordinary row
	if got, err := r.a.storageMode(ctx, rt, id); err != nil || got != (storage{}) {
		t.Fatalf("before the acquire: %+v, %v", got, err)
	}
	b.MarkHA(rt.Host)
	want := storage{ha: true, noDatabase: true, digest: "canonical-digest"}
	got, err := r.a.storageMode(ctx, rt, id)
	if err != nil || got != want {
		t.Fatalf("after it: %+v, %v; want %+v", got, err, want)
	}
	rt.Stateless = true // a row that says so doesn't make a second read refuse
	ctx = withStorageMode(context.Background(), rt, id, storage{ha: true})
	if got, err := r.a.storageMode(ctx, rt, id); err != nil || got != (storage{ha: true}) {
		t.Fatalf("read twice: %+v, %v", got, err)
	}
}

// relRouteBackend keeps the row each release command's environment is for.
type relRouteBackend struct {
	*statelessWakeBackend
	rows []registry.Route
}

func (b *relRouteBackend) ReleaseEnv(ctx context.Context, rt registry.Route) (map[string]string, error) {
	b.rows = append(b.rows, rt)
	return b.statelessWakeBackend.ReleaseEnv(ctx, rt)
}

// The release command of a swap is given its own build's storage, whatever
// the row says of the build before it. Over a build without a database it
// runs in the hold's wake, and an overlap asked for there runs none.
func TestHASwapReleaseHasItsBuildsStorage(t *testing.T) {
	for _, first := range []bool{false, true} { // whether v1 keeps no database
		t.Run(fmt.Sprintf("first stateless %v", first), func(t *testing.T) {
			r := newWakeRelRig(t)
			wireStatelessRig(r)
			r.rt.HA, r.rt.Stateless = true, first
			r.routes.set(r.rt)
			r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
				return (id.Version == "v1") == first, "manifest-" + id.Version, nil
			}
			b := &relRouteBackend{statelessWakeBackend: &statelessWakeBackend{r.b, &fakeWorkerBackend{killBackend: &killBackend{fakeBackend: r.b.fakeBackend}}}}
			r.a.backend = b
			r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			rep := newOwnedRep(&fakeRep{}, time.Now().Add(time.Hour))
			t.Cleanup(func() { rep.timer.Stop() })
			r.a.mu.Lock()
			r.a.entries[r.rt.Host].rep = rep
			r.a.mu.Unlock()
			at := r.toNext()
			if first {
				if res := r.a.Swap(context.Background(), at, func(string) uint64 { return 1 }); res.Outcome != SwapAbandoned || len(b.rows) != 0 {
					t.Fatalf("overlap: %+v with releases %+v, want it abandoned with none", res, b.rows)
				}
			}
			at.Mode = r.a.EffectiveMode(at.Host, at.Mode)
			swapped := make(chan SwapResult, 1)
			go func() { swapped <- r.a.Swap(context.Background(), at, func(string) uint64 { return 1 }) }()
			select {
			case u := <-r.b.units:
				u.done("exited", "0", "success")
			case res := <-swapped:
				t.Fatalf("no release ran: %+v", res)
			}
			if res := <-swapped; res.Outcome != SwapDone {
				t.Fatalf("swap: %+v", res)
			}
			if len(b.rows) != 1 || b.rows[0].LaunchedWithoutDatabase() == first {
				t.Fatalf("release rows %+v, want one with a database: %v", b.rows, first)
			}
		})
	}
}

// nothingStored is restoreRootReplica over an empty replica: like the real
// one, it sets the local copy aside before it makes the new directory.
func nothingStored(_ context.Context, dbPath, _, _, _ string, clear func() error) (bool, error) {
	return false, errors.Join(clear(), os.MkdirAll(filepath.Dir(dbPath), 0o700))
}

// seedRig is an HA instance with a seed that has never had a database. v1
// uses one and v2 doesn't, or the other way round.
func seedRig(t *testing.T, databaseBuild string) *wakeRelRig {
	t.Helper()
	r := newWakeRelRig(t)
	wireStatelessRig(r)
	r.rt.HA, r.rt.Seed, r.rt.Runtime = true, `["seed"]`, ""
	r.rt.GoodVersion, r.rt.GoodDigest = "", ""
	r.routes.set(r.rt)
	r.b.restoreFresh = true
	r.b.setIdentity("v1") // as the exec backend, which knows the build before it seeds
	r.b.procs["v2"] = map[string]release.Process{release.ProcessWeb: {Command: []string{"serve"}}}
	r.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
		return id.Version != databaseBuild, "manifest-" + id.Version, nil
	}
	return r
}

// toNext is the attempt that moves the rig's instance onto v2, an overlap as
// the policy asks for one.
func (r *wakeRelRig) toNext() Attempt {
	return Attempt{Host: r.rt.Host, Build: r.next.Version, StagedPath: r.next.StagedPath, Digest: r.next.Digest, Mode: ModeOverlap, SchedRev: 1}
}

// The first build with a database can arrive while one without is awake. An
// overlap has no step that seeds, so it is made a hold, whose wake does. The
// seed command comes from the app's manifest, so it can reach the row while
// the build that needs none is awake.
func TestHASwapToTheFirstDatabaseBuildSeeds(t *testing.T) {
	for _, c := range []struct {
		name, atWake, atSwap string
		seeds                int
	}{
		{"seed at the wake", `["seed"]`, `["seed"]`, 1},
		{"seed after the wake", "", `["seed"]`, 1},
		{"no seed", "", "", 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := seedRig(t, "v2")
			r.rt.Seed = c.atWake
			r.routes.set(r.rt)
			r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
			if err := waitErr(t, r.wake(r.a)); err != nil {
				t.Fatal(err)
			}
			if n := r.b.seedCount(); n != 0 {
				t.Fatalf("%d seeds run for a build without a database", n)
			}
			r.rt.Seed = c.atSwap
			r.routes.set(r.rt)
			at := r.toNext()
			at.Mode = r.a.EffectiveMode(at.Host, at.Mode)
			if at.Mode != ModeHold {
				t.Fatalf("the attempt's mode is %s, want hold", at.Mode)
			}
			res := r.a.Swap(context.Background(), at, func(string) uint64 { return 1 })
			if n := r.b.seedCount(); res.Outcome != SwapDone || res.Mode != ModeHold || n != c.seeds {
				t.Fatalf("swap %+v with %d seeds run, want it done in a hold with %d", res, n, c.seeds)
			}
		})
	}
}

// A wake can finish while an attempt is being prepared. What that wake put
// in place decides at the admission: the overlap is refused, nothing of its
// build runs, and the scheduler's next one is a hold.
func TestHAOverlapIsRefusedOnceAWakeLeftNoDatabase(t *testing.T) {
	r := seedRig(t, "v2")
	r.setPlan(WakePlan{Boot: r.good, Mode: ModeOverlap})
	waking, finish := make(chan struct{}), make(chan struct{})
	r.a.genHealth = func(_ context.Context, g Gen) error {
		if g.Build == "v1" {
			close(waking)
			<-finish
		}
		return nil
	}
	woke := r.wake(r.a)
	select {
	case <-waking:
	case <-time.After(10 * time.Second):
		t.Fatal("the wake never reached its health check")
	}
	at := r.toNext()
	if at.Mode = r.a.EffectiveMode(at.Host, at.Mode); at.Mode != ModeOverlap {
		t.Fatalf("a waking instance's attempt is %s, want overlap", at.Mode)
	}
	declared, finished := r.a.StorageDeclaration, false
	r.a.StorageDeclaration = func(ctx context.Context, rt registry.Route, id release.StagedIdentity) (bool, string, error) {
		if id.Version == "v2" && !finished {
			finished = true
			close(finish)
			if err := waitErr(t, woke); err != nil {
				t.Error(err)
			}
		}
		return declared(ctx, rt, id)
	}
	res := r.a.Swap(context.Background(), at, func(string) uint64 { return 1 })
	g, ok := r.a.Current(at.Host)
	if n := r.b.seedCount(); !finished || res.Outcome != SwapAbandoned || res.Executed || !ok || g.Build != "v1" || n != 0 {
		t.Fatalf("swap %+v, serving %+v (%v) with %d seeds run; want it abandoned and v1 left alone", res, g, ok, n)
	}
	at.Mode = r.a.EffectiveMode(at.Host, ModeOverlap)
	res = r.a.Swap(context.Background(), at, func(string) uint64 { return 1 })
	if n := r.b.seedCount(); at.Mode != ModeHold || res.Outcome != SwapDone || n != 1 {
		t.Fatalf("the next attempt, a %s: %+v with %d seeds run; want a hold, done, seeded once", at.Mode, res, n)
	}
}

// A first wake that falls back from a build without a database to one with
// it starts over, so that the seed runs before that build does.
func TestHAFallbackToTheFirstDatabaseBuildSeeds(t *testing.T) {
	r := seedRig(t, "v1")
	r.setPlan(WakePlan{Boot: r.next, Mode: ModeOverlap, FirstWake: true, Fallback: &r.good})
	r.a.genHealth = func(_ context.Context, g Gen) error {
		if g.Build == "v2" {
			return errors.New("GET / answered 500")
		}
		return nil
	}
	if err := waitErr(t, r.wake(r.a)); err != nil {
		t.Fatal(err)
	}
	g, ok := r.a.Current(r.rt.Host)
	if n := r.b.seedCount(); !ok || g.Build != "v1" || g.NoDatabase || n != 1 {
		t.Fatalf("serving %+v (%v) with %d seeds run, want v1 with its database, seeded once", g, ok, n)
	}
}

// Every start of an HA instance's worker has its own build's storage: a
// restart and a move onto another build as much as the wake.
func TestHAWorkerRestartHasItsBuildsStorage(t *testing.T) {
	s := haSidecarService(t)
	s.ship(t, "v1")
	s.ship(t, "v2")
	s.a.StorageDeclaration = func(_ context.Context, _ registry.Route, id release.StagedIdentity) (bool, string, error) {
		return id.Version == "v2", "manifest-" + id.Version, nil
	}
	writeConfigEnv(t, s.b, s.rt, "CARLOS_DB=/set/by/the/env/file\n")
	onStart := s.ctl.onStart
	started := make(chan string, 8)
	s.ctl.onStart = func() {
		onStart()
		started <- launchDB(readLaunchFile(t, s.b, s.rt, instancectl.RoleRun))
	}
	launched := func(what string, db bool) {
		t.Helper()
		select {
		case got := <-started:
			if (got != "") != db {
				t.Fatalf("%s was launched with database %q, want one: %v", what, got, db)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s did not start", what)
		}
	}
	if err := s.a.WakeWorker(s.rt); err != nil {
		t.Fatal(err)
	}
	launched("the wake on v2", false)
	restart := func(onto *release.StagedIdentity) {
		t.Helper()
		s.a.mu.Lock()
		e := s.a.entries[s.rt.Host]
		s.a.respawnWorkerLocked(e, e.proc, "test: a restart", onto)
		done := e.respawnDone
		s.a.mu.Unlock()
		<-done
	}
	v2 := s.a.entryServing(s.rt.Host)
	restart(&v2)
	launched("the restart of v2", false)
	s.ship(t, "v1")
	restart(nil)
	launched("the move to v1", true)
}

// A manifest that is there but can't be used is not a missing one: a build
// is taken to be from before manifests only when neither has ever existed.
func TestHAUnusableSiblingIsNotAMissingOne(t *testing.T) {
	breaks := map[string]func(t *testing.T, path string){
		"malformed":       func(t *testing.T, path string) { writeTestFile(t, path, "{") },
		"another version": func(t *testing.T, path string) { writeTestFile(t, path, `{"app":"shop","version":"v9"}`) },
		"a dangling link": func(t *testing.T, path string) {
			if err := os.Symlink(path+".gone", path); err != nil {
				t.Fatal(err)
			}
		},
		"unreadable": func(t *testing.T, path string) {
			if err := os.Mkdir(path, 0o700); err != nil { // a read of it fails for root too
				t.Fatal(err)
			}
		},
	}
	for name, spoil := range breaks {
		for _, store := range []string{"none", "stateless", "no reader"} {
			t.Run(name+", store "+store, func(t *testing.T) {
				r := newWakeRelRig(t)
				r.rt.HA = true
				spoil(t, r.good.StagedPath+".manifest.json")
				r.a.StorageDeclaration = func(context.Context, registry.Route, release.StagedIdentity) (bool, string, error) {
					if store == "none" {
						return false, "", fmt.Errorf("read: %w", os.ErrNotExist)
					}
					return true, "canonical-digest", nil
				}
				if store == "no reader" {
					r.a.StorageDeclaration = nil
				}
				got, err := r.a.storageMode(context.Background(), r.rt, r.good)
				if store == "stateless" {
					if want := (storage{ha: true, noDatabase: true, digest: "canonical-digest"}); err != nil || got != want {
						t.Fatalf("%+v, %v; want %+v", got, err, want)
					}
					return
				}
				if !errors.Is(err, errStorageDeclaration) {
					t.Fatalf("%+v, %v; want a refusal", got, err)
				}
			})
		}
	}
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}
