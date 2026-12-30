// Package ops is the box-side operations surface — verbs a systemd timer (or
// an operator's shell on the box) runs to keep replication honest. Inspired by
// titogo internal/ops: every verb encodes knowledge that otherwise lives only
// in prose, and prose drifts silently where a command that runs drifts loudly.
package ops

import (
	"github.com/carlosframework/platform/internal/cliflag"
	"github.com/carlosframework/platform/internal/clireg"
	"github.com/carlosframework/platform/internal/systemd"

	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/carlosframework/platform/internal/activator"
	"github.com/carlosframework/platform/internal/boxself"
	"github.com/carlosframework/platform/internal/dbreads"
	"github.com/carlosframework/platform/internal/dbverify"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

const (
	defaultConfigPath = "/etc/litestream.yml"
	defaultDataDir    = "/data"
)

// Run dispatches `carlos ops <verb>` from Commands and Fallback, the
// words the command tree declares under `ops`.
func Run(args []string) {
	clireg.Dispatch(&clireg.Node{Children: Commands(), Fallback: Fallback}, args)
}

// Commands are `carlos ops`'s verbs, as command-tree nodes: box-side
// leaves, each handed its arguments unparsed.
func Commands() []*clireg.Node {
	leaf := func(name string, f func([]string)) *clireg.Node {
		return &clireg.Node{Name: name, Audience: clireg.BoxLocal, Run: clireg.RawArgs(f)}
	}
	return []*clireg.Node{
		leaf("litestream", runLitestream),
		leaf("restore-verify", runRestoreVerify),
		leaf("hibernate-verify", runHibernateVerify),
		haGenerationsCommand(),
		leaf("allow-start", runAllowStart),
		leaf("plain-probe", runPlainProbe),
		leaf("plain-verify", runPlainVerify),
	}
}

// Fallback is `carlos ops` with no verb, a help word, or a word that names
// no verb: usage on stderr, exit 2 except for help (exit 0).
func Fallback(args, consumed []string) {
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	switch verb {
	case "", "-h", "--help", "help":
		usage()
		if verb == "" {
			os.Exit(2)
		}
	default:
		fmt.Fprintf(os.Stderr, "ops: unknown verb %q\n\n", verb)
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `carlos ops — box-side operations verbs

  carlos ops litestream      (re)generate the fleet litestream config from the
                             registry + data dir; prints "changed"/"unchanged"
                             so the caller knows whether to restart replication
  carlos ops restore-verify  restore every configured replica from S3 and
                             integrity-check each (run by the daily timer)
  carlos ops hibernate-verify
                             the same drill for the replicas the config does
                             NOT name: hibernating instances, whose
                             replication the activator owns under its lease.
                             Publishes a per-host verdict to the deployment
                             bucket so the result is readable off-box.
  carlos ops ha-generations list|verify|point <host>
                             recover a region HA host whose wake was
                             refused (ha_generation_refused): list its
                             storage generations, verify one, or point the
                             host at one. point permanently gives up every
                             transaction after the one you name and writes
                             nothing without --yes.
  carlos ops allow-start <host>
                             for an instance that was not started because its
                             backup holds newer files that a restore would
                             leave out: show what those files say and who
                             holds the lock, with --copy whether a copy of the
                             backup is whole, and with --dir make the databases
                             to look at. It only reads.
  carlos ops plain-probe     check, from this box, that its data bucket takes
                             daily copies and refuses to change or delete
                             them. Saves the result in the bucket for
                             plain-verify to read.
  carlos ops plain-verify    check a data bucket's settings and its latest
                             probe, then approve it for daily copies for 35
                             days. Run it from an operator shell.

No verb for your task? Extend ops in a small PR — never a hand-run sequence
reconstructed from docs.
`)
}

// dataDir resolves the data directory: flag wins, then CARLOS_DATA_DIR, then
// the fleet default.
func dataDir(flagVal string) string {
	if flagVal != "" {
		return flagVal
	}
	if env := os.Getenv("CARLOS_DATA_DIR"); env != "" {
		return env
	}
	return defaultDataDir
}

// runLitestream — regenerate the fleet replication config. Idempotent: run it
// after every `carlos add`/`remove` (or on a timer; a no-op re-run is cheap
// and prints "unchanged"). Databases of hibernating routes are excluded — see
// FleetDBs for Eleven's two-replicators lesson.
func runLitestream(args []string) {
	fs := flag.NewFlagSet("ops litestream", flag.ExitOnError)
	regPath := fs.String("registry", "", "registry database (default <data>/registry.db)")
	data := fs.String("data", "", "data directory holding the fleet's *.db files (default $CARLOS_DATA_DIR or /data)")
	bucket := fs.String("bucket", "", "S3 bucket receiving the replicas (required)")
	prefix := fs.String("prefix", "", "key prefix inside the bucket for this fleet (required)")
	region := fs.String("region", "", "S3 region for the replica stanza")
	out := fs.String("out", defaultConfigPath, "config file to write")
	lsBin := fs.String("litestream-bin", "litestream", "litestream binary to check the snapshot policy against (pinned release "+litestreamVersion+")")
	allowShrink := fs.Bool("allow-shrink", false, "permit a config that replicates FEWER databases than the one it replaces")
	memDropIn := fs.String("memory-dropin", "", "systemd drop-in that sets the replicator's memory cap from the database count (default "+defaultMemoryDropIn+" when --out is "+defaultConfigPath+"; \"none\" leaves the unit's cap alone)")
	fs.Usage = cliflag.Usage(fs, "")
	_ = fs.Parse(args)

	if *bucket == "" || *prefix == "" {
		log.Fatal("litestream: --bucket and --prefix are required")
	}
	dir := dataDir(*data)
	rp := *regPath
	if rp == "" {
		rp = dir + "/registry.db"
	}
	reg, err := registry.Open(rp)
	if err != nil {
		log.Fatalf("litestream: open registry %s: %v", rp, err)
	}
	dbs, skipped, err := FleetDBsWithSkipped(reg, dir, LayoutJournalPresent(dir))
	if err != nil {
		log.Fatalf("litestream: %v", err)
	}
	if len(dbs) == 0 {
		log.Fatalf("litestream: no non-empty *.db files under %s — wrong box?", dir)
	}
	if len(skipped) > 0 {
		// Named, never silent: these are files under the data dir that no route
		// claims. Usually leftovers (a purge backup, a restore scratch); if one
		// is a database someone still wants, the fix is a route that says so.
		fmt.Fprintf(os.Stderr, "litestream: %d file(s) under %s are claimed by no route and will NOT be replicated:\n  %s\n",
			len(skipped), dir, strings.Join(skipped, "\n  "))
	}

	// Never quietly replicate less than the file being replaced — see
	// CoverageShortfall. This is what makes a cutover from a hand-maintained
	// config to a generated one safe to do unattended.
	if prior, err := os.ReadFile(*out); err == nil {
		if missing := CoverageShortfall(string(prior), dbs); len(missing) > 0 && !*allowShrink {
			log.Fatalf(`litestream: REFUSING to write %s — it would stop replicating %d database(s) that %s names today:
  %s
Nothing has been changed. Either make the registry describe them (a route with
--db, or a unit tenant's state directory), or pass --allow-shrink if they really
should no longer be replicated.`,
				*out, len(missing), *out, strings.Join(missing, "\n  "))
		} else if len(missing) > 0 {
			fmt.Fprintf(os.Stderr, "litestream: --allow-shrink: dropping %d database(s) from replication:\n  %s\n",
				len(missing), strings.Join(missing, "\n  "))
		}
	}

	cfg := LitestreamConfig(dbs, *bucket, *prefix, *region)
	wrote, err := writeIfChanged(*out, cfg)
	if err != nil {
		log.Fatalf("litestream: write %s: %v", *out, err)
	}
	fmt.Fprintf(os.Stderr, "litestream: %d databases -> s3://%s/%s/ (%s)\n", len(dbs), *bucket, *prefix, *out)

	// The cap follows the config now on disk (see litestream_memory.go).
	// A run writing somewhere other than the live config is a preview or a
	// test, and leaves systemd alone unless told where to write.
	dropIn := *memDropIn
	if dropIn == "" && *out == defaultConfigPath {
		dropIn = defaultMemoryDropIn
	}
	if dropIn != "" && dropIn != "none" {
		n, capped, err := writeMemoryDropIn(dropIn, func() (int, error) { return configDBCount(*out) }, systemdDaemonReload)
		if err != nil {
			// Loud, not fatal: the config above is written and correct, and
			// refusing the restart it needs would trade a cap that may be too
			// small for a database set that is certainly stale. Nothing is
			// left half-done: the next run finds the cap unwritten and tries
			// again.
			fmt.Fprintf(os.Stderr, "litestream: WARNING: could not apply the memory cap from %s: %v\n  The replicator keeps its current cap. The next run will try again.\n", dropIn, err)
		}
		if capped {
			fmt.Fprintf(os.Stderr, "litestream: memory cap %dM for %d databases (%s)\n", LitestreamMemoryMax(n)>>20, n, dropIn)
			wrote = true
		}
	}

	// The config now STATES a recovery window, so say plainly when the binary
	// on this box will ignore it. Loud, not fatal: a box on an old litestream
	// still wants its database SET kept current (that is what carries
	// console.db), and refusing here would withhold the fix that does work in
	// order to protest the one that does not.
	if v := LitestreamVersionOutput(*lsBin); !SnapshotPolicySupported(v) {
		fmt.Fprintf(os.Stderr, `litestream: WARNING — this box's litestream (%s) predates the snapshot
  policy (0.5+), so the "snapshot: retention: %s" this file now states is
  IGNORED and the real recovery window stays at litestream's 24h default.
  The database set below is still correct and still replicated. Upgrade the
  binary to %s to make the stated window real.
`, strings.TrimSpace(firstLine(v)), SnapshotRetention, litestreamVersion)
	}
	// The one contract line on stdout: the calling unit restarts the
	// replicator on "changed" and leaves it alone on "unchanged".
	if wrote {
		fmt.Println("changed")
	} else {
		fmt.Println("unchanged")
	}
}

// daemonReloadTimeout bounds the reload. It runs while the drop-in's
// directory is locked, so a systemd that never answers must fail this run
// (the marker makes the next one try again), not hold every later run out.
const daemonReloadTimeout = time.Minute

// systemdDaemonReload has systemd re-read its unit files, which is what makes
// a drop-in this verb just wrote the unit's definition at its next start.
func systemdDaemonReload() error {
	ctx, cancel := context.WithTimeout(context.Background(), daemonReloadTimeout)
	defer cancel()
	out, err := systemd.Command(systemd.Systemctl, "daemon-reload").CombinedOutput(ctx)
	if err != nil {
		return fmt.Errorf("systemctl daemon-reload: %v: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// runRestoreVerify — restore every database in the generated config from S3
// into a temp dir and prove each opens clean. Exits non-zero on any failure so
// the oneshot unit lands in 'failed' where the fleet sweeps see it.
func runRestoreVerify(args []string) {
	fs := flag.NewFlagSet("ops restore-verify", flag.ExitOnError)
	cfgPath := fs.String("config", defaultConfigPath, "generated litestream config to read the database set from")
	lsBin := fs.String("litestream-bin", "litestream", "litestream binary (pinned release "+litestreamVersion+")")
	fs.Usage = cliflag.Usage(fs, "")
	_ = fs.Parse(args)

	tmp, err := os.MkdirTemp("", "carlos-restore")
	if err != nil {
		log.Fatalf("restore-verify: %v", err)
	}
	defer os.RemoveAll(tmp)

	if err := RestoreVerify(*lsBin, *cfgPath, tmp); err != nil {
		os.RemoveAll(tmp) // log.Fatal skips the defer
		log.Fatal(err)
	}
}

// firstLine is the version banner's first line, or a stand-in when the binary
// answered nothing at all.
func firstLine(s string) string {
	if s = strings.TrimSpace(s); s == "" {
		return "version unknown — binary missing or unreadable"
	}
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// The nightly drill's defaults. The budget is the run's deadline: a box
// whose fleet takes longer works through it over several nights, oldest
// first, rather than restoring into the working day. There is no count cap
// by default; the budget bounds the run.
const (
	defaultHibernateBudget  = 45 * time.Minute
	defaultHibernateMax     = 0
	defaultHibernatePublish = 10 * time.Minute
	// selfMaxAge is how old the agent's self record may be: it rewrites it
	// every few minutes, so an older one names a box whose agent stopped.
	selfMaxAge = 15 * time.Minute
	// publishTimeout bounds each publish, on a context of its own: the
	// run's may already have ended (P-10).
	publishTimeout = 30 * time.Second
	// selfWait is how long a run waits for a fresh self record before it
	// gives up, asking every selfPoll: the unit starts after carlos-edge
	// (the agent), but the agent writes self.json only once it knows the
	// box's reference, so a boot catch-up run can start first (Fable P3-6).
	selfWait = 5 * time.Minute
	selfPoll = 15 * time.Second
	// staleScratchAge is how old a carlos-hibernate-verify* scratch
	// directory must be before a run removes it as a killed run's: longer
	// than any run the unit starts (the 45-minute budget, then the final
	// publish), so a run never removes another's that is still going.
	staleScratchAge = 2 * time.Hour
	// scratchPrefix names each run's scratch directory under TmpDir.
	scratchPrefix = "carlos-hibernate-verify"
)

// hibernateVerifyOpts are the verb's flags.
type hibernateVerifyOpts struct {
	regPath, data string
	max           int
	budget        time.Duration
	publishEvery  time.Duration
}

func parseHibernateVerifyFlags(args []string) (hibernateVerifyOpts, error) {
	return parseHibernateVerifyFlagsTo(os.Stderr, args)
}

// parseHibernateVerifyFlagsTo parses the flags, writing usage and errors to
// w. -publish-every is for tests and drills of the drill, so the usage text
// leaves it out.
func parseHibernateVerifyFlagsTo(w io.Writer, args []string) (hibernateVerifyOpts, error) {
	var o hibernateVerifyOpts
	fs := flag.NewFlagSet("ops hibernate-verify", flag.ContinueOnError)
	fs.SetOutput(w)
	fs.StringVar(&o.regPath, "registry", "", "registry database (default <data>/registry.db)")
	fs.StringVar(&o.data, "data", "", "data directory (default $CARLOS_DATA_DIR or "+defaultDataDir+")")
	fs.DurationVar(&o.budget, "budget", defaultHibernateBudget, "how long one run may take; hosts it does not reach keep their previous verdict")
	fs.IntVar(&o.max, "max", defaultHibernateMax, "most replicas to restore in one run (0 = no cap)")
	visible := flag.NewFlagSet(fs.Name(), flag.ContinueOnError)
	visible.SetOutput(w)
	fs.VisitAll(func(f *flag.Flag) { visible.Var(f.Value, f.Name, f.Usage) })
	fs.DurationVar(&o.publishEvery, "publish-every", defaultHibernatePublish, "how often a run publishes what it has finished")
	fs.Usage = cliflag.Usage(visible, "")
	if err := fs.Parse(args); err != nil {
		return hibernateVerifyOpts{}, err
	}
	return o, nil
}

// runHibernateVerify — restore-drill the hibernating instances' replicas, the
// set /etc/litestream.yml deliberately omits, and publish the verdicts to
// this box's own record, control/verify/<ref>.json.
//
// Exit status carries corruption, and a run that could not start: a damaged
// replica fails the run (the oneshot unit lands in 'failed' where fleet
// sweeps see it), while replicas the pass could not decide are recorded as
// unverified and do NOT fail it. Conflating the two would either cry wolf on
// every S3 blip or — worse — train an operator to ignore a red run.
func runHibernateVerify(args []string) {
	opts, err := parseHibernateVerifyFlags(args)
	if errors.Is(err, flag.ErrHelp) {
		return
	}
	if err != nil {
		os.Exit(2)
	}
	cfg, err := activator.ConfigFromEnv()
	if err != nil {
		log.Fatalf("hibernate-verify: %v", err)
	}
	if cfg == nil {
		// Hibernation disabled on this box: there is no such replica set, so
		// there is nothing to drill and nothing is wrong.
		fmt.Println("hibernate-verify: CARLOS_HIBERNATE_BUCKET unset — no hibernating replicas on this box")
		return
	}
	// A stop (systemd's SIGTERM) abandons the host in progress and still
	// publishes what the run finished.
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	dir := dataDir(opts.data)
	rp := opts.regPath
	if rp == "" {
		rp = dir + "/registry.db"
	}
	r := hibernateRun{
		Root:         os.Geteuid() == 0,
		Cfg:          cfg,
		OpenStore:    openDeployStore,
		Fleet:        fleetBox(os.Getenv),
		Region:       strings.TrimSpace(os.Getenv("CARLOS_REGION")),
		DataDir:      dir,
		RegPath:      rp,
		TmpDir:       os.TempDir(), // the unit points TMPDIR at disk
		Now:          time.Now,
		Budget:       opts.budget,
		Max:          opts.max,
		PublishEvery: opts.publishEvery,
		SelfWait:     selfWait,
		Sleep:        sleepCtx,
		Logf:         log.Printf,
	}
	if code := r.run(ctx); code != 0 {
		stop()
		os.Exit(code)
	}
}

// readBoxSelf and readDrillAssignment are the drill's two monitor-file
// readers (boxself.ReadFresh, boxself.ReadAssignment); a test counts their
// calls.
var (
	readBoxSelf         = boxself.ReadFresh
	readDrillAssignment = boxself.ReadAssignment
)

// hibernateRun is one run of the verb with everything it reads from the
// box named, so a test can run it whole.
type hibernateRun struct {
	// Root is a run as effective uid 0, which run refuses first of all.
	Root      bool
	Cfg       *activator.Config
	OpenStore func(context.Context) (release.Store, error)
	// Fleet is the fleet this box is on (CARLOS_FLEET), "" on a platform
	// box. A fleet box with no deployment store of its own does not run.
	Fleet        string
	Region       string // CARLOS_REGION: the region an instance's record must name; "" on a home-region box
	DataDir      string
	RegPath      string
	TmpDir       string
	Now          func() time.Time
	Budget       time.Duration
	Max          int
	PublishEvery time.Duration
	// SelfWait is how long to wait for a fresh self record, asking every
	// selfPoll through Sleep (false: stopped while waiting).
	SelfWait time.Duration
	Sleep    func(ctx context.Context, d time.Duration) bool
	Logf     func(format string, args ...any)
}

// sleepCtx waits d, or until ctx ends (false).
func sleepCtx(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// run is the verb's body; it returns the exit code.
//
// It refuses to run (non-zero, nothing published) without a fresh self
// record from the agent: the record's key is this box's reference, and a
// run that guessed one (the hostname) would publish under a name no reader
// looks for, or another box's.
func (r hibernateRun) run(ctx context.Context) int {
	// Root is refused before any monitor file is read or the deployment
	// store is touched (census ruling ls284, #280): self.json, which names
	// the record this run would replace, is written by the agent as the
	// carlos user, so root would be taking its authority from a file an
	// agent-user process controls. The unit runs as carlos.
	if r.Root {
		r.Logf("hibernate-verify: NOT RUN: refusing to run as root; the drill trusts records the carlos user writes, so run it as carlos (carlos-hibernate-verify.service does)")
		return 1
	}
	if r.Cfg == nil {
		fmt.Println("hibernate-verify: CARLOS_HIBERNATE_BUCKET unset — no hibernating replicas on this box")
		return 0
	}
	// A killed run's restored databases are reclaimed whatever this run
	// goes on to do: before the self record, the store and both
	// empty-fleet returns, so a box whose last host has left still clears
	// them (re-review item 9).
	r.clearCrashedScratch()
	self, err := readBoxSelf(r.DataDir, r.Now(), selfMaxAge)
	for waited := time.Duration(0); err != nil && waited < r.SelfWait; waited += selfPoll {
		if waited == 0 {
			r.Logf("hibernate-verify: no fresh self record at %s yet (%v); waiting up to %s for the agent to write one", boxself.SelfPath(r.DataDir), err, r.SelfWait)
		}
		if !r.Sleep(ctx, selfPoll) {
			break
		}
		self, err = readBoxSelf(r.DataDir, r.Now(), selfMaxAge)
	}
	if err != nil {
		r.Logf("hibernate-verify: NOT RUN: no fresh self record at %s (%v); publishing nothing rather than under a name that may not be this box's", boxself.SelfPath(r.DataDir), err)
		return 1
	}
	// A fleet box's region is its placement (fleet/<name>), which its
	// records name too. A home-region box has no CARLOS_REGION, and its
	// instances' records carry region "": an empty region is the home
	// region, which the bracket matches exactly (R3). Anything else that
	// is not a region still refuses.
	if _, fleet := registry.FleetPlacement(r.Region); r.Region != "" && !dbreads.ValidRegion(r.Region) && !fleet {
		r.Logf("hibernate-verify: NOT RUN: CARLOS_REGION %q is not a region, so no verdict could be bound to an instance", r.Region)
		return 1
	}
	store, err := r.OpenStore(ctx)
	if errors.Is(err, errNoDeployStore) && r.Fleet != "" {
		// A fleet box reaches its deployment through the console door, not
		// a bucket of its own (openDeployStore), so the records the bracket
		// binds each verdict to are out of its reach. Not a failure of the
		// box: a unit failing every night on every fleet box is noise.
		fmt.Println("hibernate-verify: fleet box: instance records are not reachable from here, so the drill does not run on fleet boxes yet")
		return 0
	}
	if err != nil {
		r.Logf("hibernate-verify: NOT RUN: the deployment bucket, which holds the instances' records and this box's verdicts: %v", err)
		return 1
	}
	reg, err := registry.Open(r.RegPath)
	if err != nil {
		r.Logf("hibernate-verify: NOT RUN: open registry %s: %v", r.RegPath, err)
		return 1
	}
	hosts, err := HibernatingHosts(reg)
	reg.Close()
	if err != nil {
		r.Logf("hibernate-verify: NOT RUN: %v", err)
		return 1
	}

	// The record loaded at the start is every publish's prior in this run,
	// never the run's own last publish, so a streak moves once per run
	// (P2-16). It also orders the run, stalest first.
	ref := self.Ref
	prior, err := dbverify.Load(ctx, store, ref)
	if err != nil {
		// An unreadable history is not an absent one: publishing over it
		// would reset every streak and erase the evidence that a host once
		// had data, which the leave-out rule relies on (a host with no
		// database is left out only when its history shows none). So the
		// run publishes nothing and fails; the record stands until a run
		// can read it, and a record that stays unreadable surfaces as
		// verify_coverage.
		r.Logf("hibernate-verify: NOT RUN: reading %s: %v; nothing is published, so the record stands until it can be read", dbverify.KeyFor(ref), err)
		return 1
	}

	set, why := selectHosts(self, r.DataDir, r.Now(), hosts, r.Cfg.Prefix)
	if why != "" {
		r.Logf("hibernate-verify: %s; this box drills none of its %d HA hosts and records each as no_assignment", why, len(set.NoAssignment))
	}
	pub := newVerifyPublisher(ctx, store, ref, prior, set.Fleet, set.NoAssignment, r.DataDir, r.Now, r.Logf)

	if len(set.Fleet) == 0 {
		// Nothing for this box to vouch for (P-13). A record left from
		// earlier runs would keep vouching, or alarming, for hosts long
		// gone, so an existing one is replaced by an empty one; with none,
		// there is nothing to say.
		if prior == nil {
			fmt.Println("hibernate-verify: no hibernating instances for this box to drill")
			return 0
		}
		pub.publish(RunResults{})
		fmt.Println("hibernate-verify: no hibernating instances for this box to drill; its record is cleared")
		return 0
	}

	tmp, err := os.MkdirTemp(r.TmpDir, scratchPrefix)
	if err != nil {
		r.Logf("hibernate-verify: NOT RUN: scratch: %v", err)
		return 1
	}
	defer os.RemoveAll(tmp)

	d := Drill{Cfg: r.Cfg, Store: store, Region: r.Region, SelfRef: ref, TmpDir: tmp,
		Budget: r.Budget, Max: r.Max, PublishEvery: r.PublishEvery, Prior: prior}
	if !self.Group && r.Fleet == "" {
		if _, fleet := registry.FleetPlacement(r.Region); !fleet {
			d.fixedDir = r.DataDir
		}
	}
	results := VerifyHibernating(ctx, d, OldestFirst(set.Drill, prior), r.Now, pub.publish)
	rec := pub.last
	matched, differed, notBehind, unknown := 0, 0, 0, 0
	skipped := map[string]int{}
	for _, v := range results.Verdicts {
		switch {
		case v.ImageCheck == imageMatches:
			matched++
		case v.ImageCheck == imageDiffers:
			differed++
		case v.OK() && v.Freshness == dbverify.FreshnessNotStale:
			notBehind++
		case v.OK():
			unknown++
		}
		if why := imageSkipReason(v.ImageCheck); why != "" {
			skipped[why]++
		}
	}
	left := len(results.LeftOut)
	fmt.Printf("hibernate-verify: %d matched, %d differed, %d not behind by counter, %d restored with unknown freshness (%d visited, %d in the record%s)\n",
		matched, differed, notBehind, unknown, len(results.Verdicts)+left, len(rec.Hosts), leftOutNote(left))
	for _, why := range slices.Sorted(maps.Keys(skipped)) {
		fmt.Printf("hibernate-verify: image comparison unknown for %d (%s)\n", skipped[why], why)
	}
	if n := rec.Failures(); n > 0 {
		r.Logf("hibernate-verify: %d replicas failed the restore or freshness check", n)
		return 1
	}
	return 0
}

// clearCrashedScratch removes what a killed run left in the drill's own
// scratch root (TmpDir, the unit's %C/carlos-verify): each directory whose
// name starts with scratchPrefix and that is older than staleScratchAge,
// which holds restored tenant databases a deferred removal never reached
// (SIGKILL, an OOM kill, a power cut). Only TmpDir's own entries are
// considered, no pattern is expanded, a symlink or anything that is not a
// directory is left alone, and a failure is logged and does not stop the
// run (Fable P2-4).
func (r hibernateRun) clearCrashedScratch() {
	ents, err := os.ReadDir(r.TmpDir)
	if err != nil {
		r.Logf("hibernate-verify: clearing crashed runs' scratch in %s: %v", r.TmpDir, err)
		return
	}
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), scratchPrefix) || e.Type()&fs.ModeType != fs.ModeDir {
			continue
		}
		info, err := e.Info()
		if err != nil || r.Now().Sub(info.ModTime()) <= staleScratchAge {
			continue
		}
		p := filepath.Join(r.TmpDir, e.Name())
		if err := os.RemoveAll(p); err != nil {
			r.Logf("hibernate-verify: clearing a crashed run's scratch %s: %v", p, err)
			continue
		}
		r.Logf("hibernate-verify: removed a crashed run's scratch %s (last changed %s)", p, info.ModTime().UTC().Format(time.RFC3339))
	}
}

// verifyPublisher publishes a run's results: each call merges everything
// the run has finished so far, plus the hosts with no assignment, into the
// record loaded at the run's start, publishes it to this box's key and
// writes the local alert copy.
//
// Streaks come from the run-start record, but what is published respects
// what a landing move removed meanwhile (Astra P2-4): known is the hosts
// of the last record this run saw in the bucket (the run-start one, then
// each it published), and a host in known that the bucket's record has
// lost was removed by the landing. It is dropped from this publish and
// every later one in the run, in the bucket and in the local copy.
type verifyPublisher struct {
	ctx     context.Context
	store   release.Store
	ref     string
	prior   *dbverify.Record
	fleet   []string
	extra   map[string]dbverify.Verdict
	dataDir string
	now     func() time.Time
	logf    func(string, ...any)
	last    *dbverify.Record
	known   map[string]bool
	dropped map[string]bool
}

func newVerifyPublisher(ctx context.Context, store release.Store, ref string, prior *dbverify.Record, fleet []string,
	extra map[string]dbverify.Verdict, dataDir string, now func() time.Time, logf func(string, ...any)) *verifyPublisher {
	p := &verifyPublisher{ctx: ctx, store: store, ref: ref, prior: prior, fleet: fleet, extra: extra,
		dataDir: dataDir, now: now, logf: logf, known: map[string]bool{}, dropped: map[string]bool{}}
	if prior != nil {
		for h := range prior.Hosts {
			p.known[h] = true
		}
		for h := range prior.LeftOut {
			p.known[h] = true
		}
	}
	return p
}

// publish is best-effort and LOUD when it fails: the drill's value is that
// someone can read the result without a session on this box. Its context
// is its own, 30 seconds, and survives the run's: a run out of time, or
// stopped, still publishes what it finished. The local copy is written
// whether or not the publish succeeded, so the box's own alerts see it.
// It reports whether the bucket took the record. PublishOver fits the
// published body to the console reader's limit (dbverify.MarshalFitted, after
// any removal), and writeLocalVerify the local copy to its own.
//
// A host the run left out (no database to back up) goes to the record's
// LeftOut (dbverify.MergeLeftOut), so neither its verdict from the
// run-start record nor a not_reached is carried for it.
func (p *verifyPublisher) publish(results RunResults) bool {
	all := make(map[string]dbverify.Verdict, len(results.Verdicts)+len(p.extra))
	for h, v := range p.extra {
		all[h] = v
	}
	for h, v := range results.Verdicts {
		all[h] = v
	}
	rec := dbverify.MergeLeftOut(p.prior, p.ref, p.now(), p.fleet, all, results.LeftOut)
	for h := range p.dropped {
		delete(rec.Hosts, h)
		delete(rec.LeftOut, h)
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(p.ctx), publishTimeout)
	defer cancel()
	gone, err := dbverify.PublishOver(ctx, p.store, rec, p.known)
	for _, h := range gone {
		p.dropped[h] = true
		fmt.Printf("hibernate-verify: %s left this box's record while the run went on (a move landed); not publishing it again\n", h)
	}
	p.last = rec
	ok := err == nil
	if ok {
		p.known = map[string]bool{}
		for h := range rec.Hosts {
			p.known[h] = true
		}
		for h := range rec.LeftOut {
			p.known[h] = true
		}
		fmt.Printf("hibernate-verify: published %s (%d hosts, %d unverified%s)\n", dbverify.KeyFor(p.ref), len(rec.Hosts), rec.Unverified(), leftOutNote(len(results.LeftOut)))
	} else {
		p.logf("hibernate-verify: NOT PUBLISHED: %v; the verdicts exist only in this log and %s", err, localVerifyPath(p.dataDir))
	}
	if err := writeLocalVerify(p.dataDir, rec); err != nil {
		p.logf("hibernate-verify: local copy %s: %v", localVerifyPath(p.dataDir), err)
	}
	return ok
}

// leftOutNote is the run log's count of the hosts left out for having no
// database, "" when there are none.
func leftOutNote(n int) string {
	if n == 0 {
		return ""
	}
	return fmt.Sprintf(", %d left out (no database)", n)
}

// localVerifyPath is the local alert copy, beside the agent's self record:
// <data>/monitor/verify.json.
func localVerifyPath(dataDir string) string {
	return dbverify.LocalPath(dataDir)
}

// writeLocalVerify writes rec to the local alert copy whole through
// boxself.WriteFile (no symlink followed, a random staging name, synced,
// mode 0644, renamed into place, never over anything but a regular file),
// so the agent reads one version or the other and never half of one. A
// record over dbverify.LocalMax is written without its plain outcomes
// when that fits (dbverify.MarshalFitted), so the alert fields of every host
// still reach the agent; one over it even so is refused.
func writeLocalVerify(dataDir string, rec *dbverify.Record) error {
	body, err := dbverify.MarshalFitted(rec, dbverify.LocalMax)
	if err != nil {
		return err
	}
	return boxself.WriteFile(localVerifyPath(dataDir), body, dbverify.LocalMax)
}

// errNoDeployStore is openDeployStore's answer when neither variable is set.
var errNoDeployStore = errors.New("neither CARLOS_DEPLOYMENT_BUCKET nor CARLOS_DEPLOYMENT_DIR is set")

// fleetBox is the fleet this box is on (CARLOS_FLEET), "" on a platform box.
// The agent's own test is the variable being set (internal/host,
// shouldSkipPublisherElection); a value of only spaces is not a fleet here,
// so it fails as a platform box would rather than going quiet.
func fleetBox(getenv func(string) string) string {
	return strings.TrimSpace(getenv("CARLOS_FLEET"))
}

// openDeployStore resolves the deployment bucket the same way the agent's
// bucket/dir env vars do. A fleet box that reaches its deployment through the
// console door instead (openDeployStoreEnv's third case in internal/host) is
// NOT covered here: it gets errNoDeployStore, and the run says so in one
// line and stops without failing (hibernateRun.Fleet).
func openDeployStore(ctx context.Context) (release.Store, error) {
	if b := os.Getenv("CARLOS_DEPLOYMENT_BUCKET"); b != "" {
		return release.NewDeploymentS3Store(ctx, b)
	}
	if d := os.Getenv("CARLOS_DEPLOYMENT_DIR"); d != "" {
		ds := release.NewDirStore(d)
		ds.EnableChangeIndex()
		return ds, nil
	}
	return nil, errNoDeployStore
}
