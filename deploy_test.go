package main

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestResolveDeployChannel(t *testing.T) {
	recs := []apiInstanceRecord{
		{Host: "a.test", Channel: "canary/dev"},
		{Host: "b.test", Channel: "canary/dev"},
	}
	ch, hosts, err := resolveDeployChannel(recs, "")
	if err != nil || ch != "canary/dev" || len(hosts) != 2 {
		t.Fatalf("%q %v %v", ch, hosts, err)
	}
	recs[1].Channel = "edge"
	if _, _, err := resolveDeployChannel(recs, ""); err == nil {
		t.Fatal("two channels with no -channel/-host must error")
	}
	ch, hosts, err = resolveDeployChannel(recs, "b.test")
	if err != nil || ch != "edge" || len(hosts) != 1 || hosts[0] != "b.test" {
		t.Fatalf("host-scoped: %q %v %v", ch, hosts, err)
	}
	if _, _, err := resolveDeployChannel(nil, ""); err == nil {
		t.Fatal("no instances must error (hint: carlos instances create)")
	}
}

// TestFilterChannelHosts pins the -channel+-host validation fix (task-9
// review, finding 3): a -host that names no instance at all must error —
// not silently produce zero hosts, which would let deploy ship and promote
// against a typo'd host and only then shrug "no instance follows <channel>",
// blaming the channel and never naming the host. A host that DOES exist but
// simply isn't on the requested channel is not an error (the caller may be
// pointing a channel at a host for the first time).
func TestFilterChannelHosts(t *testing.T) {
	recs := []apiInstanceRecord{
		{Host: "a.test", Channel: "edge"},
		{Host: "b.test", Channel: "beta"},
	}
	hosts, err := filterChannelHosts(recs, "edge", "")
	if err != nil || len(hosts) != 1 || hosts[0] != "a.test" {
		t.Fatalf("unscoped: %v %v", hosts, err)
	}
	hosts, err = filterChannelHosts(recs, "edge", "a.test")
	if err != nil || len(hosts) != 1 || hosts[0] != "a.test" {
		t.Fatalf("host-scoped, matching channel: %v %v", hosts, err)
	}
	hosts, err = filterChannelHosts(recs, "edge", "b.test")
	if err != nil {
		t.Fatalf("an existing host on a different channel must not error: %v", err)
	}
	if len(hosts) != 0 {
		t.Fatalf("b.test follows beta, not edge — must not appear: %v", hosts)
	}
	if _, err := filterChannelHosts(recs, "edge", "typo.test"); err == nil {
		t.Fatal("a -host naming no instance at all must error")
	} else if !strings.Contains(err.Error(), "typo.test") {
		t.Fatalf("error must name the offending host: %v", err)
	}
}

// TestStaticDeployHosts pins the no-instance refusal (issue #112): a static
// site has no instance records to resolve a host from, so -host is required —
// and required BEFORE ship and promote run, since afterwards the only honest
// report left is "promoted, nothing to watch".
func TestStaticDeployHosts(t *testing.T) {
	hosts, err := staticDeployHosts("carlosframework.com")
	if err != nil || len(hosts) != 1 || hosts[0] != "carlosframework.com" {
		t.Fatalf("with -host: %v %v", hosts, err)
	}
	_, err = staticDeployHosts("")
	if err == nil {
		t.Fatal("an app with no instances and no -host must be refused")
	}
	for _, want := range []string{
		"no instance records",
		"-host carlosframework.com",
		"carlos instances create",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal must mention %q:\n%s", want, err)
		}
	}
}

// TestStaticDeployChannel: one channel resolves silently; zero and several
// are both refused, naming what was found and the flag that settles it.
func TestStaticDeployChannel(t *testing.T) {
	ch, err := staticDeployChannel([]apiChannel{{Channel: "canary/site"}})
	if err != nil || ch != "canary/site" {
		t.Fatalf("single channel: %q %v", ch, err)
	}
	_, err = staticDeployChannel(nil)
	if err == nil || !strings.Contains(err.Error(), "-channel") {
		t.Fatalf("no channels must be refused, asking for -channel: %v", err)
	}
	_, err = staticDeployChannel([]apiChannel{{Channel: "stable"}, {Channel: "canary/site"}})
	if err == nil {
		t.Fatal("several channels with no instances must be refused")
	}
	for _, want := range []string{"-channel", "canary/site, stable"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("refusal must mention %q (sorted, both listed):\n%s", want, err)
		}
	}
}

