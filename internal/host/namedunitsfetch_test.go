package host

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/appconfig"
	"github.com/carlosframework/platform/internal/hostenv"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

const (
	fetchIID    = "i-0123456789abcdef0"
	fetchRegion = "eu-west-1"
	shopAEntry  = `{"host":"a.example.com","app":"shop","unit":"shop.service","addr":"127.0.0.1:1","health":{"path":"/"}}`
	shopBEntry  = `{"host":"b.example.com","app":"shop","unit":"shop-b.service","addr":"127.0.0.1:2","health":{"path":"/"}}`
	consoleC    = `{"host":"c.example.com","app":"console","unit":"console.service","addr":"127.0.0.1:8090","health":{"path":"/healthz"}}`
)

func declFile(entries ...string) []byte {
	return []byte(`{"schema":1,"units":[` + strings.Join(entries, ",") + `]}`)
}

type fakeNamedUnitsStore struct {
	raw     []byte
	version int64
	err     error
	gets    int
}

func (s *fakeNamedUnitsStore) Get(_ context.Context, iid string) ([]byte, int64, error) {
	s.gets++
	if iid != fetchIID {
		return nil, 0, errors.New("wrong instance id")
	}
	return s.raw, s.version, s.err
}

func (s *fakeNamedUnitsStore) Put(context.Context, string, []byte) (int64, error) {
	return 0, errors.New("root never puts")
}

// fetchFixture fakes every field of namedUnitsFetch except the lock, which
// is the real config-sync flock in a temp directory.
type fetchFixture struct {
	dir, dst      string
	store         *fakeNamedUnitsStore
	skipReason    string
	inUse         map[string]bool
	inUseErr      error
	asked         []string
	guard         string
	guardErr      error
	identityCalls int
	openCalls     int
}

func newFetchFixture(t *testing.T) *fetchFixture {
	t.Helper()
	dir := t.TempDir()
	return &fetchFixture{dir: dir, dst: filepath.Join(dir, "named-units.json"), store: &fakeNamedUnitsStore{version: 4}, inUse: map[string]bool{}}
}

var fetchClock = time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)

func (x *fetchFixture) fetch() namedUnitsFetch {
	return namedUnitsFetch{
		skip: func() string { return x.skipReason },
		identity: func(context.Context) (string, string, error) {
			x.identityCalls++
			return fetchIID, fetchRegion, nil
		},
		open: func(_ context.Context, region string) (hostenv.NamedUnitsStore, error) {
			x.openCalls++
			if region != fetchRegion {
				return nil, errors.New("wrong region")
			}
			return x.store, nil
		},
		lock:    func() (func(), error) { return lockConfigSync(x.dir + "/.sync") },
		dst:     x.dst,
		openDst: os.Open,
		inUse: func(host string) (bool, error) {
			x.asked = append(x.asked, host)
			return x.inUse[host], x.inUseErr
		},
		guardHost: func() (string, bool, string, error) { return x.guard, x.guard != "", "", x.guardErr },
		now:       func() time.Time { return fetchClock },
	}
}

