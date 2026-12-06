package host

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/fleetapi"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// plainShapedStore is a Store with none of release's optional interfaces.
type plainShapedStore struct{ release.Store }

// doorShapedStore has the fleet door's shape: Store, Opener, ETagLister,
// AccountListDirs and edgeRulesDoorMarks.
type doorShapedStore struct{ inner *release.DirStore }

func (s doorShapedStore) Get(ctx context.Context, k string) ([]byte, string, error) {
	return s.inner.Get(ctx, k)
}
func (s doorShapedStore) Put(ctx context.Context, k string, b []byte, m string) (string, error) {
	return s.inner.Put(ctx, k, b, m)
}
func (s doorShapedStore) List(ctx context.Context, p string) ([]string, error) {
	return s.inner.List(ctx, p)
}
func (s doorShapedStore) ListDirs(ctx context.Context, p string) ([]string, error) {
	return s.inner.ListDirs(ctx, p)
}
func (s doorShapedStore) Delete(ctx context.Context, k string) error { return s.inner.Delete(ctx, k) }
func (s doorShapedStore) AccountScopedListDirs() bool                { return true }
func (s doorShapedStore) Open(ctx context.Context, k string) (io.ReadCloser, string, error) {
	return s.inner.Open(ctx, k)
}
func (s doorShapedStore) StoreMarksEdgeRules() bool { return true }
func (s doorShapedStore) ListETags(ctx context.Context, p string) ([]release.KeyETag, error) {
	return s.inner.ListETags(ctx, p)
}

// modShapedStore has an extension set no wrapper shape matches.
type modShapedStore struct {
	release.Store
	ml release.ModLister
}

func (s modShapedStore) ListMod(ctx context.Context, p string) ([]release.KeyMod, error) {
	return s.ml.ListMod(ctx, p)
}

