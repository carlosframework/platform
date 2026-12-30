package ops

// The hibernation half of the restore drill.
//
// FleetDBs deliberately EXCLUDES hibernating exec routes from
// /etc/litestream.yml — the activator's embedded litestream owns their
// replication under the lease, and a second replicator on the same WAL would
// corrupt the replica (Eleven's lesson). The unintended consequence was that
// the fleet's LARGEST set of app databases was the one set nobody ever
// restore-drilled: their replicas live in the instances bucket under
// <CARLOS_HIBERNATE_PREFIX>/<host>/, and the first thing to find out whether
// one restores clean was a real user's wake.
//
// This pass closes that. It is a READER: it restores each replica into a
// throwaway file and integrity-checks it (see lease.VerifyReplica for why
// that needs no lease and cannot shadow the true holder's state), so it can
// run against instances that are asleep, awake and actively replicating, or
// anywhere in between.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/aws/smithy-go"
	"github.com/benbjohnson/litestream"
	"github.com/superfly/ltx"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbdoor"
	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/plaincopy"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// HibernatingRoute is one instance this drill owns: the host names its replica
// prefix, and DBPath is the live database the replica is supposed to be
// tracking — carried because "restores clean" and "is current" are two
// different questions and the second one needs the source. Account and App
// name the instance's provision record, which the identity bracket reads:
// Account as the record files it (a route's "" is the ops account).
// Sidecar says the record is a sidecar's (sidecars/<name>.json), not an
// instance's. HA says a group box's drill assignment decides who drills
// it; a non-HA row is drilled by the box that holds it. Hibernate is the
// row's own hibernate flag: the drill also owns resident rootfs rows,
// which never sleep and, like HA rows, are outside the daily plain
// copy's slice 1.
type HibernatingRoute struct {
	Host      string
	DBPath    string
	Account   string
	App       string
	Sidecar   bool
	HA        bool
	Hibernate bool
	Gated     bool // behind an import's gate: no visitor is served from it
	image     imageRoute
}

// HibernatingHosts lists the routes whose replication the activator owns —
// exactly the set FleetDBs filters out, derived with the SAME conditions so
// the two cannot drift into a gap that belongs to neither pass.
func HibernatingHosts(reg *registry.Registry) ([]HibernatingRoute, error) {
	routes, err := reg.List()
	if err != nil {
		return nil, err
	}
	var hosts []HibernatingRoute
	for _, r := range routes {
		// BackingUnit tenants are the box-wide replicator's job (their wake is
		// systemctl and the activator never replicates them) — FleetDBs adds
		// them, so this pass must not claim them.
		if r.Backing == registry.BackingUnit {
			continue
		}
		// FleetDBsWithSkipped's exclusion, the same expression: a resident
		// rootfs row is drilled here, never by box-wide litestream.
		// An HA instance is drilled whatever its build says: every build
		// runs under its lease, and its database stays replicated.
		if (!r.Stateless || r.HA) && r.ActivatorLeased() && r.DBPath != "" {
			hosts = append(hosts, HibernatingRoute{Host: r.Host, DBPath: r.DBPath,
				Account: registry.EffectiveAccount(r.Account), App: r.App, Sidecar: r.IsSidecar(), HA: r.HA,
				Hibernate: r.Hibernate, Gated: r.ImportGate != "", image: localImageRoute(r)})
		}
	}
	sort.Slice(hosts, func(i, j int) bool { return hosts[i].Host < hosts[j].Host })
	return hosts, nil
}

// The reasons the drill gives a failed or unverified verdict, besides
// dbverify's own not_reached, no_assignment and no_record.
const (
	// ReasonRecordChanged: the instance's record changed between the
	// bracket's open and close: it went, left this box's region, or names
	// another incarnation.
	ReasonRecordChanged = "record_changed"
	// ReasonMoving: the instance was mid-move when the bracket opened or
	// closed.
	ReasonMoving = "moving"
	// ReasonImportAborted: the instance's import was aborted or refused and is
	// not fully undone yet. That takes minutes, so it counts towards the streak: three
	// such nights running alert.
	ReasonImportAborted = "import_aborted"
	// ReasonRecordUnreadable: the record could not be read to open or close
	// the bracket, so nothing the restore found can be bound to an
	// instance.
	ReasonRecordUnreadable = "record_unreadable"
	// ReasonNothingReplicated: the replica holds nothing to restore yet.
	ReasonNothingReplicated = "nothing_replicated"
	// ReasonPlanMoved: the planned position, or an object it needed, was
	// compacted away before it could be read, twice running.
	ReasonPlanMoved = "plan_moved"
	// ReasonRestoreError: the replica restored into a copy its check proved
	// damaged, its LTX failed its checksum or was not LTX, or no restore can
	// be planned from the files it holds, because one is missing (a failed
	// verdict). Only proven damage is failed.
	ReasonRestoreError = "restore_error"
	// ReasonHiddenFiles: a restore would leave out newer files the replica
	// holds, so it is refused until somebody has looked (a failed verdict).
	// The files themselves are not damaged.
	ReasonHiddenFiles = "hidden_files"
	// ReasonStorageUnavailable: listing failed, or the restore failed any
	// way that is not proven damage: on the storage (an API,
	// network or credential error, a body cut short), on this box's own
	// disk (out of space, permissions, a copy that would not open), or with
	// an error the drill does not recognise. It says nothing certain about
	// the copy.
	ReasonStorageUnavailable = "storage_unavailable"
	// ReasonStale covers a trailing counter on the lease holder or a
	// stable image mismatch on a fixed sleeping home.
	ReasonStale = "stale"
)