func (x *fetchFixture) install(t *testing.T, raw []byte) os.FileInfo {
	t.Helper()
	if err := os.WriteFile(x.dst, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(x.dst)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// unchanged: the file holds raw on the same inode it had before.
func (x *fetchFixture) unchanged(t *testing.T, before os.FileInfo, raw []byte) {
	t.Helper()
	got, err := os.ReadFile(x.dst)
	if err != nil || string(got) != string(raw) {
		t.Fatalf("file = %q, %v; want %q", got, err, raw)
	}
	after, err := os.Stat(x.dst)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("the file was replaced (%v)", err)
	}
}

func digestOf(raw []byte) string {
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func wantOutcome(t *testing.T, st status.NamedUnitsStatus, outcome string) {
	t.Helper()
	if st.Outcome != outcome {
		t.Fatalf("outcome = %q (%s), want %q", st.Outcome, st.Reason, outcome)
	}
	if !st.At.Equal(fetchClock) {
		t.Fatalf("At = %v, want %v", st.At, fetchClock)
	}
}

func TestNamedUnitsFetchNotFoundKeepsFile(t *testing.T) {
	x := newFetchFixture(t)
	current := declFile(shopAEntry)
	before := x.install(t, current)
	x.store.err = hostenv.ErrNoParameter
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "not-found")
	x.unchanged(t, before, current)
	if st.Parameter != hostenv.NamedUnitsPrefix+fetchIID || st.InstanceID != fetchIID || st.Region != fetchRegion {
		t.Fatalf("identity not recorded: %+v", st)
	}
	if st.Digest != digestOf(current) {
		t.Fatalf("Digest = %q, want the installed file's", st.Digest)
	}
}

func TestNamedUnitsFetchReadErrorKeepsFileAndContinues(t *testing.T) {
	x := newFetchFixture(t)
	current := declFile(shopAEntry)
	before := x.install(t, current)
	x.store.err = context.DeadlineExceeded
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "unreadable")
	x.unchanged(t, before, current)
	if !strings.Contains(st.Reason, context.DeadlineExceeded.Error()) {
		t.Fatalf("reason %q does not carry the error", st.Reason)
	}
}

func TestNamedUnitsFetchInvalidKeepsFile(t *testing.T) {
	x := newFetchFixture(t)
	current := declFile(shopAEntry)
	before := x.install(t, current)
	x.store.raw = declFile(`{"host":"b.example.com","app":"shop","unit":"shop-b.service","health":{"path":"/"}}`)
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "invalid")
	x.unchanged(t, before, current)
	if !strings.Contains(st.Reason, "b.example.com") {
		t.Fatalf("reason %q does not name the host", st.Reason)
	}
	if st.Version != 4 {
		t.Fatalf("Version = %d, want the version read", st.Version)
	}
}

func TestNamedUnitsFetchEqualBytesNoRewrite(t *testing.T) {
	x := newFetchFixture(t)
	current := declFile(shopAEntry)
	before := x.install(t, current)
	x.store.raw = append([]byte(nil), current...)
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "unchanged")
	x.unchanged(t, before, current)
	if st.Digest != digestOf(current) {
		t.Fatalf("Digest = %q", st.Digest)
	}
}

func TestNamedUnitsFetchInstallsNewValue(t *testing.T) {
	x := newFetchFixture(t)
	x.install(t, declFile(shopAEntry))
	value := declFile(shopAEntry, shopBEntry)
	x.store.raw = value
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "installed")
	got, err := os.ReadFile(x.dst)
	if err != nil || string(got) != string(value) {
		t.Fatalf("file = %q, %v", got, err)
	}
	if fi, _ := os.Stat(x.dst); fi.Mode().Perm() != 0o644 {
		t.Fatalf("mode = %o, want 0644", fi.Mode().Perm())
	}
	if st.Version != 4 || st.Digest != digestOf(value) {
		t.Fatalf("Version %d Digest %q", st.Version, st.Digest)
	}
}

func TestNamedUnitsFetchInstallsClearingValue(t *testing.T) {
	x := newFetchFixture(t)
	x.install(t, declFile(shopAEntry))
	value := []byte(`{"schema":1,"units":[]}`)
	x.store.raw = value
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "installed")
	if got, _ := os.ReadFile(x.dst); string(got) != string(value) {
		t.Fatalf("file = %q", got)
	}
}

