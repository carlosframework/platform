//go:build linux

package host

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"crypto/sha256"
	"encoding/hex"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/cgroup"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/instancekey"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/lease/leasetest"
	"github.com/carlosframework/platform/internal/moves"
	"github.com/carlosframework/platform/internal/moves/archive"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The offline move's landing, open on the target and the target's revert
// (Task 5 of docs/superpowers/plans/2026-10-20-offline-operator-move.md),
// tested through the functions the agent calls (newMovesWorker, armOffline,
// reconcileSerializedWith, the edges-file writer and movesPass), over one
// DirStore for the deployment bucket, leasetest's S3 server for the data
// buckets data-ie and data-uk, real registries, a real litestream replica,
// the real archive, the real held render and the exec backend's real launch
// composition.
//
// The seal is Task 4's: the source box ie-a runs the sealer step
// (offlineSealerStep, through offlineRound) over T4's seal world, so the
// staged replica, the archive, its manifest, the timers snapshot, the env
// report and seal.json are exactly what the sealer writes.

const (
	landKeyValue = "the-instance-key" // the key sealWorld.instance writes
	landStore    = "shop-store-ie"
	landSecret   = "store-secret-value"
)

// landS3 reads the data buckets' model directly.
type landS3 struct{ f *leasetest.VersionedBucket }

// current is the current objects under prefix in bucket.
func (s *landS3) current(t *testing.T, bucket, prefix string) map[string][]byte {
	t.Helper()
	vers, err := s.f.ListVersions(context.Background(), bucket, prefix)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]byte{}
	for _, v := range vers {
		if v.IsLatest && !v.DeleteMarker {
			body, _ := s.f.Current(bucket, v.Key)
			out[v.Key] = body
		}
	}
	return out
}

// landOpts shapes the source: configKey sets the instance key in the app's
// configuration (and none in <host>.env), noFiles gives the host no files
// directory, noEnv no <host>.env (so it wants a configKey), nested makes it
// a nested row with the launch descriptors a real nested host keeps.
type landOpts struct {
	configKey string
	noFiles   bool
	noEnv     bool
	nested    bool
	// judged arms every box with a lifetime judge, as a claims-off agent
	// arms newBoxJudge's (the end-to-end test's claims-off variant).
	judged bool
	// lifetime is judged with the record created through its lifetime: the
	// host's incarnation slot at 1, live, then the record at incarnation 1
	// (the create protocol's order, self-serve moves plan 1 Task 3).
	lifetime bool
	// incarnation creates the record at that incarnation with no slot, as
	// a claims-on box (no judge) sees one; only without judged or lifetime.
	incarnation uint64
	// poolBox adds uk-pool beside uk-box in uk, a capable box that serves
	// only the named pool cohort1 (CARLOS_POOLS=cohort1), as leo did on dev
	// (amadan #413). Only the end-to-end world reads it.
	poolBox bool
	// staged pre-copies the replica (offline-staging) before the stop.
	staged bool
}

// landWorld is offHost at home (ie-a, data-ie) moving to uk (uk-box,
// data-uk), with a real database replica, a files directory, an env file
// carrying the instance key, an app config bundle carrying the store
// binding, timers, a NextDue, a replication rung and a promoted release,
// sealed by the real sealer.
type landWorld struct {
	t    *testing.T
	sw   *sealWorld
	wd   *offWorld
	s3   *landS3
	ie   *offBox
	uk   *offBox
	ukEB *activator.ExecBackend

	relPriv ed25519.PrivateKey

	seal    moves.OfflineReport
	sealRaw []byte
	src     provision.MoveSource

	opts landOpts
	// stay is what an earlier residence left at the host's own location in
	// data-uk (olderStay); nil when it was never there.
	stay map[string][]byte
	// The source's files directory, env file and config file.
	srcFiles, srcEnv, srcConfig string
}

func newLandWorld(t *testing.T) *landWorld { return newLandWorldWith(t, landOpts{}) }

