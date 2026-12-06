package edge

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/pageindex"
)

// The road to the public bind (prebind.go; v0.47.0 rollback, #421; hotfix
// round 1 rulings H1-H5).

// H1: while the page cache opens, an instance never uses the LRU, in either
// direction: two cacheable answers both reach the app and nothing is
// stored. Once the index is published the opening state ends, and an
// instance without a mark uses the LRU again.
func TestPageCacheOpeningKeepsInstancesOffTheLRU(t *testing.T) {
	const host = "opening.example.com"
	var mu sync.Mutex
	hits := 0
	e, _ := purgeEdge(t, host, false, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits++
		mu.Unlock()
		w.Header().Set("Content-Type", "text/html")
		w.Header().Set("Cache-Control", "public, max-age=600")
		w.Write([]byte("page"))
	})
	get := func() {
		t.Helper()
		rec := httptest.NewRecorder()
		e.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://"+host+"/p", nil))
		if rec.Code != http.StatusOK || rec.Body.String() != "page" {
			t.Fatalf("answer %d %q", rec.Code, rec.Body.String())
		}
	}
	appSaw := func() int { mu.Lock(); defer mu.Unlock(); return hits }

	e.SetPageCacheOpening(true)
	get()
	get()
	if n := appSaw(); n != 2 {
		t.Fatalf("the app saw %d of 2 requests while the page cache opened: the LRU answered", n)
	}
	if pmStored(e, host, "/p") != nil {
		t.Fatal("the LRU stored an instance's answer while the page cache opened")
	}

	store, err := assetcache.Open(assetcache.Config{Dir: t.TempDir(), Budget: 1 << 20, FS: roomyTestFS{}})
	if err != nil {
		t.Fatal(err)
	}
	x, err := pageindex.Open(pageindex.Config{Store: store, MarkDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	e.PublishPageIndex(x)
	get()
	get()
	if n := appSaw(); n != 3 {
		t.Fatalf("after the index published the app saw %d requests, want 3 (the last an LRU hit)", n)
	}
}

type roomyTestFS struct{}

func (roomyTestFS) Space(string) (uint64, uint64, error) { return 100 << 30, 50 << 30, nil }

// H5: a handoff either finishes before the shutdown begins or does not
// run. One in progress holds the shutdown's start until it returns.
func TestArmUnlessStoppingSerialisesWithShutdown(t *testing.T) {
	e, _ := purgeEdge(t, "h5.example.com", false, func(http.ResponseWriter, *http.Request) {})
	var order []string
	var mu sync.Mutex
	note := func(s string) { mu.Lock(); order = append(order, s); mu.Unlock() }
	e.shutdownStarted = func(time.Time) { note("shutdown began") }

	inside, release := make(chan struct{}), make(chan struct{})
	ran := make(chan bool)
	go func() {
		ran <- e.ArmUnlessStopping(func() {
			close(inside)
			<-release
			note("handoff done")
		})
	}()
	<-inside
	shut := make(chan struct{})
	go func() { e.beginShutdown(); close(shut) }()
	close(release)
	if !<-ran {
		t.Fatal("a handoff that started before the shutdown did not run")
	}
	<-shut
	mu.Lock()
	got := strings.Join(order, ", ")
	mu.Unlock()
	if got != "handoff done, shutdown began" {
		t.Fatalf("order %q: the shutdown began inside a handoff", got)
	}
	if e.ArmUnlessStopping(func() { t.Error("a handoff ran after the shutdown began") }) {
		t.Fatal("ArmUnlessStopping reported a handoff after the shutdown began")
	}
}

// H2: OnServing waits for servingStarted; one registered after it runs at
// once.
func TestOnServingWaitsForServing(t *testing.T) {
	e, _ := purgeEdge(t, "h2.example.com", false, func(http.ResponseWriter, *http.Request) {})
	early := make(chan struct{})
	e.OnServing(func() { close(early) })
	select {
	case <-early:
		t.Fatal("an OnServing func ran before the edge served")
	default:
	}
	e.servingStarted()
	<-early
	late := make(chan struct{})
	e.OnServing(func() { close(late) })
	<-late
}

// H3: the listeners line says how long after the process started the bind
// was, and names every step of preBindSlowStep or more, not the others.
func TestPreBindClockNamesSlowSteps(t *testing.T) {
	t0 := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	now := t0.Add(2 * time.Second)
	c := &preBindClock{start: t0, now: func() time.Time { return now }}
	end := c.step("cert mirror refresh")
	now = now.Add(3 * time.Second)
	end()
	end = c.step("geoip")
	now = now.Add(10 * time.Millisecond)
	end()
	got := c.boundLine()
	want := "; bound 5.01s after the process started; pre-bind steps of 1s or more: cert mirror refresh 3s"
	if got != want {
		t.Fatalf("boundLine = %q, want %q", got, want)
	}
	end = c.step("after the bind")
	now = now.Add(time.Hour)
	end()
	if strings.Contains(c.boundLine(), "after the bind") {
		t.Fatal("a step after the bind was timed")
	}
}