func TestNamedUnitsFetchHeldWhileBindingInUse(t *testing.T) {
	x := newFetchFixture(t)
	current := declFile(shopAEntry)
	before := x.install(t, current)
	value := declFile(shopBEntry)
	x.store.raw = value
	x.inUse["a.example.com"] = true
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "held")
	x.unchanged(t, before, current)
	if !strings.Contains(st.Reason, "a.example.com") {
		t.Fatalf("reason %q does not name the host", st.Reason)
	}
	if st.Digest != digestOf(current) {
		t.Fatalf("Digest = %q, want the file as it stands", st.Digest)
	}

	t.Run("an error reading the attempt holds too", func(t *testing.T) {
		x.inUse["a.example.com"] = false
		x.inUseErr = os.ErrPermission
		st := x.fetch().run(context.Background())
		wantOutcome(t, st, "held")
		x.unchanged(t, before, current)
		x.inUseErr = nil
	})

	x.inUse["a.example.com"] = false
	st = x.fetch().run(context.Background())
	wantOutcome(t, st, "installed")
	if got, _ := os.ReadFile(x.dst); string(got) != string(value) {
		t.Fatalf("file = %q", got)
	}
}

func TestNamedUnitsFetchHoldsForGuardedConsoleHost(t *testing.T) {
	x := newFetchFixture(t)
	x.guard = "c.example.com"
	x.inUse["c.example.com"] = true
	x.store.raw = declFile(shopBEntry)
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "held")
	if !strings.Contains(st.Reason, "c.example.com") {
		t.Fatalf("reason %q does not name the guarded host", st.Reason)
	}
	if _, err := os.Stat(x.dst); !os.IsNotExist(err) {
		t.Fatalf("the file was written while held: %v", err)
	}
	if st.Digest != "" {
		t.Fatalf("Digest = %q for an absent file", st.Digest)
	}
}

func TestNamedUnitsFetchSkipsGroupAndFleetWithoutNetwork(t *testing.T) {
	x := newFetchFixture(t)
	current := declFile(shopAEntry)
	before := x.install(t, current)
	x.skipReason = "group-launched box"
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "skipped")
	if st.Reason != "group-launched box" {
		t.Fatalf("reason = %q", st.Reason)
	}
	if x.identityCalls != 0 || x.openCalls != 0 || x.store.gets != 0 {
		t.Fatalf("a skipped box reached the network: identity %d open %d get %d", x.identityCalls, x.openCalls, x.store.gets)
	}
	x.unchanged(t, before, current)

	t.Run("no identity", func(t *testing.T) {
		x.skipReason = ""
		f := x.fetch()
		f.identity = func(context.Context) (string, string, error) { return "", "", errors.New("IMDS token: no route") }
		st := f.run(context.Background())
		wantOutcome(t, st, "skipped")
		if x.openCalls != 0 {
			t.Fatal("a box with no identity opened the store")
		}
	})
}

func TestNamedUnitsFetchGuardHostMustBeConsole(t *testing.T) {
	x := newFetchFixture(t)
	current := declFile(shopBEntry)
	before := x.install(t, current)
	x.guard = "a.example.com"
	x.store.raw = declFile(shopAEntry, shopBEntry)
	st := x.fetch().run(context.Background())
	wantOutcome(t, st, "invalid")
	x.unchanged(t, before, current)
	if !strings.Contains(st.Reason, "a.example.com") {
		t.Fatalf("reason %q does not name the host", st.Reason)
	}

	t.Run("an unreadable marker refuses", func(t *testing.T) {
		x.guard = ""
		x.guardErr = os.ErrPermission
		x.store.raw = declFile(shopBEntry, `{"host":"d.example.com","app":"shop","unit":"shop-d.service","addr":"127.0.0.1:4","health":{"path":"/"}}`)
		st := x.fetch().run(context.Background())
		wantOutcome(t, st, "invalid")
		x.unchanged(t, before, current)
	})
}