func newLandWorldWith(t *testing.T, opts landOpts) *landWorld {
	t.Helper()
	ctx := context.Background()
	sw := newSealWorld(t)
	lw := &landWorld{t: t, sw: sw, wd: sw.offWorld, s3: &landS3{f: sw.fake}, ie: sw.ie, uk: sw.uk, opts: opts}
	seed, pub, err := release.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	if lw.relPriv, err = release.ParseSigningKey(seed, "test"); err != nil {
		t.Fatal(err)
	}
	shipVersion(t, sw.s, sw.acct, "app", sealVersion)
	shipVersion(t, sw.s, sw.acct, "app", "v2")
	lw.promote(sealVersion)
	lw.bundle(landStore)
	lw.uk.env["CARLOS_HIBERNATE_REGION"] = sealUKRegion
	lw.uk.env["CARLOS_RELEASE_PUBKEY"] = pub
	lw.ukEB = &activator.ExecBackend{ServedPools: testSharedPoolEvidence, DataDir: lw.uk.dd, OptDir: lw.uk.opt, Region: "uk"}
	lw.arm(lw.uk)

	// The source at rest, as a box that has served it.
	ie := lw.ie
	sw.instance(ie)
	lw.srcFiles, lw.srcEnv, lw.srcConfig = filepath.Join(ie.dd, offHost), filepath.Join(ie.dd, offHost+".env"), filepath.Join(ie.dd, offHost+".config.env")
	if opts.nested {
		raw := sw.nest(ie)
		lw.srcFiles, lw.srcEnv, lw.srcConfig = filepath.Join(raw, offHost), filepath.Join(raw, offHost+".env"), filepath.Join(raw, offHost+".config.env")
		for _, name := range []string{"launch.run.json", "launch.seed.json", "launch.gen.7.json"} {
			writeFile(t, filepath.Join(raw, name), "{}")
		}
		// The source's env pin is composed from the instance directory's
		// own env and config files, as the agent's exec backend reads them
		// through the instance mount. The fixture's mount is a symlink,
		// which the nested reader refuses (and the seal world's backend,
		// with no socket directory, classifies the row foreign and reads
		// the flat paths), so here the raw directory stands in for the
		// mount: the same two files, composed by the same code.
		ie.w.cfg.LaunchLayers = func(rt registry.Route) (map[string]string, map[string]bool, []string, error) {
			rt.DBPath, rt.Socket = provision.DefaultDBPath(raw, rt.Host), filepath.Join(provision.SocketDir, rt.Host+".sock")
			return (&activator.ExecBackend{ServedPools: testSharedPoolEvidence, DataDir: raw}).LaunchLayers(rt)
		}
	}
	if opts.configKey != "" {
		writeFile(t, lw.srcEnv, "CARLOS_ADMIN_TOKEN=token\n")
	}
	if opts.noFiles {
		if err := os.RemoveAll(lw.srcFiles); err != nil {
			t.Fatal(err)
		}
	}
	if opts.noEnv {
		if err := os.Remove(lw.srcEnv); err != nil {
			t.Fatal(err)
		}
	}

	// start and the source's hold; its config rendered held from the bundle
	// (as SyncExec renders it at rest); seal; the sealer's pass.
	if opts.staged {
		sw.stage()
		sw.mustStagePass(ie)
		sw.move(provision.OfflineStartStaged(offID, "op@example.com", sw.clock()))
		ie.tick()
		sw.move(provision.OfflineSeal(offID, "ie-a", []string{"ie-a"}))
	} else {
		sw.startAndSeal("ie-a", ie)
	}
	hr, err := ie.w.cfg.RenderHeld(ctx, sw.s, *ie.row(offHost), offID, nil, func(string) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if hr.Path != lw.srcConfig {
		// The nested fixture's sockets are not production's, so the render
		// took the flat path; production renders into the instance
		// directory, which is where the row's launch reads it.
		if err := os.Rename(hr.Path, lw.srcConfig); err != nil {
			t.Fatal(err)
		}
	}
	sw.mustPass(ie)
	rec := sw.record()
	if rec.Move.State != provision.OfflineSealed {
		t.Fatalf("not sealed: %+v (%+v)", rec.Move, sw.report(moves.OfflineRoleSealer, "ie-a").Items)
	}
	var ok bool
	if lw.seal, lw.sealRaw, ok = sw.sealRecord(); !ok {
		t.Fatal("no seal.json")
	}
	lw.src = *rec.Move.Source
	return lw
}

// arm wires the target box as armMovesPass would, over its own data bucket.
func (lw *landWorld) arm(b *offBox) {
	bucket, region := b.getenv("CARLOS_HIBERNATE_BUCKET"), b.getenv("CARLOS_HIBERNATE_REGION")
	b.svc = activator.New(activator.Config{Bucket: bucket, Idle: time.Hour}, &fakeWakeBackend{}, b.reg)
	cfg := moveCfg{Judge: b.wd.judge, Region: b.region, Box: b.name, DataDir: b.dd, OptDir: b.opt, Quiesced: b.svc.Quiesced, Route: b.reg.Get, Now: b.wd.clock,
		OwnBucket: bucket, OwnBucketRegion: region, OwnPrefix: sealPrefix,
		Mirror: func(ctx context.Context, dst string) (lease.MirrorStore, error) {
			return lease.NewS3Mirror(ctx, region, dst)
		}}
	armOffline(&cfg, b.dd, b.reg, b.svc, nil, hostwrite.Config{}, b.getenv)
	cfg.Offline = newOfflineView(cfg, nil)
	cfg.ReleaseHold = releaseHeld(b.reg, nil)
	cfg.ReleaseHoldSeq = releaseHeldSeq(b.reg, nil)
	cfg.Procs = func(host string) (int, error) { return cgroup.HostProcs(b.cg, host, "") }
	cfg.LaunchLayers = lw.ukEB.LaunchLayers
	b.w = newMovesWorker(cfg)
}

// restart is an agent restart on the target: a fresh activator and worker
// over the same registry, data directory and buckets.
func (lw *landWorld) restart() { lw.arm(lw.uk) }

func (lw *landWorld) promote(v string) {
	lw.t.Helper()
	if err := release.Promote(context.Background(), lw.wd.s, lw.relPriv, lw.wd.acct, "app", "stable", v); err != nil {
		lw.t.Fatal(err)
	}
}

// bundle writes the app's config: the store binding, its secret and a
// setting, and the instance key when the world's configuration sets it.
func (lw *landWorld) bundle(store string) {
	lw.t.Helper()
	env, err := appconfig.SealBound(lw.sw.priv.PublicKey(), appconfig.Binding{Account: lw.wd.acct, App: "app"}, []byte(landSecret))
	if err != nil {
		lw.t.Fatal(err)
	}
	m := appconfig.Manifest{Schema: 1, App: "app", Vars: map[string]appconfig.Var{
		"STORE_BUCKET":     {Kind: "env", Value: store},
		"STORE_ENDPOINT":   {Kind: "env", Value: "https://store.example.com"},
		"STORE_SECRET_KEY": {Kind: "secret", Envelope: env},
		"FEATURE":          {Kind: "env", Value: "on"},
	}}
	if lw.opts.configKey != "" {
		m.Vars[instancekey.Var] = appconfig.Var{Kind: "env", Value: lw.opts.configKey}
	}
	if err := moves.PutReplace(context.Background(), lw.wd.s, appconfig.Key(lw.wd.acct, "app"), mustJSON(lw.t, m)); err != nil {
		lw.t.Fatal(err)
	}
}

// flipAndLand flips the record and runs the target box's ticks.
func (lw *landWorld) flipAndLand(ticks int) {
	lw.wd.flip()
	for range ticks {
		lw.uk.tick()
	}
}

func (lw *landWorld) report() moves.OfflineReport {
	lw.t.Helper()
	return lw.wd.report(moves.OfflineRoleTarget, "uk-box")
}

func (lw *landWorld) state() string {
	lw.t.Helper()
	rec := lw.wd.record()
	if rec.Move == nil {
		return ""
	}
	return rec.Move.State
}

// requireLanded is the happy landing's state: offline-landed, every landing
// item OK in a landed report, the row held landing by the move, the edges
// file not listing the host, and nothing ever taking the target's lease.
func (lw *landWorld) requireLanded() {
	t := lw.t
	t.Helper()
	if st := lw.state(); st != provision.OfflineLanded {
		t.Fatalf("state %q, want %q; report %+v", st, provision.OfflineLanded, lw.report().Items)
	}
	r := lw.report()
	if ok, bad := r.ItemsOK(moves.OfflineOwnerLanding); !ok || r.Phase != moves.OfflinePhaseLanded {
		t.Fatalf("phase %s, not OK: %v (%+v)", r.Phase, bad, r.Items)
	}
	if len(r.Items) != len(moves.OfflineOwned(moves.OfflineOwnerLanding)) {
		t.Fatalf("report carries %d items, want every landing item", len(r.Items))
	}
	if r.Admission != lw.src.Evidence {
		t.Fatalf("the landed report names admission %q, want the seal's evidence %q", r.Admission, lw.src.Evidence)
	}
	if !reflect.DeepEqual(r.Staged, lw.seal.Staged) {
		t.Fatalf("the report's verified listing %v, the seal's %v", keysOf(r.Staged), keysOf(lw.seal.Staged))
	}
	rt := lw.uk.row(offHost)
	if rt == nil || rt.Status != "landing" || rt.HoldOp != offID {
		t.Fatalf("target row %+v", rt)
	}
	lw.uk.edges()
	if lw.uk.lists(offHost) {
		t.Fatal("the edges file lists the host before open")
	}
	lw.requireNoTargetLease()
}

// requireNoTargetLease: before open, nothing has written under data-uk
// instances/ but, at most, a lifted tombstone (a stale one the landing
// lifted), an older stay is untouched, and the host's lock is free.
func (lw *landWorld) requireNoTargetLease() {
	lw.t.Helper()
	loc := activator.HibernatePrefix(sealPrefix, offHost)
	own := lw.s3.current(lw.t, sealUK, "instances/")
	delete(own, loc+"/lock.json")
	if len(own) != len(lw.stay) || len(own) > 0 && !reflect.DeepEqual(own, lw.stay) {
		lw.t.Fatalf("data-uk holds %v before open, want %v", keysOf(own), keysOf(lw.stay))
	}
	_, owner, expires, err := lease.LockState(context.Background(), sealUK, loc, sealUKRegion)
	if err != nil || !(owner == "" || lease.IsLiftedTombstone(owner, expires)) {
		lw.t.Fatalf("the target's lock is %q until %v (%v)", owner, expires, err)
	}
}

func keysOf[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// tree is every regular file and symlink under dir with its content's
// sha256, every directory with its mode: what a pass may not change. The
// registry is left out (its file changes on every reconcile).
func tree(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if strings.HasPrefix(rel, "registry.db") {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			out[rel+"/"] = info.Mode().String()
		case info.Mode().IsRegular():
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(b)
			out[rel] = hex.EncodeToString(sum[:]) + " " + info.Mode().String()
		default:
			out[rel] = info.Mode().String()
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// requireSourceBytes: the target's files directory, env file and config
// file are the source's byte for byte. A source with no files directory
// lands an empty one, and one with no env file lands none.
func (lw *landWorld) requireSourceBytes() {
	t := lw.t
	t.Helper()
	dst := tree(t, filepath.Join(lw.uk.dd, offHost))
	if lw.opts.noFiles {
		if len(dst) != 1 || dst["./"] == "" {
			t.Fatalf("a source with no files directory landed %v", dst)
		}
	} else if src := tree(t, lw.srcFiles); !reflect.DeepEqual(src, dst) {
		t.Fatalf("files differ:\nsource %v\ntarget %v", src, dst)
	}
	for src, name := range map[string]string{lw.srcEnv: offHost + ".env", lw.srcConfig: offHost + ".config.env"} {
		if src == lw.srcEnv && lw.opts.noEnv {
			if fi, err := os.Lstat(filepath.Join(lw.uk.dd, name)); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a source with no env file landed one: %v %v", fi, err)
			}
			continue
		}
		a, err := os.ReadFile(src)
		if err != nil {
			t.Fatal(err)
		}
		b, err := os.ReadFile(filepath.Join(lw.uk.dd, name))
		if err != nil {
			t.Fatalf("%s on the target: %v", name, err)
		}
		if !bytes.Equal(a, b) {
			t.Fatalf("%s differs:\nsource %q\ntarget %q", name, a, b)
		}
	}
}

func itemsSummary(r moves.OfflineReport) map[string]moves.Check { return r.Items }

func (lw *landWorld) parked(role string) map[string]string {
	dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, role)
	if !isDir(dir) {
		return nil
	}
	return tree(lw.t, dir)
}

// crashAt makes the target's landing crash once at point.
func (lw *landWorld) crashAt(point string) *int {
	crashed := 0
	lw.uk.w.cfg.landFault = func(p string) error {
		if p == point && crashed == 0 {
			crashed++
			return errors.New("crash")
		}
		return nil
	}
	return &crashed
}

// --- (a) and (f): the landing --------------------------------------------------

// The full landing reaches offline-landed with every landing item OK, the
// row held, nothing served and nothing taking the target's lease; and the
// lesson of the 2026-10-02 outage: the target's <host>.env, and so its
// instance key, is the source's byte for byte, and its rendered
// <host>.config.env carries the app's store binding, its secret included.
func TestOfflineLandHappyPath(t *testing.T) {
	lw := newLandWorld(t)
	lw.wd.flip()
	lw.uk.reconcile()
	if rt := lw.uk.row(offHost); rt == nil || rt.Status != "landing" || rt.HoldOp != offID {
		t.Fatalf("the target row before the landing: %+v", rt)
	}
	lw.uk.edges()
	lw.uk.pass()
	lw.requireLanded()
	lw.requireSourceBytes()

	// The instance key the app would be handed, byte for byte.
	read := func(b *offBox, name string) map[string]string {
		body, err := os.ReadFile(filepath.Join(b.dd, name))
		if err != nil {
			t.Fatal(err)
		}
		return instancekey.ParseEnv(body)
	}
	srcKey, _ := instancekey.Effective(read(lw.ie, offHost+".config.env"), read(lw.ie, offHost+".env"))
	dstKey, layer := instancekey.Effective(read(lw.uk, offHost+".config.env"), read(lw.uk, offHost+".env"))
	if srcKey != landKeyValue || dstKey != srcKey || layer != instancekey.LayerOwn {
		t.Fatalf("instance key: source %q, target %q (layer %v)", srcKey, dstKey, layer)
	}
	// The store binding, as the target will launch it.
	env, _, _, err := lw.ukEB.LaunchLayers(*lw.uk.row(offHost))
	if err != nil {
		t.Fatal(err)
	}
	for k, want := range map[string]string{"STORE_BUCKET": landStore, "STORE_ENDPOINT": "https://store.example.com", "STORE_SECRET_KEY": landSecret, "CARLOS_INSTANCE_KEY": landKeyValue, "CARLOS_ADMIN_TOKEN": "token"} {
		if env[k] != want {
			t.Fatalf("the target launches with %s=%q, want %q", k, env[k], want)
		}
	}
	// The ack names the move; the staged replica is untouched.
	ack := appconfig.ConfigAck{}
	body, _, err := lw.wd.s.Get(context.Background(), appconfig.ConfigAckKey("uk-box", offHost))
	if err != nil || json.Unmarshal(body, &ack) != nil || ack.MoveOp != offID {
		t.Fatalf("config ack %+v %v", ack, err)
	}
	staged := lw.s3.current(t, "data-uk", moves.OfflineReplicaPrefix(offHost, offID))
	if len(staged) != len(lw.seal.Staged) {
		t.Fatalf("staged %v, sealed %v", keysOf(staged), keysOf(lw.seal.Staged))
	}
	// Timers, NextDue and replication arrived.
	rows, err := lw.uk.reg.TimersFor(offHost)
	if err != nil || moves.TimersDigest(rows) != lw.seal.TimersDigest || len(rows) != 2 {
		t.Fatalf("timers %+v %v", rows, err)
	}
	if rt := lw.uk.row(offHost); rt.NextDue != 1_800_000_000 || rt.Replication != registry.ReplicationBatched {
		t.Fatalf("row columns %+v", rt)
	}
	if lw.parked(moves.OfflineParkTargetBefore) != nil {
		t.Fatal("a clean landing parked something")
	}
}

// --- (c) B2: every pass is an ensure ---------------------------------------------

// A second, third and post-CAS pass, and a pass after an agent restart,
// change nothing on disk, write nothing to the staged replica or the
// archive, and report the same items.
func TestOfflineLandIsAnEnsure(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	disk := tree(t, lw.uk.dd)
	items := itemsSummary(lw.report())
	data := lw.s3.current(t, "data-uk", "moves/")
	for i := range 4 {
		if i == 2 {
			lw.restart()
		}
		lw.uk.tick()
		lw.requireLanded()
		if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, disk) {
			t.Fatalf("pass %d changed the disk:\nbefore %v\nafter  %v", i, disk, got)
		}
		if got := itemsSummary(lw.report()); !reflect.DeepEqual(got, items) {
			t.Fatalf("pass %d reports %+v, the first %+v", i, got, items)
		}
		if got := lw.s3.current(t, "data-uk", "moves/"); !reflect.DeepEqual(got, data) {
			t.Fatalf("pass %d changed data-uk moves/", i)
		}
	}
}

// A crash at every point of the landing (after each item, after the report,
// after the CAS), followed by an agent restart, converges: the next passes
// land everything, park nothing, and leave the disk as a clean landing does.
func TestOfflineLandConvergesAfterACrashAtEveryPoint(t *testing.T) {
	var points []string
	for _, id := range []string{"warm-cache", "key-adoption", "lease", "db", "files", "config", "env", "env-pin", "timers", "next-due", "replication", "release", "report", "landed"} {
		points = append(points, "offline-"+id)
	}
	for _, point := range points {
		t.Run(point, func(t *testing.T) {
			lw := newLandWorld(t)
			crashed := 0
			lw.uk.w.cfg.landFault = func(p string) error {
				if p == point && crashed == 0 {
					crashed++
					return errors.New("crash")
				}
				return nil
			}
			lw.flipAndLand(1)
			if crashed != 1 {
				t.Fatalf("the crash point %s was never reached", point)
			}
			lw.restart()
			lw.uk.tick()
			lw.uk.tick()
			lw.requireLanded()
			lw.requireSourceBytes()
			if p := lw.parked(moves.OfflineParkTargetBefore); p != nil {
				t.Fatalf("parked its own landing: %v", p)
			}
		})
	}
}

// --- (b) missing or corrupted items: mended -----------------------------------------

// Each item the landing carries, removed or damaged after the landing, is
// put back by the next pass: a missing one landed, a different one parked
// into target-before and landed again. The report stays landed and the
// record offline-landed.
func TestOfflineLandMendsWhatIsMissing(t *testing.T) {
	cases := []struct {
		name   string
		damage func(lw *landWorld)
		parked []string // names that must appear in target-before
	}{
		// Re-extracting parks whatever is at the env path, the sealed env
		// file included, and publishes it fresh: no inode is kept.
		{"files directory removed", func(lw *landWorld) { os.RemoveAll(filepath.Join(lw.uk.dd, offHost)) }, []string{offHost + ".env"}},
		{"a file changed", func(lw *landWorld) {
			writeFile(lw.t, filepath.Join(lw.uk.dd, offHost, "instance.key"), "tampered\n")
		}, []string{offHost + "/instance.key"}},
		{"a file added", func(lw *landWorld) {
			writeFile(lw.t, filepath.Join(lw.uk.dd, offHost, "stray"), "x")
		}, []string{offHost + "/stray"}},
		// The files directory is still the archive's, so only the env file
		// is landed again: nothing to park when it is gone, the env file
		// alone when it changed.
		{"env removed", func(lw *landWorld) { os.Remove(filepath.Join(lw.uk.dd, offHost+".env")) }, nil},
		{"env changed: a new instance key", func(lw *landWorld) {
			writeFile(lw.t, filepath.Join(lw.uk.dd, offHost+".env"), "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
		}, []string{offHost + ".env"}},
		{"config removed", func(lw *landWorld) { os.Remove(filepath.Join(lw.uk.dd, offHost+".config.env")) }, nil},
		{"config changed", func(lw *landWorld) {
			writeFile(lw.t, filepath.Join(lw.uk.dd, offHost+".config.env"), "STORE_BUCKET=elsewhere\n")
		}, nil},
		{"a timer removed", func(lw *landWorld) {
			if err := lw.uk.reg.ReplaceTimers(offHost, nil); err != nil {
				lw.t.Fatal(err)
			}
		}, nil},
		{"next due changed", func(lw *landWorld) { lw.uk.reg.SetNextDue(offHost, 5) }, nil},
		{"replication changed", func(lw *landWorld) { lw.uk.reg.SetReplication(offHost, registry.ReplicationDaily) }, nil},
		{"a local database appeared", func(lw *landWorld) {
			writeFile(lw.t, provision.DefaultDBPath(lw.uk.dd, offHost), "stale")
			writeFile(lw.t, filepath.Join(activatorMetaDir(provision.DefaultDBPath(lw.uk.dd, offHost)), "ltx", "0", "x"), "meta")
		}, []string{offHost + ".db", ".activator-" + offHost + ".db-litestream/ltx/0/x"}},
		{"an adoption record appeared", func(lw *landWorld) {
			writeFile(lw.t, filepath.Join(lw.uk.dd, offHost+instancekey.AdoptionSuffix), "{}")
		}, []string{offHost + instancekey.AdoptionSuffix}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.flipAndLand(1)
			lw.requireLanded()
			c.damage(lw)
			lw.uk.tick()
			lw.requireLanded()
			lw.requireSourceBytes()
			if rows, _ := lw.uk.reg.TimersFor(offHost); moves.TimersDigest(rows) != lw.seal.TimersDigest {
				t.Fatal("timers not mended")
			}
			if rt := lw.uk.row(offHost); rt.NextDue != lw.seal.NextDue || rt.Replication != lw.seal.Replication {
				t.Fatalf("row columns not mended: %+v", rt)
			}
			parked := lw.parked(moves.OfflineParkTargetBefore)
			for _, name := range c.parked {
				if _, ok := parked[name]; !ok {
					t.Fatalf("%s not parked; target-before holds %v", name, keysOf(parked))
				}
			}
			if len(c.parked) == 0 && parked != nil {
				t.Fatalf("parked %v", keysOf(parked))
			}
			// And it stays mended: the next pass parks nothing more.
			before := tree(t, lw.uk.dd)
			lw.uk.tick()
			if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, before) {
				t.Fatal("the pass after the mend changed the disk")
			}
		})
	}
}

