//go:build linux

package host

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"fmt"
	"io"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/appconfig/appconfigtest"
	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/hostwrite"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The startup measurement (fleet first reconcile, Task 2): a fleet box's
// startup store reads over a slow fake store door, step by step, without a
// dev box. Not a witness: it asserts nothing about timing. It prints, per
// step, the ops by kind, the wall time, the summed op time and the peak
// number of ops in flight, then every key each step read, grouped.
//
// Skipped unless CARLOS_MEASURE_STARTUP=1. Knobs:
//
//	CARLOS_MEASURE_STARTUP_LATENCY  each op's latency (default 60ms)
//	CARLOS_MEASURE_STARTUP_SIZES    instances on the box, comma-separated (default 5,20)
//	CARLOS_MEASURE_STARTUP_OUT      a file the tables are also written to
//
// The world is the two-box harness's (newFleetWorld): fleet pi, boxes pi-1
// and pi-2, app shop placed on it, with a signed app policy. For n
// instances on pi-1, 2(n-1) are created through the console's door (they
// alternate boxes), pi-1 runs one reconcile (its previous life), then one
// more is created while it is "stopped" (it lands on pi-1, the witness
// method). The box then starts: the seeds, then the first tick's reads and
// the first full pass, one after another, through the production helpers,
// every store op over the door. That is the order before Task 4 (the
// pre-change sequential baseline): fastConvergeLoop now arms through
// fastBoot, which runs the seeds beside the first tick. Read these numbers
// as the cost of each step, not as the new startup path.
//
// Not measured here: the activator startup (systemd sweep and Recover),
// the runDuties steps, the runs boot pass and the schedule converge (each
// opens its own store), the moves holds with the Phase 1 switch on (off is
// the fleet default, and the step is then a no-op), and the first tick's
// sleep.
func TestStartupMeasure(t *testing.T) {
	if os.Getenv("CARLOS_MEASURE_STARTUP") != "1" {
		t.Skip("a measurement, not a test: set CARLOS_MEASURE_STARTUP=1 to run it")
	}
	lat := 60 * time.Millisecond
	if v := os.Getenv("CARLOS_MEASURE_STARTUP_LATENCY"); v != "" {
		d, err := time.ParseDuration(v)
		if err != nil {
			t.Fatalf("CARLOS_MEASURE_STARTUP_LATENCY=%q: %v", v, err)
		}
		lat = d
	}
	sizes := []int{5, 20}
	if v := os.Getenv("CARLOS_MEASURE_STARTUP_SIZES"); v != "" {
		sizes = nil
		for _, f := range strings.Split(v, ",") {
			n, err := strconv.Atoi(strings.TrimSpace(f))
			if err != nil || n < 1 {
				t.Fatalf("CARLOS_MEASURE_STARTUP_SIZES=%q: want whole numbers of 1 or more", v)
			}
			sizes = append(sizes, n)
		}
	}
	var out strings.Builder
	for _, n := range sizes {
		t.Run(fmt.Sprintf("instances=%d", n), func(t *testing.T) {
			out.WriteString(measureStartup(t, n, lat))
		})
	}
	t.Log("\n" + out.String())
	if path := os.Getenv("CARLOS_MEASURE_STARTUP_OUT"); path != "" {
		if err := os.WriteFile(path, []byte(out.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// slowDoor is the fleet store door's shape (Store, Opener, ETagLister) over
// a fast store: every op waits lat first, then is noted with its key and
// how many ops were in flight when it began.
type slowDoor struct {
	inner    release.Store // a DirStore: Opener and ETagLister both
	acct     string        // the box's account: apps/ is scoped to it, as the door scopes it
	lat      time.Duration
	inflight atomic.Int32

	mu  sync.Mutex
	ops []doorOp
}

type doorOp struct {
	op       storeOp
	key      string
	inflight int32 // ops in flight when this one began, itself included
}

func (d *slowDoor) begin(op storeOp, key string) func() {
	n := d.inflight.Add(1)
	time.Sleep(d.lat)
	d.mu.Lock()
	d.ops = append(d.ops, doorOp{op: op, key: key, inflight: n})
	d.mu.Unlock()
	return func() { d.inflight.Add(-1) }
}

func (d *slowDoor) mark() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.ops)
}

func (d *slowDoor) between(from, to int) []doorOp {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]doorOp(nil), d.ops[from:to]...)
}

