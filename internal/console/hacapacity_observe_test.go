package console

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awss3 "github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/carlosframework/platform/internal/boxid"
	"github.com/carlosframework/platform/internal/release"
)

type haDoer func(*http.Request) (*http.Response, error)

func (f haDoer) Do(r *http.Request) (*http.Response, error) { return f(r) }
func haS3(t *testing.T, do haDoer) *release.S3Store {
	t.Helper()
	return &release.S3Store{Bucket: "control-test", Client: awss3.New(awss3.Options{
		Region: "eu-west-1", BaseEndpoint: aws.String("https://s3.invalid"), UsePathStyle: true, HTTPClient: do,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "test", SecretAccessKey: "test"}, nil
		}),
	})}
}
func haResponse(r *http.Request, code int, body io.ReadCloser) *http.Response {
	return &http.Response{StatusCode: code, Header: make(http.Header), Body: body, Request: r}
}

type haXMLObject struct {
	Key          string
	LastModified *string `xml:",omitempty"`
}
type haXMLList struct {
	XMLName   xml.Name      `xml:"ListBucketResult"`
	Truncated bool          `xml:"IsTruncated"`
	Contents  []haXMLObject `xml:"Contents"`
}

func haListXML(objects []haXMLObject, truncated bool) string {
	b, _ := xml.Marshal(haXMLList{Truncated: truncated, Contents: objects})
	return string(b)
}