// What a target holds for the host before the landing (an old residence's
// database, meta dir, adoption record, files and env) is parked, never
// trusted; a stale tombstone of another move in the target's bucket is
// lifted; and the landing completes.
func TestOfflineLandParksAndLiftsWhatItFinds(t *testing.T) {
	lw := newLandWorld(t)
	ctx := context.Background()
	dd := lw.uk.dd
	db := provision.DefaultDBPath(dd, offHost)
	writeFile(t, db, "old residence")
	writeFile(t, db+"-wal", "wal")
	writeFile(t, filepath.Join(activatorMetaDir(db), "ltx", "0", "0000000000000009-0000000000000009.ltx"), "meta")
	writeFile(t, filepath.Join(dd, offHost+instancekey.AdoptionSuffix), "{}")
	writeFile(t, filepath.Join(dd, offHost, "old.txt"), "old residence's file")
	writeFile(t, filepath.Join(dd, offHost+".env"), "CARLOS_INSTANCE_KEY=old-residence-key\n")
	loc := activator.HibernatePrefix("instances", offHost)
	if err := lease.Tombstone(ctx, "data-uk", loc, "eu-west-2", moves.TombstoneOwner(offID2), time.Hour); err != nil {
		t.Fatal(err)
	}
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.requireSourceBytes()
	parked := lw.parked(moves.OfflineParkTargetBefore)
	for _, name := range []string{offHost + ".db", offHost + ".db-wal", ".activator-" + offHost + ".db-litestream/ltx/0/0000000000000009-0000000000000009.ltx",
		offHost + instancekey.AdoptionSuffix, offHost + "/old.txt", offHost + ".env"} {
		if _, ok := parked[name]; !ok {
			t.Fatalf("%s not parked: %v", name, keysOf(parked))
		}
	}
	_, owner, expires, err := lease.LockState(ctx, "data-uk", loc, "eu-west-2")
	if err != nil || owner != moves.TombstoneOwner(offID2) || !lease.IsLiftedTombstone(owner, expires) {
		t.Fatalf("the stale tombstone: %q %v %v", owner, expires, err)
	}
	// Lifted, not taken: Acquire would now succeed, and nothing else
	// appeared under instances/.
	if got := keysOf(lw.s3.current(t, "data-uk", "instances/")); len(got) != 1 || got[0] != loc+"/lock.json" {
		t.Fatalf("data-uk instances/: %v", got)
	}
}

// --- (b) mismatches: failed, named --------------------------------------------------

// Every mismatch with the seal fails its own item in a failed report, and
// the record stays offline-landing: an extra staged object, a changed one,
// a changed archive, a changed bundle, a promoted channel, a seal that is
// not the record's, a changed timers snapshot, a live writer's lease, and a
// tombstone of this very move in the target's bucket.
func TestOfflineLandFailsEachMismatch(t *testing.T) {
	prefix := moves.OfflineArchivePrefix(offHost, offID)
	cases := []struct {
		name   string
		item   string
		hard   bool
		damage func(lw *landWorld)
	}{
		{"an extra staged object", "db", true, func(lw *landWorld) {
			lw.s3.f.Put("data-uk", moves.OfflineReplicaPrefix(offHost, offID)+"0000/0000000000000009-0000000000000009.ltx", []byte("x"))
		}},
		{"a changed staged object", "db", true, func(lw *landWorld) {
			k := keysOf(lw.seal.Staged)[0]
			lw.s3.f.Put("data-uk", moves.OfflineReplicaPrefix(offHost, offID)+k, []byte("not the sealed bytes"))
		}},
		{"a staged object gone", "db", true, func(lw *landWorld) {
			lw.s3.f.BareDelete("data-uk", moves.OfflineReplicaPrefix(offHost, offID)+keysOf(lw.seal.Staged)[0])
		}},
		{"a changed archive", "files", true, func(lw *landWorld) {
			b, _ := lw.s3.f.Current("data-uk", prefix+"files.sealed")
			b = append([]byte(nil), b...)
			b[len(b)/2] ^= 0xff
			lw.s3.f.Put("data-uk", prefix+"files.sealed", b)
		}},
		{"a changed bundle", "env-pin", true, func(lw *landWorld) { lw.bundle("shop-store-somewhere-else") }},
		{"a promoted channel", "release", true, func(lw *landWorld) { lw.promote("v2") }},
		{"a changed timers snapshot", "timers", true, func(lw *landWorld) {
			snap, _ := moves.TimersSnapshot{Host: offHost, TakenAt: lw.wd.clock()}.Encode()
			lw.s3.f.Put("data-uk", prefix+"timers.json", snap)
		}},
		{"a live writer holds the target's lease", "lease", false, func(lw *landWorld) {
			held, err := lease.Acquire(context.Background(), "data-uk", activator.HibernatePrefix("instances", offHost), "eu-west-2")
			if err != nil {
				lw.t.Fatal(err)
			}
			lw.t.Cleanup(func() { held.Release(context.Background()) })
		}},
		{"this move's own tombstone in the target's bucket", "lease", true, func(lw *landWorld) {
			if err := lease.Tombstone(context.Background(), "data-uk", activator.HibernatePrefix("instances", offHost), "eu-west-2", moves.TombstoneOwner(offID), time.Hour); err != nil {
				lw.t.Fatal(err)
			}
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorld(t)
			c.damage(lw)
			lw.flipAndLand(2)
			if st := lw.state(); st != provision.OfflineLanding {
				t.Fatalf("state %s", st)
			}
			r := lw.report()
			if r.Items[c.item].OK || r.Items[c.item].Reason == "" {
				t.Fatalf("%s: %+v", c.item, r.Items[c.item])
			}
			if want := map[bool]string{true: moves.OfflinePhaseFailed, false: moves.OfflinePhaseLanded}[c.hard]; r.Phase != want {
				t.Fatalf("phase %s, want %s (%+v)", r.Phase, want, r.Items)
			}
			if rt := lw.uk.row(offHost); rt == nil || rt.HoldOp != offID {
				t.Fatalf("row %+v", rt)
			}
			lw.uk.edges()
			if lw.uk.lists(offHost) {
				t.Fatal("listed")
			}
		})
	}

	// A seal whose bytes are not the ones the record names fails every item
	// after the row; nothing is landed.
	t.Run("a seal that is not the record's", func(t *testing.T) {
		lw := newLandWorld(t)
		if err := moves.PutReplace(context.Background(), lw.wd.s, moves.OfflineSealKey(offHost, offID), append(lw.sealRaw, ' ')); err != nil {
			t.Fatal(err)
		}
		lw.flipAndLand(1)
		r := lw.report()
		if r.Phase != moves.OfflinePhaseFailed || !r.Items["row"].OK {
			t.Fatalf("%+v", r)
		}
		for _, it := range moves.OfflineOwned(moves.OfflineOwnerLanding) {
			if it.ID != "row" && r.Items[it.ID].OK {
				t.Fatalf("%s OK under a seal that is not the record's", it.ID)
			}
		}
		if isDir(filepath.Join(lw.uk.dd, offHost)) || lexists(filepath.Join(lw.uk.dd, offHost+".env")) {
			t.Fatal("landed files under a seal that is not the record's")
		}
	})

	// A mismatch that clears (the channel promoted back) lands on a later
	// pass: the report is recomputed from what is there every pass.
	t.Run("a mismatch that clears", func(t *testing.T) {
		lw := newLandWorld(t)
		lw.promote("v2")
		lw.flipAndLand(1)
		if r := lw.report(); r.Phase != moves.OfflinePhaseFailed || r.Items["release"].OK {
			t.Fatalf("%+v", r.Items["release"])
		}
		lw.promote(sealVersion)
		lw.uk.tick()
		lw.requireLanded()
	})
}

// --- (d) open ---------------------------------------------------------------------