func (d *slowDoor) Get(ctx context.Context, key string) ([]byte, string, error) {
	defer d.begin(opGet, key)()
	return d.inner.Get(ctx, key)
}

func (d *slowDoor) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	defer d.begin(opPut, key)()
	return d.inner.Put(ctx, key, body, ifMatch)
}

func (d *slowDoor) List(ctx context.Context, prefix string) ([]string, error) {
	defer d.begin(opList, prefix)()
	return d.inner.List(ctx, d.scoped(prefix))
}

func (d *slowDoor) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	defer d.begin(opDirs, prefix)()
	return d.inner.ListDirs(ctx, d.scoped(prefix))
}

// scoped maps apps/ to the box's own account, as the door does
// (storedoor.go, aclListScope).
func (d *slowDoor) scoped(prefix string) string {
	if prefix == "apps/" && d.acct != "" {
		return "apps/" + d.acct + "/"
	}
	return prefix
}

// AccountScopedListDirs: the door's shape (#1682).
func (d *slowDoor) AccountScopedListDirs() bool { return d.acct != "" }

// StoreMarksEdgeRules: the door's shape (#1689), a current door's answer.
func (d *slowDoor) StoreMarksEdgeRules() bool { return true }

func (d *slowDoor) Delete(ctx context.Context, key string) error {
	defer d.begin(opDelete, key)()
	return d.inner.Delete(ctx, key)
}

func (d *slowDoor) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	defer d.begin(opGet, key)()
	return d.inner.(release.Opener).Open(ctx, key)
}

func (d *slowDoor) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	defer d.begin(opList, prefix)()
	return d.inner.(release.ETagLister).ListETags(ctx, prefix)
}

// measuredLine is one startup timing line and the door ops made since the
// line before it.
type measuredLine struct {
	text string
	ops  []doorOp
}

