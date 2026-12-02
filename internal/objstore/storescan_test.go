package objstore

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http/httptest"
	"os"
	"path"
	"runtime"
	"runtime/pprof"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/s3fake"
)

// #1653 A-minimal: the name scan runs concurrently (storescan.go). Its
// verdict is the sequential scan's, it fails closed, it keeps at most
// scanInFlight requests in flight across every scan, and it has finished
// with every goroutine it started when it returns.

// sequentialStoreNamingBucket is the scan as it was before A-minimal
// (main b66d2b765, nameclaim.go), kept as the reference every verdict here
// is held to.
func sequentialStoreNamingBucket(ctx context.Context, s release.Store, bucket, acct, app, env string) (bool, error) {
	accts, err := s.ListDirs(ctx, "apps/")
	if err != nil {
		return false, err
	}
	for _, acctPrefix := range accts {
		a := path.Base(strings.TrimSuffix(acctPrefix, "/"))
		if !release.ValidAccount(a) {
			continue
		}
		apps, err := s.ListDirs(ctx, acctPrefix)
		if err != nil {
			return false, err
		}
		for _, appPrefix := range apps {
			p := path.Base(strings.TrimSuffix(appPrefix, "/"))
			if !release.ValidApp(p) {
				continue
			}
			envs, err := StoreEnvironments(ctx, s, a, p)
			if err != nil {
				return false, err
			}
			for _, e := range append([]string{""}, envs...) {
				if a == acct && p == app && e == env {
					continue
				}
				rec, _, err := GetIn(ctx, s, a, p, e)
				if err != nil {
					return false, err
				}
				if rec == nil {
					continue
				}
				if b, _ := recordNames(a, rec); b == bucket {
					return true, nil
				}
			}
		}
	}
	return false, nil
}

// scanKinds are the two stores a scan meets: loose, and strict (a claim
// console's, whose store listing validates every listed record).
var scanKinds = []string{"loose", "strict"}

// asKind is the probe as that kind of store.
func asKind(p *scanProbe, kind string) release.Store {
	if kind == "strict" {
		return strictProbe{p}
	}
	return p
}

// newScanDir is a store holding writeScanTree(3, 4, 2), written once per
// test and only read after.
func newScanDir(t *testing.T) treeDir {
	t.Helper()
	dir := newTreeDir(t)
	writeScanTree(t, dir, 3, 4, 2)
	return dir
}

// The verdict is the sequential scan's on every fixture, loose and strict,
// and a complete scan with no match makes the same requests.
func TestScanVerdictIsTheSequentialScans(t *testing.T) {
	t.Parallel()
	minted := MintedBucketIn(testDeployment(), "bab", "shop", "eu")
	cases := []struct {
		name  string
		add   func(t *testing.T, dir treeDir)
		taken bool
	}{
		{"no match", func(*testing.T, treeDir) {}, false},
		{"another account's environment store", func(t *testing.T, dir treeDir) {
			putScanRecordNaming(t, dir, scanAcct(2), "app1", "extra", minted)
		}, true},
		// #191: an adopt from before claims, named exactly like the minted
		// bucket of the store being granted, in an account of its own.
		{"an adopt shaped like this store's minted name", func(t *testing.T, dir treeDir) {
			putScanRecordNaming(t, dir, "zed", "legacy", "", minted)
		}, true},
		{"an app-level store", func(t *testing.T, dir treeDir) {
			putScanRecordNaming(t, dir, scanAcct(1), "app5", "", minted)
		}, true},
		{"the store being granted itself", func(t *testing.T, dir treeDir) {
			putScanRecordNaming(t, dir, "bab", "shop", "eu", minted)
		}, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			dir := newScanDir(t)
			c.add(t, dir)
			for _, kind := range scanKinds {
				seq := newScanProbe(dir)
				want, err := sequentialStoreNamingBucket(context.Background(), asKind(seq, kind), minted, "bab", "shop", "eu")
				if err != nil || want != c.taken {
					t.Fatalf("%s: the sequential scan = %v, %v, want %v", kind, want, err, c.taken)
				}
				probe := newScanProbe(dir)
				probe.latency = time.Millisecond
				got, err := storeNamingBucket(context.Background(), asKind(probe, kind), minted, "bab", "shop", "eu")
				if err != nil || got != want {
					t.Fatalf("%s: scan = %v, %v, want %v as the sequential scan", kind, got, err, want)
				}
				if want {
					continue
				}
				if g, w := probe.counts(), seq.counts(); !sameCounts(g, w) {
					t.Errorf("%s: a complete scan with no match made other requests than the sequential one:\n got %v\nwant %v", kind, g, w)
				}
			}
		})
	}
}

func sameCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// strictS3 is the S3 store as a claim console's: it runs app mutations.
type strictS3 struct{ *release.S3Store }

func (strictS3) RunAppMutation(ctx context.Context, _, _, _ string, f func(context.Context) error) error {
	return f(ctx)
}

// A match on a listing's later page, over the S3 fake, whose listings are
// pages of a thousand keys: the scan reads every page. Loose, a thousand
// keys that are not store records fill the first page (the loose listing
// skips them, so they cost no reads) and the matching record is on the
// second, as the sequential scan finds it. Strict, every listed key must be
// a record and every record is read twice, so the thousand are records.
func TestScanFindsAMatchOnALaterPage(t *testing.T) {
	t.Parallel()
	for _, kind := range scanKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			dir := newTreeDir(t)
			ts := httptest.NewServer(s3fake.New(dir.DirStore))
			t.Cleanup(ts.Close)
			s := &release.S3Store{Bucket: "carlos-scan", Client: awss3.New(awss3.Options{
				Region:                     "us-east-1",
				Credentials:                credentials.NewStaticCredentialsProvider("x", "y", ""),
				BaseEndpoint:               aws.String(ts.URL),
				UsePathStyle:               true,
				RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
				ResponseChecksumValidation: aws.ResponseChecksumValidationWhenRequired,
			})}
			var store release.Store = s
			for e := 0; e < 1004; e++ {
				env := fmt.Sprintf("e%04d", e)
				if kind == "strict" {
					putScanRecordNaming(t, dir, "big", "site", env, scanBucket("big", "site", env))
				} else {
					dir.write(t, StoresPrefix("big", "site")+env+".txt", []byte("not a store\n"))
				}
			}
			putScanRecordNaming(t, dir, "big", "site", "zz", "the-bucket")
			if kind == "strict" {
				store = strictS3{s}
			} else {
				want, err := sequentialStoreNamingBucket(context.Background(), store, "the-bucket", "bab", "shop", "eu")
				if err != nil || !want {
					t.Fatalf("the sequential scan = %v, %v, want the match", want, err)
				}
			}
			tr := NewTrace(time.Now())
			taken, err := storeNamingBucket(WithTrace(context.Background(), tr), store, "the-bucket", "bab", "shop", "eu")
			if err != nil || !taken {
				t.Fatalf("scan = %v, %v, want the match on the store listing's second page", taken, err)
			}
			if c := tr.Scan(); c.Pages[2] != 2 || c.Result != "match" {
				t.Errorf("counts = %+v, want a match and 2 store listing pages", c)
			}
		})
	}
}

var errInjected = errors.New("injected: scan request failed")

// failAt fails every request of op whose key or prefix is key.
func failAt(op, key string) func(string, string) error {
	return func(o, k string) error {
		if o == op && k == key {
			return errInjected
		}
		return nil
	}
}

// Fail closed: an error at any level of the walk is the scan's answer,
// never "not taken", loose and strict.
func TestScanFailsClosedAtEveryLevel(t *testing.T) {
	t.Parallel()
	a := scanAcct(1)
	cases := map[string]func(string, string) error{
		"the apps/ listing":         failAt("dirs", "apps/"),
		"an account listing":        failAt("dirs", "apps/"+a+"/"),
		"a store listing":           failAt("list", StoresPrefix(a, "app2")),
		"an app-level record read":  failAt("get", Key(a, "app0")),
		"an environment store read": failAt("get", KeyIn(a, "app3", "env1")),
	}
	dir := newScanDir(t)
	for name, fail := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			for _, kind := range scanKinds {
				probe := newScanProbe(dir)
				probe.latency = time.Millisecond
				probe.fail = fail
				taken, err := storeNamingBucket(context.Background(), asKind(probe, kind), "b-none", "bab", "shop", "eu")
				if !errors.Is(err, errInjected) || taken {
					t.Fatalf("%s: scan = %v, %v, want the injected error", kind, taken, err)
				}
			}
		})
	}
}