// open releases the hold only once every landing item verifies again
// against the seal: a promote after the landing keeps the row held; once
// it is undone the database is put in place, the hold is released, the row is
// ready and listed, and the report says opened. The move's objects stay in
// the target's bucket until finish. A following ExecBackend.Restore finds the
// database, which passes CheckDB with every row.
func TestOfflineLandOpenReleasesOnlyWhenEveryItemVerifies(t *testing.T) {
	lw := newLandWorld(t)
	ctx := context.Background()
	// A fresh target: no live link for the host, which the release item
	// accepts (nothing can run until adoption stages the sealed build).
	if lexists(release.LiveLink(lw.uk.opt, offHost)) {
		t.Fatal("fixture: the target already has a live link")
	}
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.wd.open()

	// An item that no longer verifies: not opened.
	lw.promote("v2")
	lw.uk.tick()
	if rt := lw.uk.row(offHost); rt == nil || rt.HoldOp != offID || rt.Status != "landing" {
		t.Fatalf("released with the release item failing: %+v", rt)
	}
	if r := lw.report(); r.Phase == moves.OfflinePhaseOpened || r.Items["release"].OK {
		t.Fatalf("report at open: %s %+v", r.Phase, r.Items["release"])
	}
	lw.requireNoTargetLease()

	// An item the open's ensure mends (a timer lost) does not block it.
	lw.promote(sealVersion)
	if err := lw.uk.reg.ReplaceTimers(offHost, nil); err != nil {
		t.Fatal(err)
	}
	lw.uk.tick()
	rt := lw.uk.row(offHost)
	if rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("not opened: %+v (%+v)", rt, lw.report().Items)
	}
	if rows, _ := lw.uk.reg.TimersFor(offHost); moves.TimersDigest(rows) != lw.seal.TimersDigest {
		t.Fatal("timers not mended before the release")
	}
	r := lw.report()
	if r.Phase != moves.OfflinePhaseOpened {
		t.Fatalf("phase %s", r.Phase)
	}
	if ok, bad := r.ItemsOK(moves.OfflineOwnerLanding); !ok {
		t.Fatalf("opened report: %v", bad)
	}
	lw.uk.edges()
	if !lw.uk.lists(offHost) {
		t.Fatal("the edges file does not list the opened host")
	}
	// The move's objects stay for a box rebuilt before finish, and the
	// instance's own location is what the seal staged, its lease free.
	if got := archiveKeys(lw.s3.current(t, "data-uk", moves.OfflineArchivePrefix(offHost, offID))); len(got) == 0 {
		t.Fatal("open deleted the archive")
	}
	lw.requirePromoted()
	lw.requireSourceBytes()

	// The first wake finds the database in place.
	m, err := lease.NewS3Mirror(ctx, "eu-west-2", "eu-west-2")
	if err != nil {
		t.Fatal(err)
	}
	eb := &activator.ExecBackend{ServedPools: testSharedPoolEvidence, Cfg: activator.Config{Bucket: "data-uk", Region: "eu-west-2", Prefix: "instances"}, DataDir: lw.uk.dd, OptDir: lw.uk.opt, Mirror: m}
	fresh, err := eb.Restore(ctx, *rt)
	if err != nil || fresh {
		t.Fatalf("restore: fresh %v, %v", fresh, err)
	}
	if err := lease.CheckDB(rt.DBPath); err != nil {
		t.Fatal(err)
	}
	if n := countRows(t, rt.DBPath); n != 20 {
		t.Fatalf("restored %d rows, want 20", n)
	}

	// Later passes at open keep the report and do not verify again.
	lw.uk.tick()
	lw.restart()
	lw.uk.tick()
	if r := lw.report(); r.Phase != moves.OfflinePhaseOpened {
		t.Fatalf("phase after the wake: %s", r.Phase)
	}
	if rt := lw.uk.row(offHost); rt.Status != "ready" {
		t.Fatalf("row %+v", rt)
	}
}

// --- (e) the target's revert ----------------------------------------------------------

// An abort after the flip parks what the target landed (files, env, config)
// under the move's target park directory, deletes the held row and its
// timers, reports reverted, and leaves data-uk instances/<host>/ untouched;
// a later pass changes nothing.
func TestOfflineLandTargetRevert(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	landed := tree(t, filepath.Join(lw.uk.dd, offHost))
	lw.wd.abort()
	lw.uk.tick()
	if rt := lw.uk.row(offHost); rt != nil {
		t.Fatalf("the row is still there: %+v", rt)
	}
	if rows, _ := lw.uk.reg.TimersFor(offHost); len(rows) != 0 {
		t.Fatalf("timers left: %+v", rows)
	}
	for _, name := range []string{offHost, offHost + ".env", offHost + ".config.env"} {
		if lexists(filepath.Join(lw.uk.dd, name)) {
			t.Fatalf("%s left in place", name)
		}
	}
	parkDir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineRoleTarget)
	if got := tree(t, filepath.Join(parkDir, offHost)); !reflect.DeepEqual(got, landed) {
		t.Fatalf("parked files %v, landed %v", got, landed)
	}
	for _, name := range []string{offHost + ".env", offHost + ".config.env"} {
		if !lexists(filepath.Join(parkDir, name)) {
			t.Fatalf("%s not parked", name)
		}
	}
	if r := lw.report(); r.Phase != moves.OfflinePhaseReverted || r.RowPresent {
		t.Fatalf("report %+v", r)
	}
	lw.requireNoTargetLease()
	if lw.state() != provision.OfflineReverting {
		t.Fatalf("state %s", lw.state())
	}
	disk := tree(t, lw.uk.dd)
	lw.restart()
	lw.uk.tick()
	lw.uk.tick()
	if rt := lw.uk.row(offHost); rt != nil {
		t.Fatalf("the row came back: %+v", rt)
	}
	if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, disk) {
		t.Fatal("a later revert pass changed the disk")
	}
	lw.uk.edges()
	if lw.uk.lists(offHost) {
		t.Fatal("listed after the revert")
	}
}

// The revert also parks what an interrupted extraction left
// in the data directory under the exact staging names (an env staging
// file, a files staging directory), and leaves any other name alone.
func TestOfflineLandTargetRevertParksStagingLeftovers(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	dd := lw.uk.dd
	envStage := archive.EnvStagingPrefix(filepath.Join(dd, offHost+".env"))
	filesStage := archive.FilesStagingPrefix(filepath.Join(dd, offHost))
	taken := []string{envStage + "7", filesStage + "9"}
	left := []string{envStage + "12345678901", filesStage + "x", "." + offHost + ".extract"}
	writeFile(t, filepath.Join(dd, taken[0]), "CARLOS_INSTANCE_KEY=k\n")
	writeFile(t, filepath.Join(dd, taken[1], "a.txt"), "a")
	for _, name := range left {
		writeFile(t, filepath.Join(dd, name), "other")
	}
	lw.wd.abort()
	lw.uk.tick()
	if r := lw.report(); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("report %+v", r)
	}
	parkDir := moves.OfflineParkDir(dd, offHost, offID, moves.OfflineRoleTarget)
	for _, name := range taken {
		if lexists(filepath.Join(dd, name)) || !lexists(filepath.Join(parkDir, name)) {
			t.Fatalf("%s was not parked", name)
		}
	}
	for _, name := range left {
		if !lexists(filepath.Join(dd, name)) {
			t.Fatalf("%s was moved", name)
		}
	}
}

// The revert never replaces what its park directory already holds: an
// entry there under the name of one it parks (an earlier park, or one
// planted) stays, and the new one takes the next copy name.
func TestOfflineLandTargetRevertNeverReplacesAParkedEntry(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	dd := lw.uk.dd
	stage := archive.EnvStagingPrefix(filepath.Join(dd, offHost+".env")) + "7"
	writeFile(t, filepath.Join(dd, stage), "staged\n")
	parkDir := moves.OfflineParkDir(dd, offHost, offID, moves.OfflineRoleTarget)
	for _, name := range []string{offHost + ".env", stage} {
		writeFile(t, filepath.Join(parkDir, name), "earlier\n")
	}
	lw.wd.abort()
	lw.uk.tick()
	if r := lw.report(); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("report %+v", r)
	}
	for _, name := range []string{offHost + ".env", stage} {
		if b, err := os.ReadFile(filepath.Join(parkDir, name)); err != nil || string(b) != "earlier\n" {
			t.Fatalf("%s was replaced: %q %v", name, b, err)
		}
		if !lexists(filepath.Join(parkDir, name+parkCopySep+"1")) {
			t.Fatalf("%s was not parked beside it", name)
		}
	}
}

// requireOnlyAnnounced: the target's one report is the one it writes before it
// lands anything: what it will land, and no landing item but the row.
func (lw *landWorld) requireOnlyAnnounced() {
	lw.t.Helper()
	r := lw.report()
	if len(r.Lands) == 0 || !r.Held || len(r.Items) != 1 || !r.Items["row"].OK {
		lw.t.Fatalf("report %+v, want the one before the landing", r)
	}
}

// An abort after the flip on a target that never landed: the held row
// reconcile minted is deleted, nothing is parked, and a target that never
// had a row does nothing at all.
func TestOfflineLandTargetRevertBeforeTheLanding(t *testing.T) {
	lw := newLandWorld(t)
	// The target mints its row held and runs its moves pass, which says what
	// it will land (amadan #2197) and crashes before anything is.
	lw.uk.w.cfg.landFault = func(p string) error {
		if p == "offline-warm-cache" {
			return errors.New("crash")
		}
		return nil
	}
	lw.flipAndLand(1)
	if rt := lw.uk.row(offHost); rt == nil || rt.HoldOp != offID {
		t.Fatalf("row %+v", rt)
	}
	lw.requireOnlyAnnounced()
	lw.wd.abort()
	lw.restart()
	lw.uk.tick()
	if rt := lw.uk.row(offHost); rt != nil {
		t.Fatalf("row %+v", rt)
	}
	if isDir(moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineRoleTarget)) {
		t.Fatal("parked something it never landed")
	}
	if r := lw.report(); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("report %+v", r)
	}

	lw2 := newLandWorld(t)
	lw2.wd.flip()
	lw2.wd.abort()
	lw2.uk.tick()
	if rt := lw2.uk.row(offHost); rt != nil {
		t.Fatalf("row %+v", rt)
	}
	if _, ok := lw2.wd.reportIf(moves.OfflineRoleTarget, "uk-box"); ok {
		t.Fatal("a target that never had a row reported")
	}
}

// The instance key the app is handed may come from the app's configuration
// rather than <host>.env (instancekey.Effective). The env item judges the key
// the target would hand over, from both files as the activator merges them:
// a configured key lands; a configured key changed after the seal fails the
// env item by name (and the env pin), so the target never hands the app a key
// that is not the source's.
func TestOfflineLandConfiguredInstanceKey(t *testing.T) {
	lw := newLandWorldWith(t, landOpts{configKey: landKeyValue})
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.requireSourceBytes()
	env, _, _, err := lw.ukEB.LaunchLayers(*lw.uk.row(offHost))
	if err != nil || env[instancekey.Var] != landKeyValue {
		t.Fatalf("the target hands over %q (%v)", env[instancekey.Var], err)
	}

	lw2 := newLandWorldWith(t, landOpts{configKey: landKeyValue})
	lw2.opts.configKey = "ik_ffffffffffffffffffffffffffffffff"
	lw2.bundle(landStore)
	lw2.flipAndLand(2)
	if st := lw2.state(); st != provision.OfflineLanding {
		t.Fatalf("state %s", st)
	}
	r := lw2.report()
	if c := r.Items["env"]; c.OK || !strings.Contains(c.Reason, "instance key") || r.Phase != moves.OfflinePhaseFailed {
		t.Fatalf("env %+v, phase %s", c, r.Phase)
	}
	if r.Items["env-pin"].OK {
		t.Fatal("the env pin passed with another key")
	}
}

// Review I1: a first landing pass that extracted the files and env and
// rendered the config, then crashed before it could report them, followed by an
// abort: the revert parks all three while the row is still held, before it
// deletes the row, so nothing of the move's is left in the data directory.
func TestOfflineLandRevertParksAfterACrashBeforeTheReport(t *testing.T) {
	lw := newLandWorld(t)
	lw.crashAt("offline-release")
	lw.flipAndLand(1)
	lw.requireOnlyAnnounced()
	names := []string{offHost, offHost + ".env", offHost + ".config.env"}
	for _, name := range names {
		if !lexists(filepath.Join(lw.uk.dd, name)) {
			t.Fatalf("fixture: %s was not landed before the crash", name)
		}
	}
	landed := tree(t, filepath.Join(lw.uk.dd, offHost))
	lw.wd.abort()
	lw.restart()
	lw.uk.tick()
	parkDir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineRoleTarget)
	for _, name := range names {
		if lexists(filepath.Join(lw.uk.dd, name)) {
			t.Fatalf("%s left in the data directory", name)
		}
		if !lexists(filepath.Join(parkDir, name)) {
			t.Fatalf("%s not parked", name)
		}
	}
	if got := tree(t, filepath.Join(parkDir, offHost)); !reflect.DeepEqual(got, landed) {
		t.Fatalf("parked %v, landed %v", got, landed)
	}
	if rt := lw.uk.row(offHost); rt != nil {
		t.Fatalf("row %+v", rt)
	}
	if r := lw.report(); r.Phase != moves.OfflinePhaseReverted {
		t.Fatalf("report %+v", r)
	}
}