// assignmentMaxAge is how old a group box's drill assignment may be when
// the run reads it: the agent rewrites it every five minutes, so an older
// one comes from an agent that has stopped.
const assignmentMaxAge = 15 * time.Minute

// Bind repeat observations to the generation already selected by the
// resolver. No second head read is needed.
type generationReader struct {
	dbdoor.ReplicaReader
	generation string
}

// The seams the tests drive; production points them at the hibernate
// bucket and the box's own disk.
var (
	// openReplica resolves the host's replica (lease.ResolveReplica: the
	// generation its head.json names, or the root without one) and hands
	// back that one generation's reader, so a drill plans and restores
	// inside it alone (spec 2026-11-12 §6.1, G4).
	openReplica = func(ctx context.Context, bucket, prefix, region string) (dbdoor.ReplicaReader, error) {
		r, err := lease.ResolveReplica(ctx, bucket, prefix, region)
		if err != nil {
			return nil, err
		}
		return generationReader{r.Client, r.Generation}, nil
	}
	// verifyAt restores the planned position through the planner's own
	// listing (member backups 2a, R2): it holds a reader that can only list
	// and open, and lists nothing the plan did not.
	verifyAt  = verifyDrillAt
	lockState = lease.LockState
	// openStaging opens this box's data bucket for the staged-copy check
	// (stagedCopy): the bucket a move stages into and the activator's
	// first wake promotes from. Once per run.
	openStaging = func(ctx context.Context, bucket, region string) (release.PageLister, error) {
		st, err := lease.NewFilesStore(ctx, bucket, region)
		if err != nil {
			return nil, err
		}
		pl, ok := st.(release.PageLister)
		if !ok {
			return nil, errors.New("the data bucket has no bounded listing")
		}
		return pl, nil
	}
	localFreshness = hibernateFreshness
	// publishTicker is the run's publication clock: ticks every d, and a
	// stop.
	publishTicker = func(d time.Duration) (<-chan time.Time, func()) {
		t := time.NewTicker(d)
		return t.C, t.Stop
	}
	// publishTickDone is called once each tick has been handled (published,
	// or skipped with nothing new). Production does nothing; a test waits
	// on it, since a tick's receipt says nothing about when its handling
	// ends.
	publishTickDone = func() {}
)

// Drill is one run's settings. Cfg names the hibernate bucket; Store is the
// deployment bucket the provision records are read from; Region is this
// box's region, which an instance's record must name exactly ("" on a
// home-region box, whose records carry ""); SelfRef is this
// box's reference, the owner its lease locks carry; TmpDir is the on-disk
// scratch each restore lands in.
//
// Budget is the run's deadline (none when zero): no host starts once it is
// spent by the run's clock, and the context every step runs under ends
// when it passes, so a restore blocked in its download is abandoned too.
// Max caps the hosts drilled (none when zero). PublishEvery is how often,
// by the wall clock, the run hands what it has finished to its publisher
// (only at the end when zero).
type Drill struct {
	Cfg          *activator.Config
	Store        release.Store
	Region       string
	SelfRef      string
	TmpDir       string
	Budget       time.Duration
	Max          int
	PublishEvery time.Duration
	// Prior is the record this box published last (nil when none): a host
	// whose verdict there, for the same incarnation, shows it once had data
	// is never left out for having none now.
	Prior *dbverify.Record

	// staging is the data bucket the staged-copy check lists, opened once
	// by VerifyHibernating; stagingErr is why it could not be.
	staging    release.PageLister
	stagingErr error
	fixedDir   string
	inspect    func(string)
}