// measureStartup builds the world for n instances on pi-1, runs the box's
// startup reads over a door of latency lat, and returns the report's
// markdown for this size.
func measureStartup(t *testing.T, n int, lat time.Duration) string {
	ctx := context.Background()
	t.Setenv("CARLOS_DATA_DIR", t.TempDir()) // the plans pass writes its plan-copies file there
	w := newFleetWorld(t, fleetOpts{})
	b := w.pi1

	// The release key: the box verifies app policies with it.
	relPub, relPriv, err := ed25519.GenerateKey(nil)
	if err != nil {
		t.Fatal(err)
	}
	cfgKey, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	env := map[string]string{
		"CARLOS_RELEASE_PUBKEY": base64.StdEncoding.EncodeToString(relPub),
		"CARLOS_SECRETS_KEY":    cfgKey,
	}
	getenv := func(k string) string {
		if v, ok := env[k]; ok {
			return v
		}
		return b.getenv(k)
	}
	if err := apppolicy.PutIfMatch(ctx, w.store, relPriv, apppolicy.Policy{V: 1, Account: w.acct, App: "shop", Revision: 1,
		SignedAt: time.Now().UTC()}, ""); err != nil {
		t.Fatal(err)
	}

	// n-1 instances on each box, pi-1's previous life, then one more.
	host := func(i int) string { return fmt.Sprintf("m%02d.example.com", i) }
	for i := 0; i < 2*(n-1); i++ {
		w.create(host(i))
	}
	b.mustReconcile()
	last := host(2 * (n - 1))
	w.create(last)
	if rec := w.record(last); rec.FleetBox != b.label {
		t.Fatalf("fixture: %s landed on %q, want %s", last, rec.FleetBox, b.label)
	}

	// The box starts. Every read from here on is over the door.
	judge := newBoxJudge(getenv)
	if judge == nil {
		t.Fatal("fixture: no lifetime judge, as a claims-off fleet box has")
	}
	armMeasuredBox(t, b, getenv, judge)
	ctx = provision.WithLifetimes(ctx, judge)
	door := &slowDoor{inner: w.store, acct: w.acct, lat: lat}
	if storeExts(door) != doorShape {
		t.Fatal("fixture: the fake door is not the fleet door's shape")
	}
	store, counter := countStore(door)

	var mu sync.Mutex
	var lines []measuredLine
	from := 0
	slog := &startupLog{start: time.Now(), now: time.Now, logf: func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		to := door.mark()
		lines = append(lines, measuredLine{text: fmt.Sprintf(format, args...), ops: door.between(from, to)})
		from = to
	}}
	pub, err := release.ParsePublicKey(getenv("CARLOS_RELEASE_PUBKEY"), "CARLOS_RELEASE_PUBKEY")
	if err != nil {
		t.Fatal(err)
	}
	priv, err := appconfig.ParsePrivateKey(getenv("CARLOS_SECRETS_KEY"), "CARLOS_SECRETS_KEY")
	if err != nil {
		t.Fatal(err)
	}
	optDir := t.TempDir()

	// The seeds in the pre-change sequential order (before Task 4's
	// fastBoot; the runs boot pass and the schedule converge open their own
	// stores: left out).
	arming := slog.steps("arming: ", counter)
	mem := newRestartMemory()
	mem.pub = pub
	restartSeed(ctx, b.reg, store, b.dd, mem)
	arming.done("restart seed")
	gain, _ := armRestartLegs(b.reg, store, b.dd, mem, nil, nil)
	arming.done("restart legs")
	sidecarWakeSeed(ctx, b.reg, store, newSidecarWakeMemory(false))
	arming.done("sidecar wake seed")
	refreshMovesHolds(ctx, store)
	arming.done("moves holds")
	refreshOfflineView(ctx, store, armedOfflineView(), nil)
	arming.done("offline view")
	if leg := newSystemLeg(store, pub, getenv, b.dd, optDir); leg != nil {
		leg.readers = cachedGroupReaders
		leg.observe(ctx)
	}
	arming.done("system pointer")
	arming.total("total")

	// The first tick's reads, then the first full pass, which counts
	// through its own wrapper and logs its own stages.
	tick := slog.steps("first tick: ", counter)
	gain(ctx, time.Now())
	tick.done("restart gain")
	if _, _, err := release.ReadSerial(ctx, store); err != nil {
		t.Logf("serial read: %v", err)
	}
	tick.done("serial read")
	legs := &passLegs{store: door, reg: b.reg, pub: pub, optDir: optDir, keys: appconfigtest.Keys(t, priv, nil), dd: b.dd, startup: slog,
		cfg: func() provision.ReconcileConfig {
			c := BoxProvisionConfig(b.reg, getenv, judge, nil)
			c.Lifetimes = &provision.LifetimeIndex{}
			c.Layout = flatLayout
			return c
		}}
	legs.full(ctx)
	tick.done("full pass")
	tick.total("total")
	if rt := b.row(last); rt == nil {
		t.Fatalf("the first pass did not mint %s", last)
	}

	mu.Lock()
	defer mu.Unlock()
	return startupReport(n, lat, lines, func(key string) string {
		key = strings.ReplaceAll(key, w.acct, "<acct>")
		for i := 0; i <= 2*(n-1); i++ {
			key = strings.ReplaceAll(key, host(i), "<host>")
		}
		return key
	})
}