func TestHACapacityBudgetTransport(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		edges, status, old    int
		truncated, missingMod bool
		wantComplete          bool
	}{
		{name: "empty", wantComplete: true},
		{name: "200 edges", edges: 200, wantComplete: true},
		{name: "201 edges", edges: 201},
		{name: "200 recent status", status: 200, wantComplete: true},
		{name: "201 recent status", status: 201},
		{name: "old status do not consume cap", status: 2, old: 998, wantComplete: true},
		{name: "1000 old complete", old: 1000, wantComplete: true},
		{name: "1000 truncated", old: 1000, truncated: true},
		{name: "short truncated", old: 2, truncated: true},
		{name: "missing modification retained", status: 201, missingMod: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var lists, gets int
			recent := haTestNow.Format(time.RFC3339)
			old := haTestNow.Add(-24*time.Hour - time.Nanosecond).Format(time.RFC3339Nano)
			ds := haS3(t, func(r *http.Request) (*http.Response, error) {
				var body string
				if r.URL.Query().Get("list-type") == "2" {
					lists++
					q := r.URL.Query()
					if q.Get("continuation-token") != "" || q.Get("start-after") != "" {
						t.Error("unexpected pagination")
					}
					var objects []haXMLObject
					switch q.Get("prefix") {
					case edgesFilePrefix:
						if q.Get("max-keys") != "201" {
							t.Errorf("edges max-keys=%s", q.Get("max-keys"))
						}
						for i := 0; i < tc.edges; i++ {
							objects = append(objects, haXMLObject{Key: fmt.Sprintf("control/edges/box-%03d.json", i)})
						}
						body = haListXML(objects, false)
					case haStatusPrefix:
						if q.Get("max-keys") != "1000" {
							t.Errorf("status max-keys=%s", q.Get("max-keys"))
						}
						for i := 0; i < tc.old; i++ {
							objects = append(objects, haXMLObject{Key: fmt.Sprintf("status/boxes/old-%03d.json", i), LastModified: &old})
						}
						for i := 0; i < tc.status; i++ {
							var mod *string
							if !tc.missingMod {
								mod = &recent
							}
							objects = append(objects, haXMLObject{Key: fmt.Sprintf("status/boxes/live-%03d.json", i), LastModified: mod})
						}
						body = haListXML(objects, tc.truncated)
					default:
						t.Fatalf("unexpected list %s", q.Get("prefix"))
					}
				} else {
					gets++
					key := strings.TrimPrefix(r.URL.Path, "/control-test/")
					if strings.Contains(key, "old-") {
						t.Fatal("GET for old report")
					}
					if strings.HasPrefix(key, edgesFilePrefix) {
						body = `{"v":1,"capabilities":[]}`
					} else {
						ref, _ := haRef(key, haStatusPrefix)
						body = fmt.Sprintf(`{"label":%q,"generated_at":"2026-11-04T12:00:00Z"}`, ref)
					}
				}
				return haResponse(r, 200, io.NopCloser(strings.NewReader(body))), nil
			})
			o := newHAObserver(haConfig(t), newHACapacityStore(ds, ""), boxid.Verifier{}, haTestFP)
			obs := haObserve(t, o)
			if got := obs.Regional("ie", haTestNow).Complete; got != tc.wantComplete {
				t.Fatalf("complete=%v unavailable=%s", got, obs.unavailable)
			}
			wantLists := 2
			if tc.edges > 200 {
				wantLists = 1
			}
			if lists != wantLists {
				t.Fatalf("LISTs=%d want=%d", lists, wantLists)
			}
			wantGets := 0
			if tc.wantComplete {
				wantGets = tc.edges + tc.status
			}
			if gets != wantGets {
				t.Fatalf("GETs=%d want=%d", gets, wantGets)
			}
		})
	}
}
func TestHACapacityBudgetMissingModAndHorizon(t *testing.T) {
	old := haTestNow.Add(-24*time.Hour - time.Nanosecond).Format(time.RFC3339Nano)
	exact := haTestNow.Add(-24 * time.Hour).Format(time.RFC3339Nano)
	var gets []string
	s := haS3(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("list-type") == "2" {
			body := haListXML(nil, false)
			if r.URL.Query().Get("prefix") == haStatusPrefix {
				body = haListXML([]haXMLObject{{Key: haStatusPrefix + "old.json", LastModified: &old}, {Key: haStatusPrefix + "exact.json", LastModified: &exact}, {Key: haStatusPrefix + "missing.json"}}, false)
			}
			return haResponse(r, 200, io.NopCloser(strings.NewReader(body))), nil
		}
		key := strings.TrimPrefix(r.URL.Path, "/control-test/")
		gets = append(gets, key)
		ref, _ := haRef(key, haStatusPrefix)
		return haResponse(r, 200, io.NopCloser(strings.NewReader(fmt.Sprintf(`{"label":%q}`, ref)))), nil
	})
	haObserve(t, newHAObserver(haConfig(t), newHACapacityStore(s, ""), boxid.Verifier{}, haTestFP))
	if len(gets) != 2 || gets[0] != haStatusPrefix+"exact.json" || gets[1] != haStatusPrefix+"missing.json" {
		t.Fatalf("horizon GETs %v", gets)
	}
}
func TestHACapacityBudgetOneWireAttempt(t *testing.T) {
	for _, operation := range []string{"edges-list", "status-list", "get"} {
		t.Run(operation, func(t *testing.T) {
			calls := 0
			s := haS3(t, func(r *http.Request) (*http.Response, error) {
				calls++
				return haResponse(r, 503, io.NopCloser(strings.NewReader(`<Error><Code>SlowDown</Code><Message>test</Message></Error>`))), nil
			})
			original := s.Client.Options().Retryer
			limited := newHACapacityStore(s, "").(*haCapacityStore)
			var err error
			switch operation {
			case "edges-list":
				_, err = limited.ListPage(context.Background(), edgesFilePrefix, "", 201)
			case "status-list":
				_, _, err = limited.haListStatus(context.Background())
			case "get":
				_, _, err = limited.Get(context.Background(), edgesFilePrefix+"leo.json")
			}
			if err == nil || calls != 1 {
				t.Fatalf("calls=%d err=%v", calls, err)
			}
			if s.Client.Options().Retryer != original || s.Client == limited.s3.Client {
				t.Fatal("changed shared client")
			}
		})
	}
}