func TestCountingStoreCountsAndDiffs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, c := countStore(plainShapedStore{release.NewDirStore(t.TempDir())})
	if c == nil {
		t.Fatal("a plain store was not wrapped")
	}
	if _, err := s.Put(ctx, "apps/a/one.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	before := c.snapshot()
	for i := 0; i < 3; i++ {
		if _, _, err := s.Get(ctx, "apps/a/one.json"); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := s.Get(ctx, "apps/a/missing.json"); err == nil {
		t.Fatal("fixture: a missing key read")
	}
	if _, err := s.List(ctx, "apps/"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListDirs(ctx, "apps/"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ListDirs(ctx, "apps/a/"); err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, "apps/a/one.json"); err != nil {
		t.Fatal(err)
	}
	all := c.snapshot()
	if got := all.n; got != [numStoreOps]int64{opGet: 4, opList: 1, opDirs: 2, opPut: 1, opDelete: 1} {
		t.Fatalf("totals %v", got)
	}
	d := all.minus(before)
	if got := d.n; got != [numStoreOps]int64{opGet: 4, opList: 1, opDirs: 2, opPut: 0, opDelete: 1} {
		t.Fatalf("diff %v: the put before the snapshot was counted", got)
	}
	if d.t[opPut] != 0 || d.t[opGet] < 0 {
		t.Fatalf("diff times %v", d.t)
	}
	if re := regexp.MustCompile(`^get 4/[0-9.]+[µnm]?s, list 1/[0-9.]+[µnm]?s, dirs 2/[0-9.]+[µnm]?s, delete 1/[0-9.]+[µnm]?s$`); !re.MatchString(d.String()) {
		t.Fatalf("diff renders %q", d.String())
	}
	if got := all.minus(all).String(); got != "" {
		t.Fatalf("an empty diff renders %q", got)
	}
	var none *storeCounter
	if got := none.snapshot(); got != (storeOps{}) {
		t.Fatalf("a nil counter snapshots %v", got)
	}
}

// Durations accumulate per op, and a diff subtracts them: exact sums
// through add, and record's own measurement from a start already past.
func TestStoreCounterAccumulatesLatency(t *testing.T) {
	t.Parallel()
	c := &storeCounter{}
	c.add(opGet, 40*time.Millisecond)
	c.add(opList, 7*time.Millisecond)
	before := c.snapshot()
	c.add(opGet, 60*time.Millisecond)
	c.add(opGet, 100*time.Millisecond)
	c.add(opDirs, 5*time.Millisecond)
	all := c.snapshot()
	wantAll := [numStoreOps]time.Duration{opGet: 200 * time.Millisecond, opList: 7 * time.Millisecond, opDirs: 5 * time.Millisecond}
	if all.t != wantAll {
		t.Fatalf("totals %v, want %v", all.t, wantAll)
	}
	d := all.minus(before)
	wantDiff := [numStoreOps]time.Duration{opGet: 160 * time.Millisecond, opDirs: 5 * time.Millisecond}
	if d.t != wantDiff || d.n != [numStoreOps]int64{opGet: 2, opDirs: 1} {
		t.Fatalf("diff %v %v, want %v", d.n, d.t, wantDiff)
	}
	if got := d.String(); got != "get 2/160ms, dirs 1/5ms" {
		t.Fatalf("diff renders %q", got)
	}

	// record measures from start: a start two seconds past adds at least
	// two seconds, to the op it names only.
	r := &storeCounter{}
	r.record(opPut, time.Now().Add(-2*time.Second))
	got := r.snapshot()
	if got.n[opPut] != 1 || got.t[opPut] < 2*time.Second || got.t[opPut] > time.Minute {
		t.Fatalf("record: put %d/%s", got.n[opPut], got.t[opPut])
	}
	for op := range got.t {
		if storeOp(op) != opPut && (got.n[op] != 0 || got.t[op] != 0) {
			t.Fatalf("record touched %s: %d/%s", storeOpNames[op], got.n[op], got.t[op])
		}
	}
}

// A wrapper answers every optional-interface assertion as the store it
// wraps does, and a store no shape matches is left alone.
func TestCountingStoreKeepsTheStoreShape(t *testing.T) {
	t.Parallel()
	door, err := fleetapi.New("https://door.example.com", "fleet/box-1", "token")
	if err != nil {
		t.Fatal(err)
	}
	dir := release.NewDirStore(t.TempDir())
	for name, tc := range map[string]struct {
		s       release.Store
		counted bool
	}{
		"plain":       {plainShapedStore{dir}, true},
		"door":        {doorShapedStore{dir}, true},
		"fleet door":  {door, true},
		"dir":         {dir, true},
		"ci store":    {newCICountingStore(t), true},
		"mod only":    {modShapedStore{plainShapedStore{dir}, dir}, false},
		"prefix door": {release.NewPrefixStore(door, "fleets/f/"), false},
	} {
		got, c := countStore(tc.s)
		if (c != nil) != tc.counted {
			t.Errorf("%s: counted %v, want %v", name, c != nil, tc.counted)
		}
		if !tc.counted && got != tc.s {
			t.Errorf("%s: an uncounted store was wrapped", name)
		}
		// The shape answers by value too: a wrapper that has the method but
		// answers differently changes how the record walk lists (#1682).
		if release.HasAccountListDirs(got) != release.HasAccountListDirs(tc.s) ||
			release.HasBucketListDirs(got) != release.HasBucketListDirs(tc.s) {
			t.Errorf("%s: wrapper answers account %v bucket %v, store's %v %v", name,
				release.HasAccountListDirs(got), release.HasBucketListDirs(got),
				release.HasAccountListDirs(tc.s), release.HasBucketListDirs(tc.s))
		}
		if storeExts(got) != storeExts(tc.s) {
			t.Errorf("%s: wrapper extensions %b, store's %b", name, storeExts(got), storeExts(tc.s))
		}
	}
	if s, c := countStore(nil); s != nil || c != nil {
		t.Fatal("a nil store was wrapped")
	}
}

// The extensions a wrapper forwards are counted under their op.
func TestCountingStoreCountsExtensions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s, c := countStore(release.NewDirStore(t.TempDir()))
	if _, err := s.Put(ctx, "apps/a/one.json", []byte("{}"), ""); err != nil {
		t.Fatal(err)
	}
	rc, _, err := release.OpenObject(ctx, s, "apps/a/one.json")
	if err != nil {
		t.Fatal(err)
	}
	rc.Close()
	if _, _, _, err := s.(release.ConditionalGetter).GetIfChanged(ctx, "apps/a/one.json", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.(release.ETagLister).ListETags(ctx, "apps/"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.(release.ModLister).ListMod(ctx, "apps/"); err != nil {
		t.Fatal(err)
	}
	if got := c.snapshot().n; got != [numStoreOps]int64{opGet: 2, opList: 2, opPut: 1} {
		t.Fatalf("counts %v", got)
	}
}

// startupCapture is a startupLog on a fake clock that keeps its lines.
type startupCapture struct {
	mu    sync.Mutex
	lines []string
	now   time.Time
}

func (c *startupCapture) log(start time.Time) *startupLog {
	return &startupLog{start: start, now: func() time.Time {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.now
	}, logf: func(format string, args ...any) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.lines = append(c.lines, fmt.Sprintf(format, args...))
	}}
}

func (c *startupCapture) advance(d time.Duration) { c.mu.Lock(); c.now = c.now.Add(d); c.mu.Unlock() }

func (c *startupCapture) got() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.lines...)
}