// startupReport is one size's markdown: the step table, then each step's
// reads grouped by key shape.
func startupReport(n int, lat time.Duration, lines []measuredLine, shape func(string) string) string {
	// Reconcile's own stage lines come from its trace hook, when it has
	// one; without them the reconcile line carries its reads itself.
	staged := slices.ContainsFunc(lines, func(l measuredLine) bool {
		return strings.HasPrefix(l.text, "agent: startup: first pass: reconcile: ")
	})
	aggregate := func(name string) bool {
		return strings.HasSuffix(name, "total") || name == "first tick: full pass" || (staged && name == "first pass: reconcile")
	}
	var b strings.Builder
	fmt.Fprintf(&b, "### %d instances on the box, %s per op (pre-change sequential order, not fastBoot's)\n\n", n, lat)
	b.WriteString("| step | wall | store ops (count/summed time) | ops x latency | peak in flight | began alone |\n")
	b.WriteString("|---|---|---|---|---|---|\n")
	for _, l := range lines {
		m := startupLineRE.FindStringSubmatch(l.text)
		if m == nil {
			continue
		}
		name, took, ops := m[1], m[2], m[3]
		total := 0
		for _, part := range strings.Split(ops, ", ") {
			if _, rest, ok := strings.Cut(part, " "); ok {
				c, _, _ := strings.Cut(rest, "/")
				k, _ := strconv.Atoi(c)
				total += k
			}
		}
		serialEq := ""
		if total > 0 {
			serialEq = (time.Duration(total) * lat).String()
		}
		peak, alone := "", ""
		if aggregate(name) {
			peak, alone = "(sum of the above)", ""
		} else if len(l.ops) > 0 {
			var p int32
			a := 0
			for _, o := range l.ops {
				p = max(p, o.inflight)
				if o.inflight == 1 {
					a++
				}
			}
			peak, alone = strconv.Itoa(int(p)), strconv.Itoa(a)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", name, took, ops, serialEq, peak, alone)
	}
	b.WriteString("\nReads by step (key shape, op, count; listings show their prefix):\n\n")
	for _, l := range lines {
		m := startupLineRE.FindStringSubmatch(l.text)
		if m == nil || len(l.ops) == 0 || aggregate(m[1]) {
			continue
		}
		counts := map[string]int{}
		for _, o := range l.ops {
			counts[storeOpNames[o.op]+" "+shape(o.key)]++
		}
		keys := make([]string, 0, len(counts))
		for k := range counts {
			keys = append(keys, k)
		}
		sort.Slice(keys, func(i, j int) bool {
			if counts[keys[i]] != counts[keys[j]] {
				return counts[keys[i]] > counts[keys[j]]
			}
			return keys[i] < keys[j]
		})
		fmt.Fprintf(&b, "- **%s** (%d ops)\n", m[1], len(l.ops))
		for _, k := range keys {
			fmt.Fprintf(&b, "  - %s x%d\n", k, counts[k])
		}
	}
	b.WriteString("\n")
	return b.String()
}

var startupLineRE = regexp.MustCompile(`^agent: startup: (.+?) took (\S+) at \+\S+(?: \(store: (.*)\))?$`)

// armMeasuredBox arms the globals the startup reads through as the agent
// arms them on a fleet box (claims off, moves switch unset, hibernation
// configured), and puts them back afterwards.
func armMeasuredBox(t *testing.T, b *fleetBox, getenv func(string) string, judge *provision.LifetimeJudge) {
	t.Helper()
	prevWorker, prevPolicies := armedMovesWorker.Load(), armedPolicyCache.Load()
	t.Cleanup(func() {
		armedMovesWorker.Store(prevWorker)
		armedPolicyCache.Store(prevPolicies)
		aliasClaimCache.Reset()
	})
	aliasClaimCache.Reset()
	armedPolicyCache.Store(provision.NewPolicyCache(nil))
	cfg := moveCfg{Judge: judge, Region: getenv("CARLOS_REGION"), OwnBucket: fleetBucket, OwnBucketRegion: fleetRegion,
		OwnPrefix: fleetPrefix, DataDir: b.dd, Now: time.Now, Box: b.label, OptDir: t.TempDir(),
		OwnsRoute: func(host string) bool {
			rt, err := b.reg.Get(host)
			return err == nil && rt != nil && rt.Provisioned
		},
		Route: b.reg.Get, SetStatus: b.reg.SetStatus}
	armOffline(&cfg, b.dd, b.reg, nil, nil, hostwrite.Config{}, getenv)
	if !cfg.OfflineCapable {
		t.Fatal("fixture: the box is not offline capable, as a fleet box with hibernation is")
	}
	armedMovesWorker.Store(newMovesWorker(cfg))
}