// TestStaticWatchFloorOutlastsOneRecheck: the watch's floor for a static
// deploy must exceed one whole edge recheck window, or a deploy that was
// always going to land times out "honestly" while the edge is still trusting
// its cached pointer. The probe's cache-bust does not help here — it defeats
// the edge's HTTP response cache, not the static handler's trust window.
func TestStaticWatchFloorOutlastsOneRecheck(t *testing.T) {
	if staticWatchFloor <= staticRecheckWindow {
		t.Fatalf("staticWatchFloor %s must exceed the recheck window %s", staticWatchFloor, staticRecheckWindow)
	}
	if defaultDeployTimeout < staticWatchFloor {
		t.Logf("default timeout %s is below the static floor %s — the floor is what a static deploy gets",
			defaultDeployTimeout, staticWatchFloor)
	}
}

func TestWatchVersionSucceedsWhenHeaderMatches(t *testing.T) {
	var mu sync.Mutex
	ver := "old1234"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		w.Header().Set("X-Carlos-Version", ver)
		mu.Unlock()
		w.WriteHeader(http.StatusOK) // the 200 path this test pins stays unchanged
	}))
	defer srv.Close()
	go func() { time.Sleep(30 * time.Millisecond); mu.Lock(); ver = "new5678"; mu.Unlock() }()
	var out bytes.Buffer
	err := watchVersion(&out, []watchTarget{{Host: "x.test", Origin: srv.URL}}, "new5678",
		2*time.Second, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "x.test") {
		t.Fatalf("live line missing: %q", out.String())
	}
}

func TestWatchVersionTimeoutDiagnostics(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Carlos-Version", "old1234")
	}))
	defer srv.Close()
	var out bytes.Buffer
	err := watchVersion(&out, []watchTarget{{Host: "x.test", Origin: srv.URL}}, "new5678",
		50*time.Millisecond, 10*time.Millisecond)
	if err == nil {
		t.Fatal("must time out")
	}
	if !strings.Contains(err.Error(), "old1234") {
		t.Fatalf("diagnostic must name the version still serving: %v", err)
	}
}

// TestWatchVersionMatchingHeaderNon2xxNotLive pins the fix: the edge stamps
// X-Carlos-Version before proxying, so a tenant that dies on boot can answer
// with the new version header attached to a 502. Matching the header alone
// used to report that as "live" and exit 0 on a crash-looping deploy — the
// success arm must gate on status too.
func TestWatchVersionMatchingHeaderNon2xxNotLive(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Carlos-Version", "new5678")
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer srv.Close()
	var out bytes.Buffer
	err := watchVersion(&out, []watchTarget{{Host: "x.test", Origin: srv.URL}}, "new5678",
		50*time.Millisecond, 10*time.Millisecond)
	if err == nil {
		t.Fatal("a 502 carrying the new version header must NOT be reported live")
	}
	if strings.Contains(out.String(), "live") {
		t.Fatalf("must not print live: %q", out.String())
	}
	if !strings.Contains(err.Error(), "serving new5678 but HTTP 502") {
		t.Fatalf("diagnostic must name the version and the failing status: %v", err)
	}
}

// TestWatchVersionNoHeaderDiagnostic: 2xx with no header is the ONE shape
// that really means "this edge predates X-Carlos-Version" — something is
// being served here, it just isn't stamped.
func TestWatchVersionNoHeaderDiagnostic(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	var out bytes.Buffer
	err := watchVersion(&out, []watchTarget{{Host: "x.test", Origin: srv.URL}}, "new5678",
		50*time.Millisecond, 10*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "no X-Carlos-Version") {
		t.Fatalf("old-edge diagnostic: %v", err)
	}
}