// Review I2: a failed env pin names the variables that differ, from the
// source's env report beside the archive, and never their values.
func TestOfflineLandEnvPinNamesTheVariables(t *testing.T) {
	lw := newLandWorld(t)
	lw.bundle("shop-store-somewhere-else")
	lw.flipAndLand(1)
	c := lw.report().Items["env-pin"]
	if c.OK || !strings.Contains(c.Reason, "STORE_BUCKET") || strings.Contains(c.Reason, "somewhere-else") || strings.Contains(c.Reason, landStore) {
		t.Fatalf("env-pin %+v", c)
	}
	for _, name := range []string{"STORE_ENDPOINT", "STORE_SECRET_KEY", "FEATURE", "CARLOS_REGION"} {
		if strings.Contains(c.Reason, name) {
			t.Fatalf("env-pin names %s, which did not change: %q", name, c.Reason)
		}
	}
	// Without the source's report the pin still fails, by digest alone.
	lw2 := newLandWorld(t)
	lw2.bundle("shop-store-somewhere-else")
	lw2.s3.f.BareDelete(sealUK, moves.OfflineArchivePrefix(offHost, offID)+offlineEnvReportObject)
	lw2.flipAndLand(1)
	if c := lw2.report().Items["env-pin"]; c.OK || c.Reason != "the launch environment differs from the source's" {
		t.Fatalf("env-pin without the source's report %+v", c)
	}
}

// Review M1: the verified report is written before the release, so a crash
// after the release leaves the items that pass verified (here after an
// earlier open pass failed), and the next pass reports opened with every
// item OK.
func TestOfflineLandOpenAfterACrashPastTheRelease(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.wd.open()
	lw.promote("v2")
	lw.uk.tick()
	if r := lw.report(); r.Items["release"].OK {
		t.Fatal("fixture: the release item passed")
	}
	lw.promote(sealVersion)
	crashed := lw.crashAt("offline-released")
	lw.uk.tick()
	if *crashed != 1 {
		t.Fatal("the crash point was never reached")
	}
	if rt := lw.uk.row(offHost); rt == nil || rt.Status != "ready" {
		t.Fatalf("row %+v", rt)
	}
	if r := lw.report(); r.Phase == moves.OfflinePhaseOpened {
		t.Fatal("fixture: reported opened before the crash")
	} else if ok, bad := r.ItemsOK(moves.OfflineOwnerLanding); !ok {
		t.Fatalf("the report before the release carries %v not OK", bad)
	}
	lw.restart()
	lw.uk.tick()
	r := lw.report()
	if ok, bad := r.ItemsOK(moves.OfflineOwnerLanding); r.Phase != moves.OfflinePhaseOpened || !ok {
		t.Fatalf("phase %s, not OK %v", r.Phase, bad)
	}
	lw.requirePromoted()
}

// T4's contract for a host with no files directory: the archive carries no
// files/ entry and requires no file. The landing accepts it: extraction
// leaves an empty <DataDir>/<host> (0755), whose digest with the env file is
// the seal's, and later passes leave it alone.
func TestOfflineLandAHostWithNoFilesDirectory(t *testing.T) {
	lw := newLandWorldWith(t, landOpts{noFiles: true})
	if lw.seal.FilesEntries != 1 {
		t.Fatalf("fixture: the seal carries %d entries, want the env alone", lw.seal.FilesEntries)
	}
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.requireSourceBytes()
	st, err := os.Stat(filepath.Join(lw.uk.dd, offHost))
	if err != nil || st.Mode().Perm() != 0o755 {
		t.Fatalf("the files directory: %v %v", st, err)
	}
	disk := tree(t, lw.uk.dd)
	lw.uk.tick()
	lw.requireLanded()
	if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, disk) {
		t.Fatal("a later pass changed the disk")
	}
}

// --- an env file the target held that the box cannot read -----------------------

// newNoEnvLandWorld is a sealed source with no <host>.env (its instance key
// is in the app's configuration), so the seal names no env digest.
func newNoEnvLandWorld(t *testing.T) *landWorld {
	t.Helper()
	lw := newLandWorldWith(t, landOpts{noEnv: true, configKey: landKeyValue})
	if lw.seal.EnvSHA256 != "" {
		t.Fatalf("fixture: the seal names an env digest %q", lw.seal.EnvSHA256)
	}
	return lw
}

// The target held an env file it cannot read (a dangling link, and a file
// with no read permission) and the source has none. The file is moved to
// target-before as it is, and the landing reaches landed without one. An
// entry already in target-before under that name keeps its name and its
// bytes. Before the file is moved from its parked name in the data
// directory into target-before, target-before and each directory up to the
// data directory has been synced.
func TestOfflineLandParksAnEnvFileItCannotRead(t *testing.T) {
	name := offHost + ".env"
	for _, kind := range []struct {
		name string
		make func(t *testing.T, p string)
	}{
		{"a dangling link", func(t *testing.T, p string) {
			if err := os.Symlink("gone", p); err != nil {
				t.Fatal(err)
			}
		}},
		{"a file with no read permission", func(t *testing.T, p string) {
			if os.Geteuid() == 0 {
				t.Skip("root reads every file")
			}
			writeFile(t, p, "CARLOS_INSTANCE_KEY=old\n")
			if err := os.Chmod(p, 0); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		for _, c := range []struct {
			name  string
			taken bool
		}{{"clean", false}, {"the name is taken", true}} {
			t.Run(kind.name+"/"+c.name, func(t *testing.T) {
				lw := newNoEnvLandWorld(t)
				src := filepath.Join(lw.uk.dd, name)
				kind.make(t, src)
				before, err := os.Lstat(src)
				if err != nil {
					t.Fatal(err)
				}
				dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
				want := []string{name}
				if c.taken {
					writeFile(t, filepath.Join(dir, name), "parked earlier")
					want = append(want, name+parkCopySep+"1")
				}
				// "before": while the file is at its parked name in the data
				// directory, after the first step and before the second.
				ps := watchParkSyncs(t, filepath.Join(lw.uk.dd, parkedName(name, 1)))
				lw.flipAndLand(1)
				for d := dir; d != filepath.Dir(lw.uk.dd); d = filepath.Dir(d) {
					if !ps.done("before", d) {
						t.Fatalf("%s was not synced before the move into target-before; synced %v", d, ps.ok)
					}
				}
				lw.requireLanded()
				lw.requireSourceBytes()

				ents, err := os.ReadDir(dir)
				if err != nil {
					t.Fatalf("the env file was not parked: %v", err)
				}
				var got []string
				for _, e := range ents {
					if strings.HasPrefix(e.Name(), name) {
						got = append(got, e.Name())
					}
				}
				if !reflect.DeepEqual(got, want) {
					t.Fatalf("target-before holds %v, want %v", got, want)
				}
				after, err := os.Lstat(filepath.Join(dir, want[len(want)-1]))
				if err != nil || !os.SameFile(before, after) || after.Mode() != before.Mode() {
					t.Fatalf("the parked entry is not the one the target held: %v %v, was %v", after, err, before)
				}
				if c.taken {
					if b, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(b) != "parked earlier" {
						t.Fatalf("the earlier parked entry: %q %v", b, err)
					}
				}
			})
		}
	}
}

// parkSyncs records the env park's successful directory syncs, each with
// its phase: "before" while the env entry is still at src, "after" once it
// is not. fail, when set, fails the syncs it names, as a crash or a failing
// disk would; hook runs before each sync.
type parkSyncs struct {
	src  string
	fail func(phase, dir string) bool
	hook func(phase, dir string)
	ok   []string
}

func watchParkSyncs(t *testing.T, src string) *parkSyncs {
	t.Helper()
	ps := &parkSyncs{src: src}
	prev := envSync
	t.Cleanup(func() { envSync = prev })
	envSync = func(d string, f *os.File) error {
		phase := "after"
		if _, err := os.Lstat(ps.src); err == nil {
			phase = "before"
		}
		if ps.fail != nil && ps.fail(phase, d) {
			// Wrapping ErrNotExist: a failed sync is never read as absence.
			return fmt.Errorf("crash: %w", os.ErrNotExist)
		}
		if ps.hook != nil {
			ps.hook(phase, d)
		}
		if err := f.Sync(); err != nil {
			return err
		}
		ps.ok = append(ps.ok, phase+" "+d)
		return nil
	}
	return ps
}

func (ps *parkSyncs) done(phase, dir string) bool {
	return slices.Contains(ps.ok, phase+" "+dir)
}

// landWithin runs pass and fails the test when it has not returned after d:
// unblock is then called to let it go, so the test can end.
func landWithin(t *testing.T, d time.Duration, unblock func(), pass func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		pass()
	}()
	select {
	case <-done:
	case <-time.After(d):
		unblock()
		<-done
		t.Fatalf("the pass was still blocked after %v", d)
	}
}

// unblockFIFO lets go of an open(2) blocked reading the FIFO at p.
func unblockFIFO(p string) func() {
	return func() {
		if f, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
			f.Close()
		}
	}
}

// failFirst fails the first sync of d after the parked entry has left its
// name, and no other.
func failFirst(d string) func(phase, dir string) bool {
	failed := false
	return func(phase, dir string) bool {
		if failed || phase != "after" || dir != d {
			return false
		}
		failed = true
		return true
	}
}