// VerifyHibernating restore-drills the given hosts in order and returns a
// verdict per host it finished. A host abandoned at the deadline (or when
// the run is stopped) gets an attempt marker, not a verdict: unverified,
// not_reached, AttemptedAt now, which Merge stamps on the verdict the host
// already had, so OldestFirst puts it at the back of the next run (Fable
// P2-3). The hosts after the budget or the cap are absent: Merge keeps
// their earlier verdict, or records them not_reached, rather than
// inventing coverage.
//
// Order is the caller's: pass hosts oldest-verified-first so a fleet larger
// than one run's budget is still covered completely, just over several
// nights.
//
// publish (when not nil) is handed everything finished so far on a
// wall-clock ticker every PublishEvery, whatever the host in progress is
// doing, so a restore blocked for half an hour does not hold back the
// verdicts finished before it, and once more at the end. It reports
// whether the bucket took it: a tick is skipped only when nothing new has
// finished since the last publish that succeeded, so a failed upload is
// retried on the next tick (Astra P2-2). publish is never
// called twice at once, and never after VerifyHibernating returns: the
// ticker is stopped and its goroutine gone before the final publish. It
// must publish under its own context: the run's may have ended by then.
//
// Each host is bracketed (P-11): its record is read before planning and
// again after the last replica byte, and any difference discards what the
// restore found. So is its move staging (R1): a staged copy waiting for
// the first wake's promotion at either end is unverified, moving. The counter comparison requires a proven local lease.
// Only a fixed sleeping home can compare images with an explicitly absent lease.
//
// A host whose bracket closed clean with nothing replicated, and whose
// live database is proven absent (noDatabase, and for an HA host this box
// holds its lease), has no database to back up (a static site, an
// instance that never opened one): it gets no verdict and is left out
// (RunResults.LeftOut), unless the prior record shows this incarnation
// once had data. The record lists it under LeftOut, never in Hosts.
func VerifyHibernating(ctx context.Context, d Drill, hosts []HibernatingRoute, now func() time.Time, publish func(RunResults) bool) RunResults {
	start := now()
	runCtx, cancel := ctx, context.CancelFunc(func() {})
	if d.Budget > 0 {
		runCtx, cancel = context.WithTimeout(ctx, d.Budget)
	}
	defer cancel()
	d.staging, d.stagingErr = openStaging(runCtx, d.Cfg.Bucket, d.Cfg.Region)

	var res runResults
	if publish != nil && d.PublishEvery > 0 {
		ticks, stopTicker := publishTicker(d.PublishEvery)
		done, exited := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(exited)
			for {
				select {
				case <-done:
					return
				case <-ticks:
					if snap, version, ok := res.unpublished(); ok && publish(snap) {
						res.acknowledge(version)
					}
					publishTickDone()
				}
			}
		}()
		// Runs before the final publish below: the ticker stops and the
		// goroutine has returned, so no tick publishes after it.
		defer func() {
			stopTicker()
			close(done)
			<-exited
			publish(res.all())
		}()
	} else if publish != nil {
		defer func() { publish(res.all()) }()
	}

	visited := 0
	for _, rt := range hosts {
		if d.Max > 0 && visited >= d.Max {
			// A silent cap reads as full coverage: say what was left.
			fmt.Printf("hibernate-verify: %d of %d hosts this run (--max %d); the rest keep their previous verdict\n",
				visited, len(hosts), d.Max)
			break
		}
		if runCtx.Err() != nil || (d.Budget > 0 && !now().Before(start.Add(d.Budget))) {
			fmt.Printf("hibernate-verify: the run's budget (%s) is spent after %d of %d hosts; the rest keep their previous verdict\n",
				d.Budget, visited, len(hosts))
			break
		}
		visited++
		v, outcome := d.drillOne(runCtx, rt, now)
		switch outcome {
		case drillAbandoned:
			fmt.Printf("abandoned  %s: the run ended during its test; no verdict, and it goes to the back of the next run\n", rt.Host)
			res.add(rt.Host, dbverify.Verdict{Result: dbverify.ResultUnverified, Reason: dbverify.ReasonNotReached,
				Prefix: activator.HibernatePrefix(d.Cfg.Prefix, rt.Host), AttemptedAt: now().UTC()})
		case drillNoDatabase:
			fmt.Printf("left out   %s: no database here (nothing replicated, and no file at %s)\n", rt.Host, rt.DBPath)
			res.leaveOut(rt.Host, dbverify.LeftOut{At: v.VerifiedAt, Incarnation: v.Identity.Incarnation})
		default:
			res.add(rt.Host, v)
			printVerdict(rt.Host, v)
		}
	}
	return res.all()
}

// RunResults is what a run has finished: a verdict per host it decided
// (or abandoned, as not_reached), and the hosts it left out because they
// have no database to back up. A host left out has no verdict: the
// publisher records it under the record's LeftOut, out of Hosts, so it
// has no streak, no coverage, and no carry-over of an earlier verdict.
type RunResults struct {
	Verdicts map[string]dbverify.Verdict
	LeftOut  map[string]dbverify.LeftOut
}

// runResults is a run's verdicts so far, shared by the drill and the
// publish ticker.
type runResults struct {
	mu        sync.Mutex
	out       map[string]dbverify.Verdict
	leftOut   map[string]dbverify.LeftOut
	version   int // bumped by every add and leaveOut
	published int // the version the last successful ticker publish carried
}

func (r *runResults) add(host string, v dbverify.Verdict) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.out == nil {
		r.out = map[string]dbverify.Verdict{}
	}
	r.out[host] = v
	r.version++
}

// leaveOut records a host with no database to back up.
func (r *runResults) leaveOut(host string, lo dbverify.LeftOut) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.leftOut == nil {
		r.leftOut = map[string]dbverify.LeftOut{}
	}
	r.leftOut[host] = lo
	r.version++
}

// all is a copy of everything so far.
func (r *runResults) all() RunResults {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.snapshot()
}

// unpublished is a copy of everything so far and its version, when
// something was added since the last acknowledged publish.
func (r *runResults) unpublished() (RunResults, int, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.version == r.published {
		return RunResults{}, 0, false
	}
	return r.snapshot(), r.version, true
}

// snapshot copies the results; the caller holds mu.
func (r *runResults) snapshot() RunResults {
	left := make(map[string]dbverify.LeftOut, len(r.leftOut))
	for h, lo := range r.leftOut {
		left[h] = lo
	}
	return RunResults{Verdicts: cloneVerdicts(r.out), LeftOut: left}
}

// acknowledge records that the snapshot at version was published.
func (r *runResults) acknowledge(version int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if version > r.published {
		r.published = version
	}
}