// TestWatchVersionNonOKNoHeaderDiagnostic pins the split (review finding 2):
// an activator 503 (wake failed) and a 404 (route not minted yet) also arrive
// with no X-Carlos-Version, and calling those "the edge predates this
// feature — the hourly pass will adopt it" sends the operator off to wait an
// hour for a pass that cannot help. A non-2xx must name its status code and
// the two things that actually produce it.
func TestWatchVersionNonOKNoHeaderDiagnostic(t *testing.T) {
	for _, code := range []int{http.StatusServiceUnavailable, http.StatusNotFound} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
		}))
		var out bytes.Buffer
		err := watchVersion(&out, []watchTarget{{Host: "x.test", Origin: srv.URL}}, "new5678",
			50*time.Millisecond, 10*time.Millisecond)
		srv.Close()
		if err == nil {
			t.Fatalf("HTTP %d: must time out", code)
		}
		if !strings.Contains(err.Error(), fmt.Sprintf("not serving (HTTP %d)", code)) {
			t.Fatalf("HTTP %d diagnostic must name the status: %v", code, err)
		}
		if strings.Contains(err.Error(), "predates this feature") {
			t.Fatalf("HTTP %d must not be reported as an old edge: %v", code, err)
		}
	}
}

// TestWatchVersionSweepsTargetsConcurrently pins the concurrency fix: with N
// targets, a single tick must probe them all in parallel, not one after
// another. Each origin bumps a counter shared across all three servers on
// entry and drops it on exit, tracking the high-water mark: sequential
// probing can never push that mark above 1, while true concurrency pushes it
// to len(targets). Asserting on the high-water mark rather than a wall-clock
// budget means CI scheduler noise can slow the run down without flaking the
// test — only true sequential probing can fail it. The 100ms sleep just
// needs to be long enough that three goroutines' Gets overlap inside it.
func TestWatchVersionSweepsTargetsConcurrently(t *testing.T) {
	const delay = 100 * time.Millisecond
	var inFlight atomic.Int64
	var maxInFlight atomic.Int64
	newSrv := func() *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := inFlight.Add(1)
			for {
				cur := maxInFlight.Load()
				if n <= cur || maxInFlight.CompareAndSwap(cur, n) {
					break
				}
			}
			time.Sleep(delay)
			inFlight.Add(-1)
			w.Header().Set("X-Carlos-Version", "new5678")
		}))
	}
	srvs := []*httptest.Server{newSrv(), newSrv(), newSrv()}
	defer func() {
		for _, s := range srvs {
			s.Close()
		}
	}()
	targets := make([]watchTarget, len(srvs))
	for i, s := range srvs {
		targets[i] = watchTarget{Host: fmt.Sprintf("h%d.test", i), Origin: s.URL}
	}
	var out bytes.Buffer
	err := watchVersion(&out, targets, "new5678", 5*time.Second, 10*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if got := maxInFlight.Load(); got != int64(len(targets)) {
		t.Fatalf("max in-flight = %d, want %d — targets were probed sequentially, not concurrently", got, len(targets))
	}
	for _, target := range targets {
		if !strings.Contains(out.String(), target.Host) {
			t.Fatalf("live line missing for %s: %q", target.Host, out.String())
		}
	}
}

// TestWatchVersionCacheBustsEveryPoll pins the fix for the edge's up-to-5min
// cache TTL on X-Carlos-Version (internal/edge/edge.go, versionHeader): a
// watch with no cache-bust could poll the same cached response for the whole
// default 120s timeout and false-FAIL a deploy that already converged. Every
// poll must carry a query parameter that differs from the previous one, so
// the edge cache never serves a stale hit back to the watch.
func TestWatchVersionCacheBustsEveryPoll(t *testing.T) {
	var mu sync.Mutex
	var queries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.URL.RawQuery)
		mu.Unlock()
		w.Header().Set("X-Carlos-Version", "old1234")
	}))
	defer srv.Close()
	var out bytes.Buffer
	_ = watchVersion(&out, []watchTarget{{Host: "x.test", Origin: srv.URL}}, "new5678",
		35*time.Millisecond, 10*time.Millisecond)

	mu.Lock()
	defer mu.Unlock()
	if len(queries) < 2 {
		t.Fatalf("expected multiple polls against a version that never matches, got %d: %v", len(queries), queries)
	}
	for _, q := range queries {
		if q == "" {
			t.Fatalf("poll missing cache-bust query param: %v", queries)
		}
	}
	if queries[0] == queries[1] {
		t.Fatalf("cache-bust param did not vary between polls: %v", queries)
	}
}