func TestStartupStepsLines(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 11, 15, 20, 0, 0, 0, time.UTC)
	cl := &startupCapture{now: start.Add(200 * time.Millisecond)}
	l := cl.log(start)
	ctx := context.Background()
	s, c := countStore(plainShapedStore{release.NewDirStore(t.TempDir())})

	l.at("fast converge loop entered")
	steps := l.steps("arming: ", nil)
	cl.advance(1500 * time.Millisecond)
	steps.done("deploy store") // no counter yet: time only
	steps.count(c)
	if _, _, err := s.Get(ctx, "control/serial.json"); err == nil {
		t.Fatal("fixture: the serial exists")
	}
	cl.advance(2 * time.Second)
	steps.done("restart seed")
	sub := steps.nested("reconcile: ")
	cl.advance(250 * time.Millisecond)
	sub.done("record scan")
	steps.total("total")
	var nilSteps *startupSteps
	nilSteps.done("nothing") // nil-safe
	var nilLog *startupLog
	nilLog.at("nothing")
	if nilLog.steps("x", c) != nil {
		t.Fatal("a nil log gave a sequence")
	}

	got := cl.got()
	want := []*regexp.Regexp{
		regexp.MustCompile(`^agent: startup: fast converge loop entered at \+200ms$`),
		regexp.MustCompile(`^agent: startup: arming: deploy store took 1\.5s at \+1\.7s$`),
		regexp.MustCompile(`^agent: startup: arming: restart seed took 2s at \+3\.7s \(store: get 1/[0-9.]+[µnm]?s\)$`),
		regexp.MustCompile(`^agent: startup: arming: reconcile: record scan took 250ms at \+3\.95s$`),
		regexp.MustCompile(`^agent: startup: arming: total took 3\.75s at \+3\.95s \(store: get 1/[0-9.]+[µnm]?s\)$`),
	}
	if len(got) != len(want) {
		t.Fatalf("lines:\n%s", strings.Join(got, "\n"))
	}
	for i, re := range want {
		if !re.MatchString(got[i]) {
			t.Errorf("line %d: %q does not match %s", i, got[i], re)
		}
	}
}

// The first run of the pass set logs every stage with its store ops; a
// later fast run logs nothing.
func TestFirstPassOnlyLogsStages(t *testing.T) {
	w := newCIWorld(t)
	disarmView(t)
	t.Cleanup(func() { disarmView(t) })
	reg := restartTestRegistry(t)
	rcfg := ciReconcileConfig(t)
	cl := &startupCapture{now: time.Now()}
	legs := &passLegs{store: w.live, reg: reg, optDir: t.TempDir(), dd: t.TempDir(),
		startup: cl.log(cl.now),
		cfg:     func() provision.ReconcileConfig { return rcfg }}

	legs.full(context.Background())
	first := cl.got()
	joined := strings.Join(first, "\n")
	for _, want := range []string{
		"agent: startup: first pass: reconcile took ",
		"agent: startup: first pass: moves took ",
		"agent: startup: first pass: adopt took ",
		"agent: startup: first pass: total took ",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("first run: no line starting %q in:\n%s", want, joined)
		}
	}
	if !regexp.MustCompile(`first pass: reconcile took \S+ at \+\S+ \(store: [^)]*list \d+/`).MatchString(joined) {
		t.Errorf("first run: the reconcile stage carries no store listing:\n%s", joined)
	}
	if routes, err := reg.List(); err != nil || len(routes) == 0 {
		t.Fatalf("fixture: the first pass minted nothing (%v)", err)
	}

	legs.full(context.Background())
	if again := cl.got(); len(again) != len(first) {
		t.Fatalf("a second run logged:\n%s", strings.Join(again[len(first):], "\n"))
	}
}