// strictFailure is one of the strict listing's own refusals: prepare
// writes what it needs into a tree, once; arm sets it on each probe.
type strictFailure struct {
	prepare func(t *testing.T, dir treeDir)
	arm     func(p *scanProbe)
}

// strictFailures are a listed key that is not a store record's, and a
// listed record that then reads as absent, both in account scanAcct(2).
func strictFailures() map[string]strictFailure {
	a := scanAcct(2)
	return map[string]strictFailure{
		"a malformed listed key": {
			prepare: func(t *testing.T, dir treeDir) {
				dir.write(t, StoresPrefix(a, "app1")+"Not A Store.json", []byte("{}\n"))
			},
			arm: func(*scanProbe) {},
		},
		"a listed record that is absent": {
			prepare: func(*testing.T, treeDir) {},
			arm: func(p *scanProbe) {
				key := KeyIn(a, "app2", "env0")
				p.fail = func(op, k string) error {
					if op == "get" && k == key {
						return fmt.Errorf("probe: %s: %w", k, os.ErrNotExist)
					}
					return nil
				}
			},
		},
	}
}

func TestScanFailsClosedOnStrictValidation(t *testing.T) {
	t.Parallel()
	for name, f := range strictFailures() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dir := newScanDir(t)
			f.prepare(t, dir)
			probe := newScanProbe(dir)
			f.arm(probe)
			tr := NewTrace(time.Now())
			taken, err := storeNamingBucket(WithTrace(context.Background(), tr), strictProbe{probe}, "b-none", "bab", "shop", "eu")
			if !errors.Is(err, ErrStoreInventory) || taken {
				t.Fatalf("scan = %v, %v, want ErrStoreInventory", taken, err)
			}
			if c := tr.Scan(); c.Result != "error" || c.BadKeys+c.StrictAbsent != 1 {
				t.Errorf("counts = %+v, want one validation failure and an error", c)
			}
		})
	}
}

// The bound is the process's, not each scan's: several scans at once,
// over one probe whose requests take a while, never have more than
// scanInFlight requests in flight between them.
func TestScanBoundIsSharedByEveryScan(t *testing.T) {
	t.Parallel()
	dir := newTreeDir(t)
	writeScanTree(t, dir, 6, 20, 3)
	probe := newScanProbe(dir)
	probe.latency = 2 * time.Millisecond
	var wg sync.WaitGroup
	errs := make([]error, 6)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			taken, err := storeNamingBucket(context.Background(), asKind(probe, scanKinds[i%2]), "b-none", "bab", "shop", "eu")
			if err == nil && taken {
				err = errors.New("taken")
			}
			errs[i] = err
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("scan %d: %v", i, err)
		}
	}
	if peak := probe.peak.Load(); peak > scanInFlight || peak < 2 {
		t.Fatalf("peak in flight = %d, want 2 to %d", peak, scanInFlight)
	}
	t.Logf("peak in flight over 6 scans: %d", probe.peak.Load())
}

// liveScanGoroutines counts goroutines running the scan's code, one stack
// each (debug 2).
func liveScanGoroutines() int {
	var b bytes.Buffer
	if err := pprof.Lookup("goroutine").WriteTo(&b, 2); err != nil {
		return -1
	}
	n := 0
	for _, g := range strings.Split(b.String(), "\n\n") {
		if strings.Contains(g, "objstore.(*nameScan)") {
			n++
		}
	}
	return n
}

// scanGoroutinesGone reports whether every scan goroutine has exited
// within a second. A goroutine's last act for the scan is its WaitGroup
// Done, which it runs on its way out, so the scan can return a moment
// before the goroutine is gone; one that is still there after a second
// is blocked, which is what this looks for. It yields rather than sleeps.
func scanGoroutinesGone() bool {
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if liveScanGoroutines() == 0 {
			return true
		}
		runtime.Gosched()
	}
	return liveScanGoroutines() == 0
}