func TestNamedUnitsFetchWaitsForConfigSyncLock(t *testing.T) {
	x := newFetchFixture(t)
	value := declFile(shopAEntry)
	x.store.raw = value
	unlock, err := lockConfigSync(x.dir + "/.sync")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan status.NamedUnitsStatus, 1)
	go func() { done <- x.fetch().run(context.Background()) }()
	select {
	case st := <-done:
		t.Fatalf("the step finished while the pass held the lock: %+v", st)
	case <-time.After(300 * time.Millisecond):
	}
	if _, err := os.Stat(x.dst); err == nil {
		t.Fatal("the file appeared while the lock was held")
	}
	unlock()
	select {
	case st := <-done:
		wantOutcome(t, st, "installed")
	case <-time.After(5 * time.Second):
		t.Fatal("the step did not proceed once the lock was released")
	}
	if got, _ := os.ReadFile(x.dst); string(got) != string(value) {
		t.Fatalf("file = %q", got)
	}
}

// TestDeclarationBindingInUse follows what the recovery code would still do
// with an attempt (recoverRootRestarts -> resumeHistoryRestart ->
// settleHistory): only that work compares the declaration file's identity.
func TestDeclarationBindingInUse(t *testing.T) {
	const host = "a.example.com"
	rt := registry.Route{Host: host, Account: "acme", App: "shop"}
	binding := release.HistoryBinding{Host: host, Account: "acme", App: "shop"}
	now := time.Date(2026, 11, 19, 12, 0, 0, 0, time.UTC)
	hist := release.HistoryAttempt{ID: "attempt-1", Version: "v2", Source: "src", Started: now.Add(-time.Hour)}
	attempt := func(mut func(*rollbackAttempt)) rollbackAttempt {
		a := rollbackAttempt{ID: strings.Repeat("ab", 16), Host: host, Created: now.Add(-2 * time.Minute), Deadline: now.Add(time.Minute), Target: "t"}
		mut(&a)
		return a
	}
	type tc struct {
		name    string
		journal *rollbackAttempt
		pending bool // the history still holds hist as its pending attempt
		noHist  bool // no history store on the box
		settle  bool // hist was begun and then completed
		want    bool
	}
	withHistory := func(a *rollbackAttempt) { h := hist; a.History, a.HistoryBinding = &h, binding }
	past := func(a *rollbackAttempt) { a.Deadline = now.Add(-time.Minute - rollbackMargin - time.Second) }
	cases := []tc{
		{name: "no attempt", want: false},
		{name: "open within the deadline", journal: p(attempt(func(*rollbackAttempt) {})), want: true},
		{name: "open at deadline plus margin", journal: p(attempt(func(a *rollbackAttempt) { a.Deadline = now.Add(-rollbackMargin) })), want: true},
		{name: "past the deadline, no history", journal: p(attempt(past)), want: false},
		{name: "settled, no history", journal: p(attempt(func(a *rollbackAttempt) { a.Settled = true })), want: false},
		{name: "settled and verified, history pending", journal: p(attempt(func(a *rollbackAttempt) { past(a); a.Settled, a.Verified = true, true; withHistory(a) })), pending: true, want: true},
		{name: "settled by the deadline, history pending", journal: p(attempt(func(a *rollbackAttempt) { past(a); a.Settled = true; withHistory(a) })), pending: true, want: true},
		{name: "unsettled past the deadline, history pending", journal: p(attempt(func(a *rollbackAttempt) { past(a); withHistory(a) })), pending: true, want: true},
		{name: "settled, history completed", journal: p(attempt(func(a *rollbackAttempt) { past(a); a.Settled, a.Verified = true, true; withHistory(a) })), settle: true, want: false},
		{name: "settled, history pending another attempt", journal: p(attempt(func(a *rollbackAttempt) {
			past(a)
			a.Settled, a.Verified = true, true
			withHistory(a)
			a.History.ID = "attempt-0"
		})), pending: true, want: false},
		// resumeHistoryRestart returns at once for a settled, failed or
		// recovering attempt that was never verified: no binding work.
		{name: "settled recovering unverified, history pending", journal: p(attempt(func(a *rollbackAttempt) { past(a); a.Settled, a.Recovering = true, true; withHistory(a) })), pending: true, want: false},
		{name: "settled failed unverified, history pending", journal: p(attempt(func(a *rollbackAttempt) { past(a); a.Settled, a.Failed = true, true; withHistory(a) })), pending: true, want: false},
		// settleHistory never consults Pending for an independent attempt.
		{name: "settled independent", journal: p(attempt(func(a *rollbackAttempt) {
			past(a)
			a.Settled, a.Verified, a.Independent = true, true, true
			withHistory(a)
		})), pending: true, want: false},
		{name: "history store absent", journal: p(attempt(func(a *rollbackAttempt) { past(a); a.Settled, a.Verified = true, true; withHistory(a) })), noHist: true, want: false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			attempts := &rollbackMemory{files: map[string][]byte{}}
			if c.journal != nil {
				if err := writeRollbackState(attempts, rollbackJournalKey(host), *c.journal); err != nil {
					t.Fatal(err)
				}
			}
			var history *release.RootHistory
			if !c.noHist {
				history = seedHostRootHistory(t, rt)
				if c.pending || c.settle {
					if err := history.Begin(binding, hist); err != nil {
						t.Fatal(err)
					}
				}
				if c.settle {
					if err := history.Settle(binding, hist.ID, nil); err != nil {
						t.Fatal(err)
					}
				}
			}
			beforeAttempts := maps.Clone(attempts.files)
			var beforeHistory map[string][]byte
			if history != nil {
				beforeHistory = maps.Clone(history.Store.(*rollbackMemory).files)
			}
			got, err := declarationBindingInUse(attempts, history, host, now)
			if err != nil {
				t.Fatal(err)
			}
			if got != c.want {
				t.Fatalf("in use = %v, want %v", got, c.want)
			}
			if !reflect.DeepEqual(beforeAttempts, attempts.files) {
				t.Fatal("the attempt store changed")
			}
			if history != nil && !reflect.DeepEqual(beforeHistory, history.Store.(*rollbackMemory).files) {
				t.Fatal("the history store changed")
			}
		})
	}
	t.Run("an unreadable journal is an error", func(t *testing.T) {
		attempts := &rollbackMemory{files: map[string][]byte{rollbackJournalKey(host): []byte("{")}}
		if _, err := declarationBindingInUse(attempts, nil, host, now); err == nil {
			t.Fatal("a corrupt journal read as not in use")
		}
	})
}