type haBodyCounter struct {
	remaining, read int
	closed          bool
}

func (b *haBodyCounter) Read(p []byte) (int, error) {
	if b.remaining == 0 {
		return 0, io.EOF
	}
	n := len(p)
	if n > b.remaining {
		n = b.remaining
	}
	for i := 0; i < n; i++ {
		p[i] = ' '
	}
	b.read += n
	b.remaining -= n
	return n, nil
}
func (b *haBodyCounter) Close() error { b.closed = true; return nil }
func TestHACapacityBudgetBodyTransportCaps(t *testing.T) {
	for _, key := range []string{edgesFilePrefix + "leo.json", haStatusPrefix + "leo.json", boxid.Key("leo")} {
		limit := haCapacityBodyLimit
		if strings.HasPrefix(key, boxid.Prefix) {
			limit = haCapacityIdentityLimit
		}
		for _, extra := range []int{0, 1, 100000} {
			t.Run(fmt.Sprintf("%s/%d", key, extra), func(t *testing.T) {
				counter := &haBodyCounter{remaining: limit + extra}
				s := haS3(t, func(r *http.Request) (*http.Response, error) { return haResponse(r, 200, counter), nil })
				_, _, err := newHACapacityStore(s, "").Get(context.Background(), key)
				if (err == nil) != (extra == 0) {
					t.Fatalf("size=%d err=%v", limit+extra, err)
				}
				if counter.read > limit+1 || !counter.closed {
					t.Fatalf("transport read=%d closed=%v", counter.read, counter.closed)
				}
			})
		}
	}
}
func TestHACapacityBudgetActualReads(t *testing.T) {
	o, local, _ := haFixture(t)
	gets := map[string]int{}
	lists := map[string]int{}
	s := haS3(t, func(r *http.Request) (*http.Response, error) {
		if r.URL.Query().Get("list-type") == "2" {
			prefix := r.URL.Query().Get("prefix")
			lists[prefix]++
			now := haTestNow.Format(time.RFC3339)
			return haResponse(r, 200, io.NopCloser(strings.NewReader(haListXML([]haXMLObject{{Key: prefix + "leo.json", LastModified: &now}}, false)))), nil
		}
		key := strings.TrimPrefix(r.URL.Path, "/control-test/")
		gets[key]++
		b, _, err := local.Get(r.Context(), key)
		if err != nil {
			t.Fatal(err)
		}
		return haResponse(r, 200, io.NopCloser(strings.NewReader(string(b)))), nil
	})
	o.store = newHACapacityStore(s, "")
	obs := haObserve(t, o)
	if d := obs.Decide("ie", "hapair", haTestNow); d.Kind != HACapacityAllow {
		t.Fatalf("transport fixture: %+v %+v", d, obs.Blockers("ie", haTestNow))
	}
	if len(lists) != 2 || lists[edgesFilePrefix] != 1 || lists[haStatusPrefix] != 1 || len(gets) != 3 {
		t.Fatalf("lists=%v gets=%v", lists, gets)
	}
	for key, n := range gets {
		if n != 1 {
			t.Fatalf("%s fetched %d times", key, n)
		}
	}
	for i := 0; i < 100; i++ {
		obs.Decide("ie", "hapair", haTestNow)
		obs.Regional("ie", haTestNow)
	}
	if len(gets) != 3 || gets[boxid.Key("leo")] != 1 {
		t.Fatal("request path reloaded")
	}
}
func TestHACapacityBudgetDirectory(t *testing.T) {
	root := t.TempDir()
	s := release.NewDirStore(root)
	for i := 0; i < 202; i++ {
		key := fmt.Sprintf("status/boxes/old-%03d.json", i)
		haPut(t, s, key, []byte("malformed old report"))
		at := haTestNow.Add(-25 * time.Hour)
		if err := os.Chtimes(filepath.Join(root, key), at, at); err != nil {
			t.Fatal(err)
		}
	}
	haPut(t, s, haStatusPrefix+"live.json", []byte(`{"label":"live"}`))
	o := newHAObserver(haConfig(t), newHACapacityStore(s, root), boxid.Verifier{}, haTestFP)
	if obs := haObserve(t, o); !obs.Regional("ie", haTestNow).Complete {
		t.Fatalf("old directory reports: %s", obs.unavailable)
	}
	for i := 202; i < 1001; i++ {
		haPut(t, s, fmt.Sprintf("status/boxes/old-%03d.json", i), []byte(`{}`))
	}
	if obs := haObserve(t, o); obs.Regional("ie", haTestNow).Complete {
		t.Fatal("directory raw cap ignored")
	}
}