// Every goroutine has returned when the scan returns, whether it answers
// no match, a match or an error. Not parallel, so that no other test's
// scan is running while goroutines and slots are counted.
func TestScanReturnsAfterEveryGoroutine(t *testing.T) {
	dir := newScanDir(t)
	for _, c := range []struct {
		name   string
		bucket string
		fail   func(string, string) error
	}{
		{"no match", "b-none", nil},
		{"a match", scanBucket(scanAcct(1), "app2", "env0"), nil},
		{"an error", "b-none", failAt("get", KeyIn(scanAcct(0), "app1", "env1"))},
	} {
		for run := 0; run < 10; run++ {
			probe := newScanProbe(dir)
			probe.latency = time.Millisecond
			probe.fail = c.fail
			_, _ = storeNamingBucket(context.Background(), strictProbe{probe}, c.bucket, "bab", "shop", "eu")
			probe.returned.Store(true)
			if n := probe.inflight.Load(); n != 0 {
				t.Fatalf("%s: %d requests still in flight after the scan returned", c.name, n)
			}
			if n := len(scanSlots); n != 0 {
				t.Fatalf("%s: %d scan slots still held after the scan returned", c.name, n)
			}
			if !scanGoroutinesGone() {
				t.Fatalf("%s: %d scan goroutines still live a second after the scan returned", c.name, liveScanGoroutines())
			}
			if n := probe.late.Load(); n != 0 {
				t.Fatalf("%s: %d requests made after the scan returned", c.name, n)
			}
		}
	}
}

// A scan runs on scanInFlight goroutines of its own at most, however many
// records it reads: they are queued, not each given a goroutine. Not
// parallel, so the goroutines counted are this scan's alone.
func TestScanGoroutinesAreBounded(t *testing.T) {
	dir := newTreeDir(t)
	writeScanTree(t, dir, 6, 20, 3)
	probe := newScanProbe(dir)
	var mu sync.Mutex
	most, calls := 0, 0
	probe.hold = func(context.Context, string, string) error {
		mu.Lock()
		defer mu.Unlock()
		if calls++; calls%20 == 0 {
			most = max(most, liveScanGoroutines())
		}
		return nil
	}
	taken, err := storeNamingBucket(context.Background(), strictProbe{probe}, "b-none", "bab", "shop", "eu")
	if err != nil || taken {
		t.Fatalf("scan = %v, %v, want not taken", taken, err)
	}
	if most == 0 || most > scanInFlight {
		t.Fatalf("scan goroutines at most %d while reading %d records, want 1 to %d", most, probe.count("get"), scanInFlight)
	}
	t.Logf("scan goroutines at most %d over %d requests", most, probe.total.Load())
}

// heldUntilCancelled is a probe hold that answers the requests pass lets
// through and keeps every other one in flight until the scan cancels it,
// so whatever pass lets decide does so while the rest are mid-request.
func heldUntilCancelled(pass func(op, key string) bool) func(context.Context, string, string) error {
	return func(ctx context.Context, op, key string) error {
		if pass(op, key) {
			return nil
		}
		<-ctx.Done()
		return ctx.Err()
	}
}

// onPathTo lets through the listings that lead to app p of account a, and
// the reads of every record of that app.
func onPathTo(a, p string) func(op, key string) bool {
	return func(op, key string) bool {
		switch op {
		case "dirs":
			return key == "apps/" || key == "apps/"+a+"/"
		case "list":
			return key == StoresPrefix(a, p)
		}
		return key == Key(a, p) || strings.HasPrefix(key, StoresPrefix(a, p))
	}
}

// either lets through what any of passes does.
func either(passes ...func(op, key string) bool) func(op, key string) bool {
	return func(op, key string) bool {
		for _, pass := range passes {
			if pass(op, key) {
				return true
			}
		}
		return false
	}
}

// concurrentRuns is how many times each concurrent case runs, each with
// fresh random latencies; -race runs them all.
const concurrentRuns = 25

// The three tests below keep requests in flight, holding scan slots, until
// their scan cancels them. They are not parallel with other tests, so the
// slots their deciding requests need are never all held by another test's
// requests that are waiting too: each scan here holds a handful at most.