func cloneVerdicts(m map[string]dbverify.Verdict) map[string]dbverify.Verdict {
	out := make(map[string]dbverify.Verdict, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

// printVerdict prints a host's result, and under it the host's plain
// line when the verdict carries a plain outcome (plain-backup spec §4.8):
// the approved words, with the key or the reason code.
func printVerdict(host string, v dbverify.Verdict) {
	switch {
	case v.ImageCheck == imageMatches:
		fmt.Printf("MATCHES    %s (restored copy matched the sleeping database at the check, txid %d)\n", host, v.TXID)
	case v.ImageCheck == imageDiffers:
		fmt.Printf("DIFFERS    %s: %s\n", host, v.Detail)
	case v.OK() && v.Freshness != dbverify.FreshnessNotStale:
		fmt.Printf("UNKNOWN    %s (restored clean, freshness unknown, txid %d)\n", host, v.TXID)
	case v.OK():
		fmt.Printf("NOT BEHIND %s (restored clean, change counter not behind the live file, txid %d)\n", host, v.TXID)
	case v.Result == dbverify.ResultFailed && v.Freshness == dbverify.FreshnessStale:
		fmt.Printf("BEHIND     %s: %s\n", host, v.Detail)
	case v.Unverified():
		fmt.Printf("unverified %s: %s %s\n", host, v.Reason, v.Detail)
	default:
		fmt.Printf("FAIL       %s: %s %s\n", host, v.Reason, v.Detail)
	}
	if why := imageSkipReason(v.ImageCheck); why != "" {
		fmt.Printf("           image comparison unknown: %s\n", why)
	}
	if p := v.Plain; p != nil {
		const indent = "           "
		switch plaincopy.Reason(p.LastAttempt) {
		case plaincopy.OK:
			fmt.Printf("%splain: copied %s\n", indent, p.LastOKKey)
		case plaincopy.Exists:
			fmt.Printf("%splain: already copied today (%s)\n", indent, p.LastOKKey)
		default:
			fmt.Printf("%splain: not copied: %s\n", indent, p.LastAttempt)
		}
	}
}

// plainSlice1 reports whether rt is a route the daily plain copy's slice
// 1 covers by its shape (spec §2): it hibernates, and is neither HA nor a
// sidecar. Its record's eligibility is judged at the final check (Task
// 9); until uploads are built every such pass records Off.
func plainSlice1(rt HibernatingRoute) bool {
	return rt.Hibernate && !rt.HA && !rt.Sidecar
}

// restoreKind is what the restore of one host came to, before the bracket
// closes.
type restoreKind int

const (
	restoreClean restoreKind = iota
	restoreNothing
	restorePlanMoved
	restoreFailed
	restoreUnavailable
)

type restoreResult struct {
	kind       restoreKind
	plan       dbdoor.RestorePlan
	counter    uint32
	counterErr error
	generation string
	snapshotAt time.Time // when the full copy it started from was made
	err        error
}

// drillOutcome is what drillOne came to for one host.
type drillOutcome int

const (
	// drillAbandoned: the run's context ended while the host was in
	// progress. No verdict; the run records it not_reached.
	drillAbandoned drillOutcome = iota
	// drillDecided: the host has a verdict.
	drillDecided
	// drillNoDatabase: the bracket closed clean, the replica holds
	// nothing, and the live database is proven absent: there is no
	// database to back up, so the host is left out of the record. The
	// verdict returned carries only the identity and VerifiedAt.
	drillNoDatabase
)

// drillOne tests one host.
func (d Drill) drillOne(ctx context.Context, rt HibernatingRoute, now func() time.Time) (dbverify.Verdict, drillOutcome) {
	prefix := activator.HibernatePrefix(d.Cfg.Prefix, rt.Host)
	v := dbverify.Verdict{Prefix: prefix, BracketOpenedAt: now().UTC()}
	unverified := func(reason, detail string) (dbverify.Verdict, drillOutcome) {
		v.Result, v.Reason, v.Detail = dbverify.ResultUnverified, reason, detail
		v.VerifiedAt = now().UTC()
		return v, drillDecided
	}

	id, code, detail, err := captureDrillIdentity(ctx, d.Store, d.Region, rt)
	if err != nil {
		if ctx.Err() != nil {
			return dbverify.Verdict{}, drillAbandoned
		}
		return unverified(ReasonRecordUnreadable, err.Error())
	}
	v.Identity = dbverify.Identity(id.Identity)
	switch code {
	case codeNoRecord:
		// No record of the host's family in this region when the test
		// began: there is no instance here to bind a test to. It holds the
		// streak and leaves coverage.
		return unverified(dbverify.ReasonNoRecord, detail)
	case dbreads.CodeMoving:
		return unverified(ReasonMoving, "the instance was moving when the test began")
	case codeImportAborted:
		return unverified(ReasonImportAborted, "its import was aborted or refused, and is not fully undone yet")
	}
	// A move that has landed here and not yet been promoted by the first
	// wake (R1): its record is at rest, but the copy the instance will wake
	// from is the staged one, not the replica this would test. Not tested;
	// and when the staging cannot be read, nothing is either.
	switch staged, err := d.stagedCopy(ctx, rt.Host); {
	case err != nil && ctx.Err() != nil:
		return dbverify.Verdict{}, drillAbandoned
	case err != nil:
		return unverified(ReasonStorageUnavailable, err.Error())
	case staged:
		return unverified(ReasonMoving, "the instance was moving when the test began")
	}

	// Each host restores into its own scratch directory, removed whatever
	// happens, so an abandoned download leaves nothing behind.
	// A box that cannot make one has learned nothing about the replica: no
	// verdict, as for a host the run did not reach.
	scratch, err := os.MkdirTemp(d.TmpDir, "drill-")
	if err != nil {
		fmt.Printf("hibernate-verify: %s: no scratch directory on this box: %v\n", rt.Host, err)
		return dbverify.Verdict{}, drillAbandoned
	}
	defer os.RemoveAll(scratch)

	check := d.beginImage(ctx, rt, id, prefix)
	if check.result.state == "" {
		check.result.state = imageInvalid
		d.inspect = func(path string) { check.result = d.inspectImage(ctx, rt, path, v.BracketOpenedAt) }
	}
	res := d.restore(ctx, prefix, scratch)
	if res.err != nil && ctx.Err() != nil {
		return dbverify.Verdict{}, drillAbandoned
	}
	// Freshness is read before the bracket closes, so a record change
	// while it is read discards it too.
	var fresh string
	var stale bool
	var staleDetail string
	if res.kind == restoreClean {
		fresh, stale, staleDetail = d.freshness(ctx, rt, prefix, res.counter, res.counterErr, &check)
		if ctx.Err() != nil {
			return dbverify.Verdict{}, drillAbandoned
		}
	}
	// An HA host's database lives on whichever box holds its lease, so
	// absence here proves nothing unless that is this box: the same lease
	// read freshness trusts, read before the bracket closes for the same
	// reason.
	ownsLease := false
	if res.kind == restoreNothing && rt.HA {
		ownsLease = d.holdsLease(ctx, prefix)
		if ctx.Err() != nil {
			return dbverify.Verdict{}, drillAbandoned
		}
	}

	code, err = confirmDrillIdentity(ctx, d.Store, rt, id)
	if err != nil {
		if ctx.Err() != nil {
			return dbverify.Verdict{}, drillAbandoned
		}
		return unverified(ReasonRecordUnreadable, "the record could not be read again after the restore, so its result was discarded: "+err.Error())
	}
	if code != "" {
		return unverified(bracketReason(code), "the instance changed during the test, so its result was discarded")
	}
	// The staging again: a move's copy that arrived during the test (a
	// landing, or its promotion racing the restore) discards the result,
	// so neither a stale pass nor a mixed-lineage failure can stand.
	switch staged, err := d.stagedCopy(ctx, rt.Host); {
	case err != nil && ctx.Err() != nil:
		return dbverify.Verdict{}, drillAbandoned
	case err != nil:
		return unverified(ReasonStorageUnavailable, "the move staging could not be read again after the restore, so its result was discarded: "+err.Error())
	case staged:
		return unverified(ReasonMoving, "the instance changed during the test, so its result was discarded")
	}

	v.VerifiedAt = now().UTC()
	switch res.kind {
	case restoreNothing:
		// Only here, with the bracket and the staging closed clean, and only
		// on a proven absence: a file that is there is a database with
		// nothing replicated, a real gap; so is a database this incarnation
		// once had, now lost with its copy.
		if noDatabase(rt.DBPath) && (!rt.HA || ownsLease) && !d.hadData(rt.Host, v.Identity) {
			return v, drillNoDatabase
		}
		v.Result, v.Reason, v.Detail = dbverify.ResultUnverified, ReasonNothingReplicated, "no replica yet"
		return v, drillDecided
	case restorePlanMoved:
		v.Result, v.Reason, v.Detail = dbverify.ResultUnverified, ReasonPlanMoved, res.err.Error()
		return v, drillDecided
	case restoreFailed:
		v.Result, v.Reason, v.Detail = dbverify.ResultFailed, ReasonRestoreError, res.err.Error()
		if errors.Is(res.err, lease.ErrHiddenFiles) {
			v.Reason = ReasonHiddenFiles
		}
		return v, drillDecided
	case restoreUnavailable:
		v.Result, v.Reason, v.Detail = dbverify.ResultUnverified, ReasonStorageUnavailable, res.err.Error()
		return v, drillDecided
	}
	v.TXID, v.WrittenAt, v.RestoredBytes = res.plan.TXID, res.plan.At, res.plan.RestoredBytes
	v.SnapshotAt = res.snapshotAt
	if check.result.state == imageMatches || check.result.state == imageDiffers {
		if !imageLeaseAbsent(lockState(ctx, d.Cfg.Bucket, prefix, d.Cfg.Region)) {
			check.result = imageResult{state: imageLease}
		}
		if ctx.Err() != nil {
			return dbverify.Verdict{}, drillAbandoned
		}
	}
	check.result.generation = res.generation
	v.ImageCheck = d.imageVerdict(&v, id, check.result)
	switch v.ImageCheck {
	case imageMatches:
		fresh = dbverify.FreshnessNotStale
	case imageDiffers:
		fresh, stale = dbverify.FreshnessStale, true
		staleDetail = "the restored copy differs from the sleeping database after 15 minutes without a local write"
		if v.BracketOpenedAt.Sub(check.result.last) <= staleGrace {
			staleDetail = "the sleeping database differed from the same backup on two nights"
		}
	}
	v.Freshness = fresh
	if stale {
		v.Result, v.Reason, v.Detail = dbverify.ResultFailed, ReasonStale, staleDetail
		return v, drillDecided
	}
	v.Result = dbverify.ResultPassed
	// The daily plain copy is attempted only after a pass (spec §4.1).
	// Uploads are not built yet, so a slice-1 host records the switch's
	// refusal; Task 9's plainCopy replaces this.
	if plainSlice1(rt) {
		v.Plain = &dbverify.PlainOutcome{LastAttempt: string(plaincopy.Off), LastAttemptAt: v.VerifiedAt,
			Prefix: v.Prefix, BracketOpenedAt: v.BracketOpenedAt}
	}
	return v, drillDecided
}

// noDatabase reports whether the live database at path is proven absent
// from this box: lstat answers that nothing at all is there. Any other
// answer (a file, a dangling symlink, a permission or path error) is not
// proof, and neither is a route with no path recorded, or a relative one,
// which would be looked up from the drill's working directory rather than
// where the instance keeps it.
func noDatabase(path string) bool {
	if path == "" || !filepath.IsAbs(path) {
		return false
	}
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

// hadData reports whether the prior record's verdict for host, about the
// same incarnation as id, shows the instance once had data: passed or
// failed, a restored position, or a decision ever. A prior verdict whose
// identity is unknown is not proof of another incarnation, so it counts.
func (d Drill) hadData(host string, id dbverify.Identity) bool {
	if d.Prior == nil {
		return false
	}
	p, ok := d.Prior.Hosts[host]
	if !ok {
		return false
	}
	if p.Identity != (dbverify.Identity{}) && p.Identity.Incarnation != id.Incarnation {
		return false
	}
	return p.Result == dbverify.ResultPassed || p.Result == dbverify.ResultFailed || p.TXID != 0 || !p.LastDecidedAt.IsZero()
}

// stagedCopy reports whether a move's staged copy of host waits under
// moves/<host>/ in this box's data bucket (member backups 2a, R1). That is
// what the activator's first wake trusts (promoteStagedReplica): any
// object there, of any name, is mirrored over instances/<host>/ before
// the restore, because staging wins over the own prefix. While one waits,
// the replica the drill would test is not the instance's: after an offline
// move lands it is empty, or an orphan of an earlier stay on this box that
// restores clean. The listing asks for one key, read-only, as the
// console's restore staging check does (hostHasStaging); the trailing
// slash keeps app.example.co from seeing app.example.com's keys. An error
// is returned, never read as nothing staged.
func (d Drill) stagedCopy(ctx context.Context, host string) (bool, error) {
	if d.stagingErr != nil {
		return false, fmt.Errorf("move staging: %w", d.stagingErr)
	}
	if d.staging == nil {
		return false, errors.New("move staging: the data bucket was not opened")
	}
	prefix := activator.MovesPrefix(host)
	if host == "" || !strings.HasSuffix(prefix, "/") {
		return false, fmt.Errorf("move staging: no staging prefix for %q", host)
	}
	keys, err := d.staging.ListPage(ctx, prefix, "", 1)
	if err != nil {
		return false, fmt.Errorf("move staging: list %s: %w", prefix, err)
	}
	if len(keys) == 0 {
		return false, nil
	}
	if !strings.HasPrefix(keys[0], prefix) {
		return false, fmt.Errorf("move staging: the listing of %s returned %q, outside it", prefix, keys[0])
	}
	return true, nil
}

// bracketReason is the verdict reason for a bracket code.
func bracketReason(code string) string {
	if code == dbreads.CodeMoving {
		return ReasonMoving
	}
	return ReasonRecordChanged
}

// Only the post-integrity callback can produce this internal signal.
var errNoDrillCounter = errors.New("drill counter unavailable")

func verifyDrillAt(ctx context.Context, rd lease.ReplicaReader, prefix, dir string, txid uint64) (uint32, error) {
	return inspectDrillAt(ctx, rd, prefix, dir, txid, nil)
}

func inspectDrillAt(ctx context.Context, rd lease.ReplicaReader, prefix, dir string, txid uint64, inspect func(string)) (uint32, error) {
	return lease.VerifyDrillAt(ctx, rd, prefix, dir, txid, func(path string) (uint32, error) {
		h, _, err := drillHeader(path)
		if err != nil {
			return 0, errNoDrillCounter
		}
		if inspect != nil {
			inspect(path)
		}
		return h.Counter, nil
	})
}

// restore plans the newest copy and restores exactly the planned position,
// through the plan's own listing (R2), so the restore lists nothing again.
// Compaction between the two can make that position unrestorable, or
// remove an object the plan named before its header or contents are read
// (os.ErrNotExist, as the S3 client reports a missing key); that is not a
// failure, so it plans once more, and a second miss is restorePlanMoved.
//
// Only proven damage is restoreFailed: a copy the check proved damaged
// (lease.ErrCheckFailed: integrity_check not ok, SQLite's corrupt or
// not-a-database verdict, no tables), an LTX that failed its checksum or
// was not an LTX file (ltxDamage) with no storage or transport error behind
// it, or files the planner refuses with every level listed, twice
// (lease.ErrNoRestorableBackup: a file is missing). Every other error is
// restoreUnavailable: a listing that failed or broke off, the
// storage's or this box's disk's (storageError), a body cut short
// (io.ErrUnexpectedEOF), a check that could not open the copy, and any
// error the drill does not recognise. An error once ctx has ended is the
// run's, and the caller abandons the host.
func (d Drill) restore(ctx context.Context, prefix, dir string) restoreResult {
	// One resolution for the whole restore (spec 2026-11-12 G4): the re-plan
	// after a compaction reads the generation the first plan did, even if
	// head.json has moved on since.
	rd, err := openReplica(ctx, d.Cfg.Bucket, prefix, d.Cfg.Region)
	if err != nil {
		return restoreResult{kind: restoreUnavailable, err: fmt.Errorf("plan: %w", err)}
	}
	var last restoreResult
	refused := false
	for attempt := 0; attempt < 2; attempt++ {
		plan, listed, err := d.plan(ctx, rd)
		switch {
		case errors.Is(err, dbdoor.ErrNothingReplicated):
			return restoreResult{kind: restoreNothing, err: err}
		case errors.Is(err, lease.ErrNoRestorableBackup):
			// Backup files no restore can be planned from (no file to start
			// at, or one missing further on): proven damage, a failure, never
			// "no replica yet" (#2053). It is said of a whole listing, and
			// only once a second one says the same, because it pages.
			last = restoreResult{kind: restoreFailed, err: fmt.Errorf("plan: %w", err)}
			if !refused {
				refused, attempt = true, 0 // the next attempt is the last one
			}
			continue
		case err != nil && ctx.Err() == nil && errors.Is(err, os.ErrNotExist):
			last = restoreResult{kind: restorePlanMoved, err: fmt.Errorf("plan: %w", err)}
			continue
		case ltxDamage(err) && !storageError(err):
			return restoreResult{kind: restoreFailed, err: fmt.Errorf("plan: %w", err)}
		case err != nil:
			return restoreResult{kind: restoreUnavailable, err: fmt.Errorf("plan: %w", err)}
		}
		var counter uint32
		if d.inspect != nil {
			counter, err = inspectDrillAt(ctx, listed, prefix, dir, plan.TXID, d.inspect)
		} else {
			counter, err = verifyAt(ctx, listed, prefix, dir, plan.TXID)
		}
		switch {
		case err == nil || errors.Is(err, errNoDrillCounter):
			resolved, _ := rd.(generationReader)
			made, aerr := dbdoor.FullCopyAt(ctx, listed, plan)
			if aerr != nil {
				// The restore is as good, and the copy's age is what it was
				// last found to be.
				log.Printf("restore drill: %s: the full copy's date is unknown: %v", prefix, aerr)
			}
			return restoreResult{kind: restoreClean, plan: plan, counter: counter, counterErr: err, generation: resolved.generation, snapshotAt: made}
		case ctx.Err() != nil:
			return restoreResult{kind: restoreUnavailable, plan: plan, err: err}
		case errors.Is(err, lease.ErrCheckFailed):
			return restoreResult{kind: restoreFailed, plan: plan, err: err}
		case errors.Is(err, litestream.ErrTxNotAvailable), errors.Is(err, os.ErrNotExist):
			last = restoreResult{kind: restorePlanMoved, plan: plan, err: err}
			continue
		case errors.Is(err, lease.ErrNoReplica):
			return restoreResult{kind: restoreNothing, err: err}
		case ltxDamage(err) && !storageError(err):
			return restoreResult{kind: restoreFailed, plan: plan, err: err}
		}
		return restoreResult{kind: restoreUnavailable, plan: plan, err: err}
	}
	return last
}

// ltxDamage reports whether err carries one of the LTX format's own damage
// verdicts: a checksum that does not match, a checksum missing or
// malformed, a file that is not LTX, or litestream's corrupted-file error.
func ltxDamage(err error) bool {
	for _, target := range []error{ltx.ErrChecksumMismatch, ltx.ErrNoChecksum, ltx.ErrInvalidChecksumFormat,
		ltx.ErrInvalidFile, litestream.ErrChecksumMismatch, litestream.ErrLTXCorrupted} {
		if errors.Is(err, target) {
			return true
		}
	}
	return false
}

// storageError reports whether err came from reaching the copy's storage
// (an AWS API or operation error, a network or URL error) or from this
// box's own system calls (a path, link or syscall error, an errno: out of
// space, permissions), rather than from the copy's bytes. litestream wraps
// the storage's errors with %w, and lease's verify restore adds the last
// error the replica gave a read where litestream drops it.
func storageError(err error) bool {
	var (
		api   smithy.APIError
		op    *smithy.OperationError
		nerr  net.Error
		uerr  *url.Error
		perr  *fs.PathError
		lerr  *os.LinkError
		serr  *os.SyscallError
		errno syscall.Errno
	)
	return errors.As(err, &api) || errors.As(err, &op) || errors.As(err, &nerr) || errors.As(err, &uerr) ||
		errors.As(err, &perr) || errors.As(err, &lerr) || errors.As(err, &serr) || errors.As(err, &errno)
}

// plan plans the newest copy and returns the listing it planned from, the
// only reader the restore is given: each level is listed once per attempt,
// and a file compacted away since answers os.ErrNotExist, which plans
// again. rd is the restore's one resolution (openReplica), so every plan
// and restore of a host reads one generation.
func (d Drill) plan(ctx context.Context, rd dbdoor.ReplicaReader) (dbdoor.RestorePlan, dbdoor.ReplicaReader, error) {
	return dbdoor.PlanListed(ctx, rd)
}

// freshness is the counter check (P-14): this box must provably hold the
// live lease, the lock read without error, held, and owned by this box's
// reference. Anywhere else the live database is somewhere this box cannot
// see, so the answer is unknown and the local file is not opened. A group
// box's sleeping host carries a release marker, which ParseOwner refuses:
// unknown, as the plan expects.
func (d Drill) freshness(ctx context.Context, rt HibernatingRoute, prefix string, counter uint32, counterErr error, check *imageCheck) (fresh string, stale bool, detail string) {
	if check.checked {
		if check.localOwner == "" {
			return dbverify.FreshnessUnknown, false, ""
		}
		// Early ownership cannot stand in for the post-restore check.
		held, owner, _, err := lockState(ctx, d.Cfg.Bucket, prefix, d.Cfg.Region)
		if err != nil || !held || owner != check.localOwner {
			check.result.state = imageLease
			return dbverify.FreshnessUnknown, false, ""
		}
	} else if !d.holdsLease(ctx, prefix) {
		return dbverify.FreshnessUnknown, false, ""
	}
	switch f, detail := localFreshness(rt.DBPath, counter, counterErr); f {
	case freshnessStale:
		return dbverify.FreshnessStale, true, detail
	case freshnessNoSource:
		// This box holds the lease and the database is not on disk: the
		// replica can never advance again. A failure, though staleness
		// itself was not measured.
		return dbverify.FreshnessUnknown, true, detail
	case freshnessNotBehind:
		if rt.DBPath == "" {
			return dbverify.FreshnessUnknown, false, "" // nothing was compared
		}
		return dbverify.FreshnessNotStale, false, ""
	default:
		return dbverify.FreshnessUnknown, false, ""
	}
}

// holdsLease reports whether this box provably holds the live lease on the
// replica at prefix (P-14): the lock read without error, held, and owned
// by this box's reference. A group box's sleeping host carries a release
// marker, which ParseOwner refuses: not held.
func (d Drill) holdsLease(ctx context.Context, prefix string) bool {
	held, owner, _, err := lockState(ctx, d.Cfg.Bucket, prefix, d.Cfg.Region)
	if err != nil || !held {
		return false
	}
	o, ok := hafresh.ParseOwner(owner)
	return ok && o.Ref == d.SelfRef
}

// drillSet is a run's hosts as this box records them: Drill to test, and
// NoAssignment verdicts for the group box's hosts no usable assignment
// gave it. Fleet is every host the box's record keeps, the two together;
// a host assigned to another box is in neither.
type drillSet struct {
	Drill        []HibernatingRoute
	NoAssignment map[string]dbverify.Verdict
	Fleet        []string
}

// selectHosts picks this run's hosts (P-9, P2-9). A fixed box drills every
// local sleeping host. A group box drills its non-HA hosts the same way:
// the assignment covers HA rows only, and a non-HA row is on this box
// alone. For its HA hosts it reads its assignment once, here, and keeps it
// for the whole run (F2-6); it drills the HA hosts assigned to its own
// reference. An HA host listed unknown, one in neither the assigned nor
// the unknown list, and every HA host when the assignment is missing,
// unreadable or older than assignmentMaxAge, is recorded no_assignment, so
// alerts still see it (F2-1). why says what made the assignment unusable,
// "" when it was usable or not needed.
func selectHosts(self boxself.Self, dataDir string, now time.Time, hosts []HibernatingRoute, hibPrefix string) (set drillSet, why string) {
	set.NoAssignment = map[string]dbverify.Verdict{}
	if !self.Group {
		set.Drill = slices.Clone(hosts)
		for _, h := range hosts {
			set.Fleet = append(set.Fleet, h.Host)
		}
		return set, ""
	}
	a, err := readDrillAssignment(dataDir)
	switch {
	case err != nil:
		why = fmt.Sprintf("no usable drill assignment at %s: %v", boxself.AssignmentPath(dataDir), err)
	case now.Sub(a.At) > assignmentMaxAge || a.At.Sub(now) > time.Minute:
		why = fmt.Sprintf("the drill assignment at %s was computed at %s, not within %s of now (%s)",
			boxself.AssignmentPath(dataDir), a.At.UTC().Format(time.RFC3339), assignmentMaxAge, now.UTC().Format(time.RFC3339))
	}
	unknown := map[string]bool{}
	for _, h := range a.Unknown {
		unknown[h] = true
	}
	for _, h := range hosts {
		ref, assigned := a.Hosts[h.Host]
		switch {
		case !h.HA:
			set.Drill = append(set.Drill, h)
		case why == "" && !unknown[h.Host] && assigned && ref == self.Ref:
			set.Drill = append(set.Drill, h)
		case why == "" && !unknown[h.Host] && assigned:
			continue // another box's: not in this box's record
		default:
			set.NoAssignment[h.Host] = dbverify.Verdict{Result: dbverify.ResultUnverified, Reason: dbverify.ReasonNoAssignment,
				Prefix: activator.HibernatePrefix(hibPrefix, h.Host), Detail: "no drill assignment names a box for this host"}
		}
		set.Fleet = append(set.Fleet, h.Host)
	}
	return set, why
}

// OldestFirst orders hosts by how long ago they were last verified or
// attempted (the later of VerifiedAt and AttemptedAt), most stale first,
// so a run that runs out of budget works through the fleet instead of
// drilling the same alphabetical prefix every night, and a host that was
// started and abandoned waits behind the others. A host left out for
// having no database is ordered by when (LeftOut.At), as if decided then,
// so it rotates rather than taking the head of every run. Hosts with no
// verdict and no LeftOut entry sort first — never verified is staler than
// any timestamp.
func OldestFirst(hosts []HibernatingRoute, prior *dbverify.Record) []HibernatingRoute {
	stamp := map[string]time.Time{}
	if prior != nil {
		for h, lo := range prior.LeftOut {
			stamp[h] = lo.At
		}
		for h, v := range prior.Hosts {
			stamp[h] = v.VerifiedAt
			if v.AttemptedAt.After(v.VerifiedAt) {
				stamp[h] = v.AttemptedAt
			}
		}
	}
	ordered := append([]HibernatingRoute(nil), hosts...)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, aok := stamp[ordered[i].Host]
		b, bok := stamp[ordered[j].Host]
		if aok != bok {
			return !aok // never-verified first
		}
		if a.Equal(b) {
			return ordered[i].Host < ordered[j].Host // stable, deterministic in tests
		}
		return a.Before(b)
	})
	return ordered
}

// hibernateFreshness asks whether this replica is still tracking its source.
//
// A route with no recorded DBPath yields unknown: there is nothing to compare
// against, so it is not current, and mistaking "we do not know where the
// source lives" for "the source is gone" would raise a false alarm on a
// healthy instance. HibernatingHosts only yields routes with a DBPath, so
// this is a guard rather than a path production takes.
func hibernateFreshness(dbPath string, restoredCounter uint32, counterErr error) (freshness, string) {
	if dbPath == "" {
		return freshnessUnknown, ""
	}
	return replicaFreshnessCounter(dbPath, restoredCounter, counterErr)
}