// haTestClock advances deadlines separately from scheduled ticks, so a missed
// scheduler wakeup cannot accidentally refresh an expired observation.
type haTestClock struct {
	mu        sync.Mutex
	now       time.Time
	tick      chan time.Time
	deadlines []haTestDeadline
}
type haTestDeadline struct {
	at     time.Time
	cancel context.CancelFunc
}

func newHATestClock() *haTestClock {
	return &haTestClock{now: haTestNow, tick: make(chan time.Time, 1)}
}
func (c *haTestClock) Now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *haTestClock) Ticker(d time.Duration) (<-chan time.Time, func()) {
	if d != 60*time.Second {
		panic("wrong interval")
	}
	return c.tick, func() {}
}
func (c *haTestClock) Timeout(parent context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if d != 45*time.Second {
		panic("wrong timeout")
	}
	ctx, cancel := context.WithCancel(parent)
	c.mu.Lock()
	c.deadlines = append(c.deadlines, haTestDeadline{c.now.Add(d), cancel})
	c.mu.Unlock()
	return ctx, cancel
}
func (c *haTestClock) advance(d time.Duration, tick bool) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	now := c.now
	var cancels []context.CancelFunc
	var keep []haTestDeadline
	for _, deadline := range c.deadlines {
		if !deadline.at.After(now) {
			cancels = append(cancels, deadline.cancel)
		} else {
			keep = append(keep, deadline)
		}
	}
	c.deadlines = keep
	c.mu.Unlock()
	for _, cancel := range cancels {
		cancel()
	}
	if tick {
		c.tick <- now
	}
}

type haControlledStore struct {
	release.Store
	metadata       haMetadataLister
	listCalls      atomic.Int64
	statusCalls    atomic.Int64
	blockAt        int64
	block, entered chan struct{}
	failAt         int64
}