func p(a rollbackAttempt) *rollbackAttempt { return &a }

// TestAdoptRunsNamedUnitsStepBeforeConfigSync reads source for the same
// reason TestRunAdoptOpensTheRegistryThroughTheHelper does: the order is
// the invariant. The step runs on full and config-only passes (after the
// -restart-only return), its record is written before the release key
// parse can kill the pass, and it sits outside the CARLOS_SECRETS_KEY
// branch, so a box without the key still installs. runNamedUnitsStep
// holds the step and the write; runAdoptUnderRootRelease calls it.
func TestAdoptRunsNamedUnitsStepBeforeConfigSync(t *testing.T) {
	helper := funcSource(t, "namedunitsfetch.go", "runNamedUnitsStep")
	hat := sourceAt(t, "runNamedUnitsStep", helper)
	for _, s := range []string{"adoptNamedUnitsStep(", "writeNamedUnitsStatus(", "return "} {
		if n := strings.Count(helper, s); n != 1 {
			t.Fatalf("%s appears %d times in runNamedUnitsStep, want once", s, n)
		}
	}
	if step, write, ret := hat("adoptNamedUnitsStep("), hat("writeNamedUnitsStatus("), hat("return "); !(step < write && write < ret) {
		t.Fatalf("runNamedUnitsStep order: step %d, write %d, return %d", step, write, ret)
	}

	body := funcSource(t, "agent.go", "runAdoptUnderRootRelease")
	at := sourceAt(t, "runAdoptUnderRootRelease", body)
	restart := at("if *restartOnly {")
	restartEnd := restart + strings.Index(body[restart:], "\n\t}\n")
	step := at("runNamedUnitsStep(")
	pub := at("release.ParsePublicKey(")
	// The keys are read where adoptConfigSync is handed os.Getenv.
	secrets := at("adoptConfigSync(os.Getenv,")
	sync := at("appconfig.SyncUnits(")
	for _, s := range []string{"runNamedUnitsStep(", "adoptNamedUnitsStep(", "writeNamedUnitsStatus("} {
		want := 0
		if s == "runNamedUnitsStep(" {
			want = 1
		}
		if n := strings.Count(body, s); n != want {
			t.Fatalf("%s appears %d times in runAdoptUnderRootRelease, want %d", s, n, want)
		}
	}
	// Before the key is read, so outside any branch on it.
	if !(restartEnd < step && step < pub && pub < secrets && secrets < sync) {
		t.Fatalf("order: restart-only end %d, step %d, ParsePublicKey %d, secrets %d, SyncUnits %d", restartEnd, step, pub, secrets, sync)
	}
}