// A park is durable once the data directory is synced, since its first
// step renames the entry within it. A pass that parked the env file and
// then failed that sync (or crashed before it) leaves the files item
// waiting, even though the second step moved the entry into target-before.
// After an agent restart, a pass on which the data directory's sync fails
// still leaves it waiting, and the next pass, which syncs it, counts the
// item OK; a pass on which only target-before's sync fails does not hold
// the item, as moving into target-before is best effort. With no env file
// at the source, with a different env file at the source, and when the
// files already match the seal by then.
func TestOfflineLandParkIsDurableAcrossARetry(t *testing.T) {
	for _, c := range []struct {
		name  string
		noEnv bool
		// matched puts the source's files and env in place after the first
		// pass, so the later passes take the matching-files shortcut.
		matched bool
	}{{"no env at the source", true, false}, {"a different env at the source", false, false}, {"the files already match", false, true}} {
		for _, failing := range []string{"target-before", "the data directory"} {
			t.Run(c.name+"/"+failing+" fails", func(t *testing.T) {
				lw := newLandWorld(t)
				if c.noEnv {
					lw = newNoEnvLandWorld(t)
				}
				src := filepath.Join(lw.uk.dd, offHost+".env")
				if c.noEnv {
					if err := os.Symlink("gone", src); err != nil {
						t.Fatal(err)
					}
				} else {
					writeFile(t, src, "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
				}
				dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
				ps := watchParkSyncs(t, src)
				ps.fail = failFirst(lw.uk.dd)
				lw.flipAndLand(1)
				if c := lw.report().Items["files"]; c.OK || lw.state() != provision.OfflineLanding {
					t.Fatalf("after a failed sync: files %+v, state %s", c, lw.state())
				}
				if _, err := os.Lstat(filepath.Join(dir, offHost+".env")); err != nil {
					t.Fatalf("fixture: the first pass did not move the env file into target-before: %v", err)
				}
				if c.matched {
					copySourceExactly(t, lw)
					ps.src = filepath.Join(lw.uk.dd, "nothing-is-parked-here")
				}
				bad := dir
				if failing == "the data directory" {
					bad = lw.uk.dd
				}
				ps.fail, ps.ok = func(phase, d string) bool { return phase == "after" && d == bad }, nil
				lw.restart()
				lw.uk.tick()
				if failing == "the data directory" {
					if c := lw.report().Items["files"]; c.OK || lw.state() != provision.OfflineLanding {
						t.Fatalf("with %s failing its sync: files %+v, state %s", failing, c, lw.state())
					}
					ps.fail, ps.ok = nil, nil
					lw.uk.tick()
				}
				lw.requireLanded()
				lw.requireSourceBytes()
				if !ps.done("after", lw.uk.dd) {
					t.Fatalf("the files item was counted OK with no successful sync of the data directory; synced %v", ps.ok)
				}
				if got := keysOf(lw.parked(moves.OfflineParkTargetBefore)); !slices.Contains(got, offHost+".env") || slices.Contains(got, offHost+".env"+parkCopySep+"1") {
					t.Fatalf("target-before holds %v", got)
				}
			})
		}
	}
}

// copySourceExactly puts the source's files directory and env file on the
// target with their modes, as a finished extraction leaves them, so the
// archive's digest matches.
func copySourceExactly(t *testing.T, lw *landWorld) {
	t.Helper()
	copySourceFilesExactly(t, lw)
	env := filepath.Join(lw.uk.dd, offHost+".env")
	st, err := os.Stat(lw.srcEnv)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(env, mustRead(t, lw.srcEnv), st.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(env, st.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
}

// copySourceFilesExactly is copySourceExactly for the files directory
// alone.
func copySourceFilesExactly(t *testing.T, lw *landWorld) {
	t.Helper()
	dst := filepath.Join(lw.uk.dd, offHost)
	if err := os.CopyFS(dst, os.DirFS(lw.srcFiles)); err != nil {
		t.Fatal(err)
	}
	modes := map[string]os.FileMode{}
	err := filepath.WalkDir(lw.srcFiles, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(lw.srcFiles, p)
		modes[rel] = info.Mode().Perm()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// Deepest first, so a restrictive directory mode never blocks a chmod.
	rels := keysOf(modes)
	slices.Reverse(rels)
	for _, rel := range rels {
		if err := os.Chmod(filepath.Join(dst, rel), modes[rel]); err != nil {
			t.Fatal(err)
		}
	}
}

// target-before replaced by a link after an earlier pass parked into it:
// nothing is written or synced through the link. The park itself is a
// rename within the data directory, so the link never blocks it: a later
// entry is parked aside there, the landing lands, and the directory the
// link points at gets nothing.
func TestOfflineLandNeverParksThroughALinkAtTheParkDirectory(t *testing.T) {
	lw := newNoEnvLandWorld(t)
	src := filepath.Join(lw.uk.dd, offHost+".env")
	if err := os.Symlink("gone", src); err != nil {
		t.Fatal(err)
	}
	dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
	ps := watchParkSyncs(t, src)
	ps.fail = failFirst(lw.uk.dd)
	lw.flipAndLand(1)
	if _, err := os.Lstat(filepath.Join(dir, offHost+".env")); err != nil || lw.state() != provision.OfflineLanding {
		t.Fatalf("fixture: the first pass did not park into target-before and wait: %v, state %s", err, lw.state())
	}
	moved := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(moved, dir); err != nil {
		t.Fatal(err)
	}
	ps.fail, ps.ok = nil, nil
	ps.src = filepath.Join(lw.uk.dd, "nothing-is-parked-here")
	if err := os.Symlink("gone-again", src); err != nil {
		t.Fatal(err)
	}
	inMoved := tree(t, moved)
	lw.restart()
	lw.uk.tick()
	lw.requireLanded()
	if got, err := os.Readlink(filepath.Join(lw.uk.dd, parkedName(offHost+".env", 1))); err != nil || got != "gone-again" {
		t.Fatalf("the later env entry is not parked aside in the data directory: %q %v", got, err)
	}
	if got := tree(t, moved); !reflect.DeepEqual(got, inMoved) {
		t.Fatal("something was parked through the link")
	}
	for _, d := range ps.ok {
		if strings.HasPrefix(strings.TrimPrefix(strings.TrimPrefix(d, "after "), "before "), dir) {
			t.Fatalf("synced through the link: %v", ps.ok)
		}
	}
}

// A FIFO at target-before never blocks the pass or the park: an entry is
// parked aside in the data directory, the FIFO is left as it is, and the
// landing lands.
func TestOfflineLandAFIFOAtTheParkDirectoryNeverBlocks(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(dir, 0o600); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(lw.uk.dd, offHost+".env"), "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
	landWithin(t, 20*time.Second, unblockFIFO(dir), func() { lw.uk.tick() })
	lw.requireLanded()
	lw.requireSourceBytes()
	if st, err := os.Lstat(dir); err != nil || st.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("the FIFO: %v %v", st, err)
	}
	if b, err := os.ReadFile(filepath.Join(lw.uk.dd, parkedName(offHost+".env", 1))); err != nil || !strings.Contains(string(b), "minted-on-the-target") {
		t.Fatalf("the env file is not parked aside: %q %v", b, err)
	}
}

// A directory at the files path whose owner may not write it (it cannot
// change parents) is parked all the same, by a rename within the data
// directory, and kept there; and an empty files directory whose owner may
// not read, write and search it is parked rather than given to the tree
// the landing publishes. Either way the landing lands with a files
// directory its owner can use.
func TestOfflineLandParksAFilesDirectoryItsOwnerCannotWrite(t *testing.T) {
	for _, c := range []struct {
		name  string
		stale bool
	}{{"with files in it", true}, {"empty", false}} {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorld(t)
			files := filepath.Join(lw.uk.dd, offHost)
			if c.stale {
				writeFile(t, filepath.Join(files, "stale.txt"), "stale")
			} else if err := os.MkdirAll(files, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(files, 0o500); err != nil {
				t.Fatal(err)
			}
			aside := filepath.Join(lw.uk.dd, parkedName(offHost, 1))
			t.Cleanup(func() { os.Chmod(aside, 0o700); os.Chmod(files, 0o700) })
			lw.flipAndLand(1)
			lw.requireLanded()
			lw.requireSourceBytes()
			if st, err := os.Lstat(files); err != nil || st.Mode().Perm()&0o700 != 0o700 {
				t.Fatalf("the landed files directory: %v %v", st, err)
			}
			st, err := os.Lstat(aside)
			if err != nil || !st.IsDir() || st.Mode().Perm() != 0o500 {
				t.Fatalf("the old files directory is not kept aside: %v %v", st, err)
			}
			if c.stale {
				if b, err := os.ReadFile(filepath.Join(aside, "stale.txt")); err != nil || string(b) != "stale" {
					t.Fatalf("its file: %q %v", b, err)
				}
			}
		})
	}
}

// A park the next pass would fail the same way (here the data directory
// refuses the rename) fails the files item rather than wait on it for
// ever, with the entry left where it was, so an abort can act.
func TestOfflineLandFailsAParkThatCanNeverSucceed(t *testing.T) {
	lw := newLandWorld(t)
	env := filepath.Join(lw.uk.dd, offHost+".env")
	writeFile(t, env, "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
	// The landing's other writes to the data directory come first: the
	// rename is refused only once the files item parks.
	prev := envLstat
	t.Cleanup(func() { envLstat = prev; os.Chmod(lw.uk.dd, 0o755) })
	envLstat = func(p string) (os.FileInfo, error) {
		if p == env {
			if err := os.Chmod(lw.uk.dd, 0o555); err != nil {
				return nil, err
			}
		}
		return prev(p)
	}
	lw.flipAndLand(1)
	if err := os.Chmod(lw.uk.dd, 0o755); err != nil {
		t.Fatal(err)
	}
	r := lw.report()
	if f := r.Items["files"]; f.OK || f.Reason != "the env file the target held could not be parked" || r.Phase != moves.OfflinePhaseFailed {
		t.Fatalf("files %+v, phase %s", f, r.Phase)
	}
	if b, err := os.ReadFile(env); err != nil || !strings.Contains(string(b), "minted-on-the-target") {
		t.Fatalf("the env file moved: %q %v", b, err)
	}
}

// An env file swapped for a FIFO after its Lstat saw a regular file is
// never waited on: it is parked, and the landing goes on.
func TestOfflineLandAnEnvSwappedForAFIFONeverBlocks(t *testing.T) {
	lw := newLandWorld(t)
	src := filepath.Join(lw.uk.dd, offHost+".env")
	if err := syscall.Mkfifo(src, 0o600); err != nil {
		t.Fatal(err)
	}
	regular := filepath.Join(t.TempDir(), "regular")
	writeFile(t, regular, "x")
	prev := envLstat
	t.Cleanup(func() { envLstat = prev })
	envLstat = func(p string) (os.FileInfo, error) {
		if p == src {
			if _, err := os.Lstat(p); err == nil {
				return os.Lstat(regular)
			}
		}
		return os.Lstat(p)
	}
	landWithin(t, 20*time.Second, unblockFIFO(src), func() { lw.flipAndLand(1) })
	lw.requireLanded()
	lw.requireSourceBytes()
	st, err := os.Lstat(filepath.Join(moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore), offHost+".env"))
	if err != nil || st.Mode()&os.ModeNamedPipe == 0 {
		t.Fatalf("the parked entry: %v %v", st, err)
	}
}

// With an env file at the source, an entry that appears at the env path
// after the target's was parked is never written over: the files item
// waits, and the next pass parks it beside the first and lands.
func TestOfflineLandKeepsAnEnvThatAppearsAfterTheParkWhenTheSourceHasOne(t *testing.T) {
	lw := newLandWorld(t)
	src := filepath.Join(lw.uk.dd, offHost+".env")
	writeFile(t, src, "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
	ps := watchParkSyncs(t, src)
	appeared := false
	ps.hook = func(phase, d string) {
		if phase == "after" && d == lw.uk.dd && !appeared {
			appeared = true
			writeFile(t, src, "appeared\n")
		}
	}
	lw.flipAndLand(1)
	if !appeared {
		t.Fatal("fixture: nothing appeared")
	}
	if b, err := os.ReadFile(src); err != nil || string(b) != "appeared\n" {
		t.Fatalf("the entry that appeared after the park: %q %v", b, err)
	}
	if c := lw.report().Items["files"]; c.OK || c.Reason != "the env file the target held could not be parked" {
		t.Fatalf("files item %+v", c)
	}
	lw.uk.tick()
	lw.requireLanded()
	lw.requireSourceBytes()
	dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
	if b, err := os.ReadFile(filepath.Join(dir, offHost+".env"+parkCopySep+"1")); err != nil || string(b) != "appeared\n" {
		t.Fatalf("the second parked entry: %q %v", b, err)
	}
}

// When the files are extracted, whatever was at the env path is parked and
// the sealed env file is published fresh, never kept: the same bytes with
// the same mode, and the same bytes with another mode (which the archive's
// digest tells apart), both land with a new single-named file carrying the
// source's mode, and the old one in target-before.
func TestOfflineLandRepublishesTheEnvItExtractsOver(t *testing.T) {
	for _, otherMode := range []bool{false, true} {
		name := "the same mode"
		if otherMode {
			name = "another mode"
		}
		t.Run(name, func(t *testing.T) {
			lw := newLandWorld(t)
			srcSt, err := os.Stat(lw.srcEnv)
			if err != nil {
				t.Fatal(err)
			}
			mode := srcSt.Mode().Perm()
			if otherMode {
				mode ^= 0o040
			}
			src := filepath.Join(lw.uk.dd, offHost+".env")
			if err := os.WriteFile(src, mustRead(t, lw.srcEnv), mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(src, mode); err != nil {
				t.Fatal(err)
			}
			before, err := os.Lstat(src)
			if err != nil {
				t.Fatal(err)
			}
			lw.flipAndLand(1)
			lw.requireLanded()
			lw.requireSourceBytes()
			after, err := os.Lstat(src)
			if err != nil || os.SameFile(before, after) || after.Mode().Perm() != srcSt.Mode().Perm() {
				t.Fatalf("the landed env: %v %v (mode %v, source %v)", after, err, after.Mode(), srcSt.Mode())
			}
			if n := after.Sys().(*syscall.Stat_t).Nlink; n != 1 {
				t.Fatalf("the landed env has %d names", n)
			}
			parked := filepath.Join(moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore), offHost+".env")
			if st, err := os.Lstat(parked); err != nil || !os.SameFile(before, st) {
				t.Fatalf("the old env was not parked: %v %v", st, err)
			}
		})
	}
}

// An agent that crashed between ExtractKeepEnv's link and its removal of
// the staged name leaves the env file with two names and the files
// directory the archive's. The next pass parks the env file and lands the
// env file alone, fresh with one name; it does not park or extract the
// files directory again. The staged name, a second name of the parked
// inode, is parked beside it.
func TestOfflineLandRecoversAnEnvStillLinkedToItsStagingName(t *testing.T) {
	lw := newLandWorld(t)
	copySourceFilesExactly(t, lw)
	filesBefore, err := os.Lstat(filepath.Join(lw.uk.dd, offHost))
	if err != nil {
		t.Fatal(err)
	}
	srcSt, err := os.Stat(lw.srcEnv)
	if err != nil {
		t.Fatal(err)
	}
	env := filepath.Join(lw.uk.dd, offHost+".env")
	staging := filepath.Join(lw.uk.dd, archive.EnvStagingPrefix(env)+"4242")
	if err := os.WriteFile(staging, mustRead(t, lw.srcEnv), srcSt.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(staging, srcSt.Mode().Perm()); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(staging, env); err != nil {
		t.Fatal(err)
	}
	lw.restart()
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.requireSourceBytes()
	if _, err := os.Lstat(staging); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the staging name is still beside the env: %v", err)
	}
	if st, err := os.Lstat(env); err != nil || st.Sys().(*syscall.Stat_t).Nlink != 1 {
		t.Fatalf("the landed env: %v %v", st, err)
	}
	parked := lw.parked(moves.OfflineParkTargetBefore)
	for _, name := range []string{offHost + ".env", filepath.Base(staging)} {
		if _, ok := parked[name]; !ok {
			t.Fatalf("%s not parked: %v", name, keysOf(parked))
		}
	}
	requireFilesKept(t, lw, filesBefore)
}

// requireFilesKept fails when target-before holds the files directory or
// the files directory is not the one that was there before.
func requireFilesKept(t *testing.T, lw *landWorld, before os.FileInfo) {
	t.Helper()
	for k := range lw.parked(moves.OfflineParkTargetBefore) {
		if strings.HasPrefix(k, offHost+"/") || k == offHost {
			t.Fatalf("the files directory was parked: %v", keysOf(lw.parked(moves.OfflineParkTargetBefore)))
		}
	}
	if after, err := os.Lstat(filepath.Join(lw.uk.dd, offHost)); err != nil || !os.SameFile(before, after) {
		t.Fatalf("the files directory was replaced: %v", err)
	}
}

// When the files directory alone is already the archive's, a pass that
// finds the env file is not the seal's (other bytes, another mode, a
// second name) parks the env file and lands it alone: the files directory
// stays as it is, never parked and extracted again.
func TestOfflineLandRedoesOnlyTheEnvWhenTheFilesAreTheArchives(t *testing.T) {
	for _, c := range []struct {
		name  string
		spoil func(t *testing.T, env string)
	}{
		{"other bytes", func(t *testing.T, env string) {
			writeFile(t, env, "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
		}},
		{"another mode", func(t *testing.T, env string) {
			st, err := os.Stat(env)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(env, st.Mode().Perm()^0o040); err != nil {
				t.Fatal(err)
			}
		}},
		{"a second name", func(t *testing.T, env string) {
			if err := os.Link(env, filepath.Join(filepath.Dir(env), "elsewhere")); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorld(t)
			lw.flipAndLand(1)
			lw.requireLanded()
			files, err := os.Lstat(filepath.Join(lw.uk.dd, offHost))
			if err != nil {
				t.Fatal(err)
			}
			env := filepath.Join(lw.uk.dd, offHost+".env")
			c.spoil(t, env)
			lw.uk.tick()
			lw.requireLanded()
			lw.requireSourceBytes()
			if _, ok := lw.parked(moves.OfflineParkTargetBefore)[offHost+".env"]; !ok {
				t.Fatalf("the env file was not parked: %v", keysOf(lw.parked(moves.OfflineParkTargetBefore)))
			}
			if st, err := os.Lstat(env); err != nil || st.Sys().(*syscall.Stat_t).Nlink != 1 {
				t.Fatalf("the landed env: %v %v", st, err)
			}
			requireFilesKept(t, lw, files)
		})
	}
}

// The files item never waits on a staging name: one that is not a decimal
// uint32's digits (a name of 255 bytes whose park name would be too long)
// is not taken for one and stays where it is, and a staging name that is a
// second name of the env file but cannot be parked is logged and left.
// Either way the env file is parked and landed fresh.
func TestOfflineLandNeverWaitsOnAStagingName(t *testing.T) {
	for _, c := range []string{"a long name", "a twin that cannot be parked"} {
		t.Run(c, func(t *testing.T) {
			lw := newLandWorld(t)
			env := filepath.Join(lw.uk.dd, offHost+".env")
			writeFile(t, env, "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
			prefix := archive.EnvStagingPrefix(env)
			var name string
			if c == "a long name" {
				name = prefix + strings.Repeat("7", 255-len(prefix))
				// The same name already parked, so parking it again needs
				// a longer name than a directory entry may have.
				dir := moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore)
				if err := os.MkdirAll(dir, 0o700); err != nil {
					t.Fatal(err)
				}
				writeFile(t, filepath.Join(dir, name), "x")
			} else {
				name = prefix + "42"
				failing := filepath.Join(lw.uk.dd, name)
				prev := envLstat
				t.Cleanup(func() { envLstat = prev })
				envLstat = func(p string) (os.FileInfo, error) {
					if p == failing {
						return nil, syscall.EIO
					}
					return prev(p)
				}
			}
			staging := filepath.Join(lw.uk.dd, name)
			if err := os.Link(env, staging); err != nil {
				t.Fatal(err)
			}
			lw.flipAndLand(1)
			lw.requireLanded()
			lw.requireSourceBytes()
			if _, err := os.Lstat(staging); err != nil {
				t.Fatalf("the staging name moved: %v", err)
			}
		})
	}
}

// An archive holding an entry its owner could not read once it lands (a
// seal from a source that did not refuse it) is refused at admission,
// before any item runs: the files item fails, and nothing the target holds
// is parked or extracted over, whether a stale files directory, an env
// file, or a local database the warm-cache item would park; and a files
// directory that already matches the seal is not accepted either. With an
// env file in the seal and without one.
func TestOfflineLandRefusesAnArchiveItsOwnerCouldNotReadBeforeParkingAnything(t *testing.T) {
	for _, c := range []struct {
		name    string
		noEnv   bool
		matched bool
	}{{"env sealed", false, false}, {"no env sealed", true, false}, {"the files already match", false, true}} {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorld(t)
			if c.noEnv {
				lw = newNoEnvLandWorld(t)
			}
			if c.matched {
				copySourceExactly(t, lw)
			} else {
				writeFile(t, filepath.Join(lw.uk.dd, offHost, "stale.txt"), "stale")
				writeFile(t, filepath.Join(lw.uk.dd, offHost+".env"), "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
			}
			writeFile(t, provision.DefaultDBPath(lw.uk.dd, offHost), "stale")
			before := tree(t, lw.uk.dd)
			prev := archiveVerifyInspect
			t.Cleanup(func() { archiveVerifyInspect = prev })
			archiveVerifyInspect = func(r io.Reader, m archive.Manifest, k appconfig.Keys, b appconfig.Binding) (archive.Inspection, error) {
				ins, err := prev(r, m, k, b)
				ins.Unreadable = fmt.Errorf("%w: env has mode 040", archive.ErrOwnerUnreadable)
				return ins, err
			}
			lw.flipAndLand(1)
			r := lw.report()
			if f := r.Items["files"]; f.OK || f.Reason != "the archive could not be extracted" || r.Phase != moves.OfflinePhaseFailed {
				t.Fatalf("files %+v, phase %s", f, r.Phase)
			}
			for _, id := range []string{"warm-cache", "key-adoption"} {
				if r.Items[id].OK {
					t.Fatalf("%s ran before the admission", id)
				}
			}
			if got := lw.parked(moves.OfflineParkTargetBefore); len(got) != 0 {
				t.Fatalf("parked %v", keysOf(got))
			}
			if got := tree(t, lw.uk.dd); !reflect.DeepEqual(got, before) {
				t.Fatal("the data directory changed")
			}
		})
	}
}

// With an env file at the source, the env item reads it only as a regular
// file of at most instancekey.EnvReadLimit bytes, through no link and
// without waiting on a FIFO. Anything else that is there once the files
// item is OK makes it wait, never fail; the next pass parks it and lands.
func TestOfflineLandSealedEnvItemReadsOnlyARegularFileUnderTheLimit(t *testing.T) {
	for _, c := range []struct {
		name  string
		plant func(t *testing.T, lw *landWorld, p string)
	}{
		{"a link to the sealed bytes", func(t *testing.T, lw *landWorld, p string) {
			sealed := filepath.Join(t.TempDir(), "env")
			writeFile(t, sealed, string(mustRead(t, lw.srcEnv)))
			if err := os.Symlink(sealed, p); err != nil {
				t.Error(err)
			}
		}},
		{"a FIFO", func(t *testing.T, lw *landWorld, p string) {
			if err := syscall.Mkfifo(p, 0o600); err != nil {
				t.Error(err)
			}
		}},
		{"a file over the limit", func(t *testing.T, lw *landWorld, p string) {
			if err := os.WriteFile(p, bytes.Repeat([]byte("x"), instancekey.EnvReadLimit+1), 0o644); err != nil {
				t.Error(err)
			}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			lw := newLandWorld(t)
			src := filepath.Join(lw.uk.dd, offHost+".env")
			ps := watchParkSyncs(t, filepath.Join(lw.uk.dd, "nothing-is-parked-here"))
			planted := false
			ps.hook = func(_, d string) {
				// filesOK's sync of the data directory, after the extraction.
				if d == lw.uk.dd && isDir(filepath.Join(lw.uk.dd, offHost)) && lexists(src) && !planted {
					planted = true
					if err := os.Remove(src); err != nil {
						t.Error(err)
					}
					c.plant(t, lw, src)
				}
			}
			landWithin(t, 20*time.Second, unblockFIFO(src), func() { lw.flipAndLand(1) })
			if !planted {
				t.Fatal("fixture: nothing was planted")
			}
			r := lw.report()
			if e := r.Items["env"]; e.OK || e.Reason != "the env file could not be read" || r.Phase == moves.OfflinePhaseFailed {
				t.Fatalf("env item %+v, phase %s", e, r.Phase)
			}
			if p := r.Items["env-pin"]; p.OK || p.Reason != "the launch environment could not be composed" {
				t.Fatalf("env-pin item %+v", p)
			}
			lw.uk.tick()
			lw.requireLanded()
			lw.requireSourceBytes()
		})
	}
}

// The env pin is composed only from an env file the env item verified. With
// no env file at the source, a regular one carrying a setting the source
// never had appears once the files item is OK: the env item waits for the
// park, and the pin waits with it rather than fail the report.
func TestOfflineLandEnvPinWaitsForTheEnvItem(t *testing.T) {
	lw := newNoEnvLandWorld(t)
	src := filepath.Join(lw.uk.dd, offHost+".env")
	ps := watchParkSyncs(t, src)
	planted := false
	ps.hook = func(_, d string) {
		if d == lw.uk.dd && isDir(filepath.Join(lw.uk.dd, offHost)) && !planted {
			planted = true
			writeFile(t, src, "EXTRA_SETTING=on\n")
		}
	}
	lw.flipAndLand(1)
	if !planted {
		t.Fatal("fixture: nothing was planted")
	}
	r := lw.report()
	if p := r.Items["env-pin"]; p.OK || p.Reason != "the launch environment could not be composed" || r.Phase == moves.OfflinePhaseFailed {
		t.Fatalf("env-pin %+v, phase %s", p, r.Phase)
	}
	lw.uk.tick()
	lw.requireLanded()
}

// With no env file at the source, the env item decides absence by Lstat: a
// dangling link that appears once the files item is OK is an entry, so the
// env item waits, and the next pass parks it and lands.
func TestOfflineLandEnvItemSeesALinkThatAppearsAfterTheFiles(t *testing.T) {
	lw := newNoEnvLandWorld(t)
	src := filepath.Join(lw.uk.dd, offHost+".env")
	ps := watchParkSyncs(t, src)
	planted := false
	ps.hook = func(_, d string) {
		if d == lw.uk.dd && isDir(filepath.Join(lw.uk.dd, offHost)) && !planted {
			planted = true
			if err := os.Symlink("gone", src); err != nil {
				t.Error(err)
			}
		}
	}
	lw.flipAndLand(1)
	if !planted {
		t.Fatal("fixture: nothing was planted")
	}
	if c := lw.report().Items["env"]; c.OK || c.Reason != "the env file is not the source's" || lw.state() != provision.OfflineLanding {
		t.Fatalf("env item %+v, state %s", c, lw.state())
	}
	if p := lw.report().Phase; p == moves.OfflinePhaseFailed {
		t.Fatal("the report failed: an entry that appeared waits for a park")
	}
	lw.uk.tick()
	lw.requireLanded()
	if _, ok := lw.parked(moves.OfflineParkTargetBefore)[offHost+".env"]; !ok {
		t.Fatalf("not parked: %v", keysOf(lw.parked(moves.OfflineParkTargetBefore)))
	}
}

// A seal with no env file never reads the target's env file: the files are
// compared without it, and when they match the env file is parked alone,
// so a files directory that already matches is left where it is.
func TestOfflineLandNoEnvSealParksTheEnvAloneWhenTheFilesMatch(t *testing.T) {
	lw := newNoEnvLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	files := tree(t, filepath.Join(lw.uk.dd, offHost))
	writeFile(t, filepath.Join(lw.uk.dd, offHost+".env"), "CARLOS_INSTANCE_KEY=minted-on-the-target\n")
	lw.uk.tick()
	lw.requireLanded()
	lw.requireSourceBytes()
	parked := lw.parked(moves.OfflineParkTargetBefore)
	if _, ok := parked[offHost+".env"]; !ok {
		t.Fatalf("the env file was not parked: %v", keysOf(parked))
	}
	for k := range parked {
		if strings.HasPrefix(k, offHost+"/") {
			t.Fatalf("the matching files directory was parked: %v", keysOf(parked))
		}
	}
	if got := tree(t, filepath.Join(lw.uk.dd, offHost)); !reflect.DeepEqual(got, files) {
		t.Fatal("the files directory changed")
	}
}

// When the seal carries an env file, only a regular file holding its bytes
// counts as the seal's. A link to a file with those very bytes is parked as
// a link, not written over, and the sealed env file lands as a regular file.
func TestOfflineLandParksAnEnvLinkEvenToTheSealedBytes(t *testing.T) {
	lw := newLandWorld(t)
	elsewhere := filepath.Join(t.TempDir(), "env")
	writeFile(t, elsewhere, string(mustRead(t, lw.srcEnv)))
	src := filepath.Join(lw.uk.dd, offHost+".env")
	if err := os.Symlink(elsewhere, src); err != nil {
		t.Fatal(err)
	}
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.requireSourceBytes()
	if st, err := os.Lstat(src); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("the landed env file: %v %v", st, err)
	}
	parked := filepath.Join(moves.OfflineParkDir(lw.uk.dd, offHost, offID, moves.OfflineParkTargetBefore), offHost+".env")
	if got, err := os.Readlink(parked); err != nil || got != elsewhere {
		t.Fatalf("the parked entry: %q %v", got, err)
	}
}

// With no env file at the source, extraction is given no env path: an env
// file that appears after the park and before the extraction is not
// removed. The env item waits while it is there, and the next pass parks it
// beside the first.
func TestOfflineLandExtractsNoEnvOverAnEntryThatAppearsAfterThePark(t *testing.T) {
	lw := newNoEnvLandWorld(t)
	src := filepath.Join(lw.uk.dd, offHost+".env")
	if err := os.Symlink("gone", src); err != nil {
		t.Fatal(err)
	}
	ps := watchParkSyncs(t, src)
	appeared := false
	ps.hook = func(phase, d string) {
		if phase == "after" && d == lw.uk.dd && !appeared {
			appeared = true
			writeFile(t, src, "appeared\n")
		}
	}
	lw.flipAndLand(1)
	if !appeared {
		t.Fatal("fixture: nothing appeared")
	}
	if b, err := os.ReadFile(src); err != nil || string(b) != "appeared\n" {
		t.Fatalf("the entry that appeared after the park: %q %v", b, err)
	}
	if c := lw.report().Items["env"]; c.OK {
		t.Fatal("the env item is OK with an env file the source never had")
	}
	lw.uk.tick()
	lw.requireLanded()
	lw.requireSourceBytes()
	parked := lw.parked(moves.OfflineParkTargetBefore)
	for _, name := range []string{offHost + ".env", offHost + ".env" + parkCopySep + "1"} {
		if _, ok := parked[name]; !ok {
			t.Fatalf("%s not parked: %v", name, keysOf(parked))
		}
	}
}

// Failing to look the env file up is not its absence: nothing is extracted
// or removed, the files item waits, and the next pass that can look it up
// parks it and lands.
func TestOfflineLandWaitsWhenTheEnvFileCannotBeLookedUp(t *testing.T) {
	lw := newNoEnvLandWorld(t)
	src := filepath.Join(lw.uk.dd, offHost+".env")
	if err := os.Symlink("gone", src); err != nil {
		t.Fatal(err)
	}
	prev := envLstat
	t.Cleanup(func() { envLstat = prev })
	envLstat = func(p string) (os.FileInfo, error) {
		return nil, &os.PathError{Op: "lstat", Path: p, Err: syscall.EIO}
	}
	lw.flipAndLand(1)
	if _, err := os.Lstat(src); err != nil {
		t.Fatalf("the env file is gone after a failed lookup: %v", err)
	}
	if c := lw.report().Items["files"]; c.OK || c.Reason != "the env file the target held could not be parked" {
		t.Fatalf("files item %+v", c)
	}
	if p := lw.report().Phase; p == moves.OfflinePhaseFailed || lw.state() != provision.OfflineLanding {
		t.Fatalf("phase %s, state %s", p, lw.state())
	}
	if isDir(filepath.Join(lw.uk.dd, offHost)) {
		t.Fatal("the archive was extracted after a failed lookup")
	}
	envLstat = prev
	lw.uk.tick()
	lw.requireLanded()
	lw.requireSourceBytes()
	if _, ok := lw.parked(moves.OfflineParkTargetBefore)[offHost+".env"]; !ok {
		t.Fatalf("not parked: %v", keysOf(lw.parked(moves.OfflineParkTargetBefore)))
	}
}

// A nested source keeps launch descriptors (launch.<role>.json and
// launch.gen.<n>.json) beside its files directory. They are the platform's,
// not carried, and the landing neither expects nor makes them: it lands the
// files directory alone, flat.
func TestOfflineLandANestedSourceWithLaunchFiles(t *testing.T) {
	lw := newLandWorldWith(t, landOpts{nested: true})
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.requireSourceBytes()
	for rel := range tree(t, lw.uk.dd) {
		if strings.Contains(filepath.Base(rel), "launch.") {
			t.Fatalf("the target holds %s", rel)
		}
	}
}

// --- the target's own live build (final review, return moves) --------------------

const landOlderBuild = "the target box still holds an older build of this instance. see the offline move runbook"

// stageLive gives the target box a live link for the host naming version v
// of the app, as a box the instance once left keeps it after retirement: a
// staged executable in the version store and the link to it.
func (lw *landWorld) stageLive(v string) string {
	t := lw.t
	t.Helper()
	writeFile(t, release.VersionPath(lw.uk.opt, lw.wd.acct, v, "app"), "#!/bin/sh\nexit 0\n")
	if err := release.PointLive(context.Background(), nil, lw.uk.opt, offHost, lw.wd.acct, v, "app"); err != nil {
		t.Fatal(err)
	}
	target, err := os.Readlink(release.LiveLink(lw.uk.opt, offHost))
	if err != nil {
		t.Fatal(err)
	}
	return target
}

// requireNoWake: the row is still held landing by the move, the edges file
// does not list it (so the edge never hands it to the activator), and a
// scheduled tick for it, the one wake source that reaches a held row, is
// answered with the maintenance page without reaching the exec backend.
func (lw *landWorld) requireNoWake(when string) {
	t := lw.t
	t.Helper()
	rt := lw.uk.row(offHost)
	if rt == nil || rt.Status != "landing" || rt.HoldOp != offID {
		t.Fatalf("%s: the target row %+v is not held by the move", when, rt)
	}
	lw.uk.edges()
	if lw.uk.lists(offHost) {
		t.Fatalf("%s: the edges file lists the host", when)
	}
	proxied := false
	rec := httptest.NewRecorder()
	lw.uk.svc.ServeScheduled(rec, httptest.NewRequest("POST", "http://"+offHost+"/jobs/remind", nil), *rt,
		http.HandlerFunc(func(http.ResponseWriter, *http.Request) { proxied = true }))
	if proxied || rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("%s: a scheduled tick on the target was answered %d (proxied %v)", when, rec.Code, proxied)
	}
	if rt := lw.uk.row(offHost); rt == nil || rt.Status != "landing" || rt.HoldOp != offID {
		t.Fatalf("%s: after the tick the target row is %+v", when, rt)
	}
}

// A return move after an upgrade: the target box is one the instance left
// on an older build, and it still keeps that build's live link (retirement
// leaves the root-owned link). The channel names the sealed build, so only
// the link can tell. The landing fails the release item with MV-O177 and
// every other item lands; the record stays offline-landing; nothing can
// wake the row; the link is left exactly as it was. Open, reached even so,
// verifies the item again and keeps the hold. A link that names the sealed
// build passes, and open then releases the row.
func TestOfflineLandRefusesAnOlderLiveBuildOnTheTarget(t *testing.T) {
	lw := newLandWorld(t)
	old := lw.stageLive("v0")
	lw.flipAndLand(2)
	if st := lw.state(); st != provision.OfflineLanding {
		t.Fatalf("state %s with an older live build on the target", st)
	}
	r := lw.report()
	if r.Phase != moves.OfflinePhaseFailed || r.Items["release"].OK || r.Items["release"].Reason != landOlderBuild {
		t.Fatalf("phase %s, release %+v", r.Phase, r.Items["release"])
	}
	for id, c := range r.Items {
		if id != "release" && !c.OK {
			t.Fatalf("%s not OK: %+v", id, c)
		}
	}
	lw.requireNoWake("after the landing")
	if got, err := os.Readlink(release.LiveLink(lw.uk.opt, offHost)); err != nil || got != old {
		t.Fatalf("the live link is %q (%v), want it left at %q", got, err, old)
	}

	// Open, forced past the door's landed gate, verifies again and refuses.
	lw.wd.landed()
	lw.wd.open()
	lw.uk.tick()
	lw.uk.tick()
	if r := lw.report(); r.Phase == moves.OfflinePhaseOpened || r.Items["release"].Reason != landOlderBuild {
		t.Fatalf("open with an older live build: %s %+v", r.Phase, r.Items["release"])
	}
	lw.requireNoWake("at open")
	lw.requireNoTargetLease()

	// The same link naming the sealed build: open releases the row.
	lw.stageLive(sealVersion)
	lw.uk.tick()
	if rt := lw.uk.row(offHost); rt == nil || rt.Status != "ready" || rt.HoldOp != "" {
		t.Fatalf("not opened with the sealed live build: %+v (%+v)", rt, lw.report().Items)
	}
	if r := lw.report(); r.Phase != moves.OfflinePhaseOpened {
		t.Fatalf("phase %s", r.Phase)
	}
}

// A live link that names another build fails at open too: the landing was
// clean (no link), and the link appears before open.
func TestOfflineLandOpenRefusesALiveBuildThatAppeared(t *testing.T) {
	lw := newLandWorld(t)
	lw.flipAndLand(1)
	lw.requireLanded()
	lw.stageLive("v0")
	lw.wd.open()
	lw.uk.tick()
	if r := lw.report(); r.Phase == moves.OfflinePhaseOpened || r.Items["release"].Reason != landOlderBuild {
		t.Fatalf("open with another live build: %s %+v", r.Phase, r.Items["release"])
	}
	lw.requireNoWake("at open")
}