// A match found while other requests are mid-flight refuses, cancels the
// rest and waits for them: never "not taken".
func TestScanConcurrentMatch(t *testing.T) {
	a := scanAcct(1)
	dir := newScanDir(t)
	for _, kind := range scanKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			for run := 0; run < concurrentRuns; run++ {
				probe := newScanProbe(dir)
				probe.latency = 2 * time.Millisecond
				probe.hold = heldUntilCancelled(onPathTo(a, "app2"))
				taken, err := storeNamingBucket(context.Background(), asKind(probe, kind), scanBucket(a, "app2", "env1"), "bab", "shop", "eu")
				if err != nil || !taken {
					t.Fatalf("run %d: scan = %v, %v, want the match", run, taken, err)
				}
				if n := probe.inflight.Load(); n != 0 {
					t.Fatalf("run %d: %d requests in flight after the scan returned", run, n)
				}
			}
		})
	}
}

// A match and an error found together refuse either way: whichever stops
// the scan first is its answer, and neither is "not taken". The error is
// a failed read, or one of the strict listing's own validation failures.
func TestScanMatchTogetherWithError(t *testing.T) {
	a := scanAcct(1)
	dir := newScanDir(t)
	for _, kind := range scanKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			for run := 0; run < concurrentRuns; run++ {
				probe := newScanProbe(dir)
				probe.latency = 2 * time.Millisecond
				probe.hold = heldUntilCancelled(onPathTo(a, "app2"))
				probe.fail = failAt("get", KeyIn(a, "app2", "env0"))
				taken, err := storeNamingBucket(context.Background(), asKind(probe, kind), scanBucket(a, "app2", "env1"), "bab", "shop", "eu")
				if taken == (err != nil) || (err != nil && !errors.Is(err, errInjected)) {
					t.Fatalf("run %d: scan = %v, %v, want the match or the injected error", run, taken, err)
				}
			}
		})
	}
	for name, f := range strictFailures() {
		t.Run("strict, "+name, func(t *testing.T) {
			t.Parallel()
			dir := newScanDir(t)
			f.prepare(t, dir)
			// The failure is in account scanAcct(2), the match in
			// scanAcct(0): both are let through, all else is held.
			m, bad := scanAcct(0), scanAcct(2)
			for run := 0; run < concurrentRuns; run++ {
				probe := newScanProbe(dir)
				probe.latency = 2 * time.Millisecond
				f.arm(probe)
				probe.hold = heldUntilCancelled(either(onPathTo(m, "app3"), onPathTo(bad, "app1"), onPathTo(bad, "app2")))
				taken, err := storeNamingBucket(context.Background(), strictProbe{probe}, scanBucket(m, "app3", "env1"), "bab", "shop", "eu")
				if taken == (err != nil) || (err != nil && !errors.Is(err, ErrStoreInventory)) {
					t.Fatalf("run %d: scan = %v, %v, want the match or ErrStoreInventory", run, taken, err)
				}
			}
		})
	}
}

// An error while other requests are mid-flight is the scan's answer: a
// failed read, a malformed listed key or an absent listed record.
func TestScanConcurrentError(t *testing.T) {
	a := scanAcct(1)
	dir := newScanDir(t)
	for _, kind := range scanKinds {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			for run := 0; run < concurrentRuns; run++ {
				probe := newScanProbe(dir)
				probe.latency = 2 * time.Millisecond
				probe.hold = heldUntilCancelled(onPathTo(a, "app2"))
				probe.fail = failAt("get", KeyIn(a, "app2", "env1"))
				taken, err := storeNamingBucket(context.Background(), asKind(probe, kind), "b-none", "bab", "shop", "eu")
				if !errors.Is(err, errInjected) || taken {
					t.Fatalf("run %d: scan = %v, %v, want the injected error", run, taken, err)
				}
			}
		})
	}
	for name, f := range strictFailures() {
		t.Run("strict, "+name, func(t *testing.T) {
			t.Parallel()
			dir := newScanDir(t)
			f.prepare(t, dir)
			bad := scanAcct(2)
			for run := 0; run < concurrentRuns; run++ {
				probe := newScanProbe(dir)
				probe.latency = 2 * time.Millisecond
				f.arm(probe)
				probe.hold = heldUntilCancelled(either(onPathTo(bad, "app1"), onPathTo(bad, "app2")))
				taken, err := storeNamingBucket(context.Background(), strictProbe{probe}, "b-none", "bab", "shop", "eu")
				if !errors.Is(err, ErrStoreInventory) || taken {
					t.Fatalf("run %d: scan = %v, %v, want ErrStoreInventory", run, taken, err)
				}
			}
		})
	}
}