// funcSource is the source of func name in file, up to its closing brace
// at column one.
func funcSource(t *testing.T, file, name string) string {
	t.Helper()
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	src := string(raw)
	start := strings.Index(src, "\nfunc "+name+"(")
	if start < 0 {
		t.Fatalf("%s is no longer in %s, move this test with it", name, file)
	}
	body := src[start+1:]
	if end := strings.Index(body, "\n}\n"); end >= 0 {
		body = body[:end]
	}
	return body
}

// sourceAt returns a lookup of s's offset in body, failing when s is
// missing.
func sourceAt(t *testing.T, name, body string) func(s string) int {
	return func(s string) int {
		t.Helper()
		i := strings.Index(body, s)
		if i < 0 {
			t.Fatalf("%s no longer contains %q", name, s)
		}
		return i
	}
}

func TestProductionNamedUnitsFetchIsWired(t *testing.T) {
	f := productionNamedUnitsFetch()
	v := reflect.ValueOf(f)
	for i := 0; i < v.NumField(); i++ {
		if fv := v.Field(i); fv.Kind() == reflect.Func && fv.IsNil() {
			t.Errorf("productionNamedUnitsFetch leaves %s nil", v.Type().Field(i).Name)
		}
	}
	if f.dst != appconfig.DefaultNamedUnitsPath {
		t.Fatalf("dst = %q, want %q", f.dst, appconfig.DefaultNamedUnitsPath)
	}
	if adoptNamedUnitsStep == nil {
		t.Fatal("adoptNamedUnitsStep is nil")
	}
}