func (s *haControlledStore) ListPage(ctx context.Context, prefix, after string, limit int) ([]string, error) {
	n := s.listCalls.Add(1)
	if n == s.blockAt {
		close(s.entered)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.block:
		}
	}
	if n == s.failAt {
		return nil, errHACapacity
	}
	return s.Store.(release.PageLister).ListPage(ctx, prefix, after, limit)
}
func (s *haControlledStore) haListStatus(ctx context.Context) ([]haObject, bool, error) {
	s.statusCalls.Add(1)
	return s.metadata.haListStatus(ctx)
}
func haWait(t *testing.T, condition func() bool) {
	t.Helper()
	end := time.Now().Add(5 * time.Second)
	for !condition() {
		if time.Now().After(end) {
			t.Fatal("condition timed out")
		}
		time.Sleep(time.Millisecond)
	}
}
func haAwait(t *testing.T, ch <-chan struct{}) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(5 * time.Second):
		t.Fatal("channel timed out")
	}
}
func haRunner(t *testing.T, o *haObserver, blockAt, failAt int64) (*haTestClock, *haControlledStore, context.CancelFunc, <-chan struct{}) {
	t.Helper()
	clock := newHATestClock()
	o.clock = clock
	store := &haControlledStore{Store: o.store, metadata: o.store.(haMetadataLister), blockAt: blockAt, failAt: failAt, block: make(chan struct{}), entered: make(chan struct{})}
	o.store = store
	ctx, cancel := context.WithCancel(context.Background())
	done := o.start(ctx)
	t.Cleanup(func() { cancel(); haAwait(t, done) })
	return clock, store, cancel, done
}
func TestHACapacityRunner(t *testing.T) {
	o, _, _ := haFixture(t)
	clock, store, cancel, done := haRunner(t, o, 2, 0)
	s := &Server{}
	s.haCapacity.Store(o)
	haWait(t, func() bool {
		obs, ok := s.HACapacity()
		return ok && obs.Decide("ie", "hapair", clock.Now()).Kind == HACapacityAllow
	})
	first, _ := s.HACapacity()
	// Idempotence includes a second caller carrying an already canceled context.
	canceled, stop := context.WithCancel(context.Background())
	stop()
	if again := o.start(canceled); again != done {
		t.Fatal("second loop")
	}
	clock.advance(60*time.Second, true)
	haAwait(t, store.entered)
	clock.advance(time.Nanosecond, false)
	var wg sync.WaitGroup
	for i := 0; i < 50; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			obs, ok := s.HACapacity()
			if !ok || obs != first || obs.Decide("ie", "hapair", clock.Now()).Kind != HACapacityAllow {
				t.Error("in-flight pass lost prior generation")
			}
		}()
	}
	wg.Wait()
	if store.listCalls.Load() != 2 {
		t.Fatalf("reader started a pass: %d", store.listCalls.Load())
	}
	// A timed-out successor replaces success before its 120-second expiry.
	clock.advance(45*time.Second, false)
	haWait(t, func() bool { obs, ok := s.HACapacity(); return obs != first && !ok })
	if obs, _ := s.HACapacity(); obs.Decide("ie", "hapair", clock.Now()).Kind != HACapacityUnknown {
		t.Fatal("timeout retained success")
	}
	cancel()
	haAwait(t, done)
	before := store.listCalls.Load()
	clock.advance(time.Minute, true)
	time.Sleep(5 * time.Millisecond)
	if store.listCalls.Load() != before {
		t.Fatal("shutdown left runner alive")
	}
}
func TestHACapacityRunnerErrorReplacesSuccess(t *testing.T) {
	o, _, _ := haFixture(t)
	clock, store, _, _ := haRunner(t, o, 0, 2)
	haWait(t, func() bool { return o.current.Load() != nil })
	first := o.current.Load()
	clock.advance(time.Minute, true)
	haWait(t, func() bool { return o.current.Load() != first })
	if obs := o.current.Load(); obs.available(clock.Now()) || obs.Decide("ie", "hapair", clock.Now()).Kind != HACapacityUnknown {
		t.Fatal("error retained success")
	}
	if store.listCalls.Load() != 2 {
		t.Fatal("error retried")
	}
	clock.advance(time.Minute, true)
	haWait(t, func() bool { return o.current.Load().available(clock.Now()) })
	if store.listCalls.Load() != 3 {
		t.Fatal("recovery off schedule")
	}
}
func TestHACapacityRunnerMissedTickAndProducerAging(t *testing.T) {
	for _, producer := range []string{"edges", "status", "neither"} {
		t.Run(producer, func(t *testing.T) {
			o, s, _ := haFixture(t)
			if producer == "edges" {
				haPut(t, s, edgesFilePrefix+"leo.json", haEdit(t, haGolden(t), func(m map[string]any) { m["generation"] = haTestNow.Add(-14 * time.Minute).Format(time.RFC3339) }))
			}
			if producer == "status" {
				raw, _, _ := s.Get(context.Background(), haStatusPrefix+"leo.json")
				haPut(t, s, haStatusPrefix+"leo.json", haEdit(t, raw, func(m map[string]any) { m["generated_at"] = haTestNow.Add(-14 * time.Minute).Format(time.RFC3339) }))
			}
			clock, _, _, _ := haRunner(t, o, 0, 0)
			haWait(t, func() bool { return o.current.Load() != nil })
			obs := o.current.Load()
			if d := obs.Decide("ie", "hapair", clock.Now()); d.Kind != HACapacityAllow {
				t.Fatalf("initial: %+v", d)
			}
			clock.advance(60*time.Second, false)
			if d := obs.Decide("ie", "hapair", clock.Now()); d.Kind != HACapacityAllow {
				t.Fatalf("exact producer age: %+v", d)
			}
			clock.advance(time.Nanosecond, false)
			want := HACapacityCompleteZero
			if producer == "neither" {
				want = HACapacityAllow
			}
			if d := obs.Decide("ie", "hapair", clock.Now()); d.Kind != want {
				t.Fatalf("producer aged: %+v", d)
			}
			clock.advance(60*time.Second-time.Nanosecond, false)
			if o.current.Load() != obs {
				t.Fatal("missed tick loaded")
			}
			if d := obs.Decide("ie", "hapair", clock.Now()); d.Kind != HACapacityUnknown {
				t.Fatalf("expiry: %+v", d)
			}
		})
	}
}
func TestHACapacityRunnerHourlyBudget(t *testing.T) {
	root := t.TempDir()
	local := release.NewDirStore(root)
	o := newHAObserver(haConfig(t), newHACapacityStore(local, root), boxid.Verifier{}, haTestFP)
	clock, store, _, _ := haRunner(t, o, 0, 0)
	haWait(t, func() bool { return o.current.Load() != nil })
	if store.listCalls.Load() != 1 || store.statusCalls.Load() != 1 {
		t.Fatal("initial pass did not cost two LISTs")
	}
	for i := 1; i <= 60; i++ {
		previous := o.current.Load()
		clock.advance(time.Minute, true)
		haWait(t, func() bool { return o.current.Load() != previous })
	}
	if store.listCalls.Load() != 61 || store.statusCalls.Load() != 61 {
		t.Fatalf("initial + 60: edges=%d status=%d", store.listCalls.Load(), store.statusCalls.Load())
	}
}
func TestHACapacityStartup(t *testing.T) {
	root := t.TempDir()
	local := release.NewDirStore(root)
	fx := newConsoleFixtureWith(t, consoleFixtureOptions{Releases: local, Tweak: func(c *Config) {
		c.HARegions = []string{"ie"}
		c.HomeRegion = "ie"
		c.HACapacityConfig = haTestConfig
		c.HACapacityDirectory = root
		c.AWSAccount = moveTestAccount
		c.SecretsPub = testKeyPub
	}})
	if fx.srv.haCapacity.Load() != nil {
		t.Fatal("NewServer started observer")
	}
	if _, ok := fx.srv.HACapacity(); ok {
		t.Fatal("before first pass available")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := fx.srv.StartHACapacityObservation(ctx)
	if fx.srv.StartHACapacityObservation(ctx) != done {
		t.Fatal("second start")
	}
	haWait(t, func() bool { _, ok := fx.srv.HACapacity(); return ok })
	cancel()
	haAwait(t, done)
	invalid := &Server{cfg: Config{HARegions: []string{"ie"}, HomeRegion: "ie"}}
	done = invalid.StartHACapacityObservation(context.Background())
	haAwait(t, done)
	if _, ok := invalid.HACapacity(); ok {
		t.Fatal("invalid config available")
	}
}
func TestHACapacityUnknownUnsupportedStore(t *testing.T) {
	local := release.NewDirStore(t.TempDir())
	// Hiding optional interfaces must not invoke the unbounded List fallback.
	hidden := struct{ release.Store }{local}
	o := newHAObserver(haConfig(t), hidden, boxid.Verifier{}, haTestFP)
	if obs := haObserve(t, o); obs.available(haTestNow) {
		t.Fatal("unsupported store available")
	}
}

func TestHACapacityDirectoryIgnoresScratch(t *testing.T) {
	o, _, _ := haFixture(t)
	adapter := o.store.(*haCapacityStore)
	for _, prefix := range []string{edgesFilePrefix, haStatusPrefix} {
		dir := filepath.Join(adapter.directory, filepath.FromSlash(prefix))
		if err := os.WriteFile(filepath.Join(dir, "leo.json.tmp"), []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, ".carlos-write-test"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".carlos-write-test", "partial.json"), []byte("partial"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "subdirectory"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if obs := haObserve(t, o); obs.Decide("ie", "hapair", haTestNow).Kind != HACapacityAllow {
		t.Fatalf("scratch poisoned observation: %s %+v", obs.unavailable, obs.Blockers("ie", haTestNow))
	}
}

// The runner writes logs from another goroutine.
type haLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *haLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}
func (b *haLogBuffer) String() string { b.mu.Lock(); defer b.mu.Unlock(); return b.buf.String() }

func TestHACapacityRunnerUnboundTransitions(t *testing.T) {
	o, store, signer := haFixture(t)
	// Keep the configured binding immutable while the runner is active.
	delete(o.config.FixedBoxes, "leo")
	var logs haLogBuffer
	prior := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prior) })
	clock, _, cancel, done := haRunner(t, o, 0, 3)
	haWait(t, func() bool { return strings.Count(logs.String(), "code=C11") == 1 })
	next := func(sequence uint64) {
		clock.advance(time.Minute, true)
		haWait(t, func() bool {
			obs := o.current.Load()
			return obs != nil && o.sequence.Load() >= sequence && obs.started.Equal(clock.Now())
		})
	}
	next(2) // Still unbound.
	next(3) // Failed LIST does not establish a state change.
	next(4) // Still unbound after recovery.
	_, wrong := signer.Record(t, "leo", "999988887777", "eu-west-1", "i-0123456789abcdef0")
	haPut(t, store, boxid.Key("leo"), wrong)
	next(5)
	haWait(t, func() bool { return strings.Count(logs.String(), "code=C11") == 2 })
	next(6) // Still excluded, but no longer unbound.
	_, valid := signer.Record(t, "leo", moveTestAccount, "eu-west-1", "i-0123456789abcdef0")
	haPut(t, store, boxid.Key("leo"), valid)
	next(7)
	haWait(t, func() bool { return strings.Count(logs.String(), "code=C11") == 3 })
	cancel()
	haAwait(t, done)
	got := logs.String()
	if strings.Count(got, "code=C11") != 3 || strings.Count(got, "state=enter") != 2 || strings.Count(got, "state=leave") != 1 || strings.Count(got, haUnboundCopy) != 2 {
		t.Fatalf("unexpected transitions: %s", got)
	}
}

func TestHACapacityS3ScratchKeysRemainUnknown(t *testing.T) {
	for _, prefix := range []string{edgesFilePrefix, haStatusPrefix} {
		for _, name := range []string{"leo.json.tmp", "subdirectory/leo.json"} {
			t.Run(prefix+name, func(t *testing.T) {
				store := haS3(t, func(r *http.Request) (*http.Response, error) {
					if r.URL.Query().Get("list-type") != "2" {
						t.Fatal("unexpected body read")
					}
					var objects []haXMLObject
					if r.URL.Query().Get("prefix") == prefix {
						at := haTestNow.Format(time.RFC3339)
						objects = []haXMLObject{{Key: prefix + name, LastModified: &at}}
					}
					return haResponse(r, 200, io.NopCloser(strings.NewReader(haListXML(objects, false)))), nil
				})
				o := newHAObserver(haConfig(t), newHACapacityStore(store, ""), boxid.Verifier{}, haTestFP)
				obs := haObserve(t, o)
				for _, region := range o.config.universe {
					if d := obs.Decide(region, "hapair", haTestNow); d.Kind != HACapacityUnknown {
						t.Fatalf("%s: %+v", region, d)
					}
				}
			})
		}
	}
}