func TestNamedUnitsSkipReason(t *testing.T) {
	for _, c := range []struct {
		name  string
		group bool
		env   map[string]string
		skip  bool
	}{
		{name: "group marker present", group: true, skip: true},
		{name: "valid fleet identity", env: map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "box-1"}, skip: true},
		{name: "CARLOS_FLEET set but invalid", env: map[string]string{"CARLOS_FLEET": "pi", "CARLOS_TUNNEL_NAME": "pi-box"}, skip: false},
		{name: "neither", skip: false},
	} {
		t.Run(c.name, func(t *testing.T) {
			etc := t.TempDir()
			if c.group {
				if err := os.MkdirAll(filepath.Join(etc, "carlos"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(etc, "carlos", "group.json"), []byte("{}"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			reason := namedUnitsSkipReason(etc, func(k string) string { return c.env[k] })
			if (reason != "") != c.skip {
				t.Fatalf("skip reason %q, want skip=%v", reason, c.skip)
			}
		})
	}
}

// TestAdoptWritesNamedUnitsStatusAfterSync: the record is written once
// for the fetch step (before the release key parse) and, on a pass that
// runs config sync, once more with each declared unit's outcome. Without
// a usable secrets key config sync is skipped and so is the second write;
// a -restart-only pass returns before either.
func TestAdoptWritesNamedUnitsStatusAfterSync(t *testing.T) {
	step := func(context.Context) status.NamedUnitsStatus {
		return status.NamedUnitsStatus{Parameter: "/carlos/boxes/" + fetchIID + "/named-units", InstanceID: fetchIID, Region: fetchRegion,
			Version: 3, Outcome: namedUnitsUnchanged, At: time.Unix(1700000000, 0).UTC()}
	}
	key, _, err := appconfig.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	// What runAdoptUnderRootRelease does from the step on, with the step,
	// the writer and SyncUnits faked: the step's record written, then
	// adoptConfigSync.
	pass := func(secretsKey string) (writes []status.NamedUnitsStatus, synced int) {
		write := func(st status.NamedUnitsStatus) error { writes = append(writes, st); return nil }
		st := step(context.Background())
		if err := write(st); err != nil {
			t.Fatal(err)
		}
		getenv := func(name string) string {
			if name == "CARLOS_SECRETS_KEY" {
				return secretsKey
			}
			return ""
		}
		adoptConfigSync(getenv, st, &appconfig.UnitOps{}, func(keys appconfig.Keys, ops *appconfig.UnitOps) error {
			synced++
			if keys.P256() == nil || ops.Outcome == nil {
				t.Fatalf("sync got P-256 key=%v Outcome nil=%v", keys.P256(), ops.Outcome == nil)
			}
			ops.Outcome("a.example.com", "shop.service", "delivered", "")
			ops.Outcome("b.example.com", "shop-b.service", "refused", "delivery blocked: why")
			return errors.New("a later route failed")
		}, write)
		return writes, synced
	}

	writes, synced := pass(key)
	if synced != 1 || len(writes) != 2 {
		t.Fatalf("with a key: synced=%d writes=%d, want 1 and 2", synced, len(writes))
	}
	if len(writes[0].Units) != 0 {
		t.Fatalf("the fetch record carries units: %+v", writes[0].Units)
	}
	want := writes[0]
	want.Units = []status.NamedUnitDelivery{
		{Host: "a.example.com", Unit: "shop.service", State: "delivered"},
		{Host: "b.example.com", Unit: "shop-b.service", State: "refused", Reason: "delivery blocked: why"},
	}
	if !reflect.DeepEqual(writes[1], want) {
		t.Fatalf("second write = %+v, want the fetch record plus units %+v", writes[1], want)
	}
	for _, k := range []string{"", "not a key"} {
		if writes, synced := pass(k); synced != 0 || len(writes) != 1 {
			t.Fatalf("key %q: synced=%d writes=%d, want 0 and 1", k, synced, len(writes))
		}
	}

	// The real pass calls exactly that, in that order, after the
	// -restart-only return and before the -config-only one: the step and
	// its write through runNamedUnitsStep (whose own order
	// TestAdoptRunsNamedUnitsStepBeforeConfigSync pins), then
	// adoptConfigSync with SyncUnits.
	body := funcSource(t, "agent.go", "runAdoptUnderRootRelease")
	at := sourceAt(t, "runAdoptUnderRootRelease", body)
	for _, s := range []string{"runNamedUnitsStep(", "adoptConfigSync(", "appconfig.SyncUnits("} {
		if n := strings.Count(body, s); n != 1 {
			t.Fatalf("%s appears %d times in runAdoptUnderRootRelease, want once", s, n)
		}
	}
	restart := at("if *restartOnly {")
	restartEnd := restart + strings.Index(body[restart:], "\n\t}\n")
	step0 := at("runNamedUnitsStep(")
	pub, cfg := at("release.ParsePublicKey("), at("adoptConfigSync(")
	sync, configOnly := at("appconfig.SyncUnits("), at("if *configOnly {\n\t\t// Everything below")
	if !(restartEnd < step0 && step0 < pub && pub < cfg && cfg < sync && sync < configOnly) {
		t.Fatalf("order: restart-only end %d, step %d, ParsePublicKey %d, adoptConfigSync %d, SyncUnits %d, config-only return %d",
			restartEnd, step0, pub, cfg, sync, configOnly)
	}
}
