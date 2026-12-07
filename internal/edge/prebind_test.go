package edge

import (
	"bufio"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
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
	// The 2 s before the first step is no named step: the edge's other
	// setup (M6).
	want := "; bound 5.01s after the process started; pre-bind steps of 1s or more: cert mirror refresh 3s, edge other setup 2s"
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

// H4: the agent's edge-rules gate stays before the bind (it is fail-closed
// and reads only the local registry), and a slow edge-rules Reload is named
// on the listeners line. The child is this binary running the production
// RunWithActivatorReady in dev mode; its ready hook arms edge rules while
// another reload holds reloadMu.
func TestSlowEdgeRulesReloadIsNamedOnTheListenersLine(t *testing.T) {
	if os.Getenv("CARLOS_TEST_SLOW_EDGE_RULES") == "1" {
		preBindSlowStep = 50 * time.Millisecond
		RunWithActivatorReady([]string{"-dev", "-registry", filepath.Join(os.Getenv("CARLOS_DATA_DIR"), "registry.db"), "-http", "127.0.0.1:0"}, nil, nil, func(e *Edge) {
			held, release := make(chan struct{}), make(chan struct{})
			go func() {
				e.reloadMu.Lock()
				close(held)
				<-release
				e.reloadMu.Unlock()
			}()
			<-held
			time.AfterFunc(200*time.Millisecond, func() { close(release) })
			e.EnableEdgeRules(func(string, string) {})
		})
		os.Exit(0)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dd := t.TempDir()
	cmd := exec.CommandContext(ctx, exe, "-test.run=^TestSlowEdgeRulesReloadIsNamedOnTheListenersLine$")
	cmd.Dir = dd
	cmd.Env = []string{"HOME=" + dd, "TMPDIR=" + dd, "CARLOS_DATA_DIR=" + dd, "CARLOS_TEST_SLOW_EDGE_RULES=1"}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	sc := bufio.NewScanner(stderr)
	var seen []string
	for sc.Scan() {
		l := sc.Text()
		seen = append(seen, l)
		if !strings.Contains(l, "edge: listeners: ") {
			continue
		}
		if !strings.Contains(l, "after the process started") || !strings.Contains(l, "edge rules ") || !strings.Contains(l, "ready hook ") {
			t.Fatalf("the listeners line does not name the slow edge-rules reload: %q", l)
		}
		_ = cmd.Process.Signal(syscall.SIGTERM)
		return
	}
	t.Fatalf("no listeners line:\n%s", strings.Join(seen, "\n"))
}

// #1734, D7: the agent's own steps before the edge started (its admission
// query, staging, placement check) are named on the listeners line beside
// the edge's, by the same 1 s rule.
func TestPreBindLineNamesTheAgentsSteps(t *testing.T) {
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	now := t0.Add(5 * time.Second)
	e := &Edge{}
	e.preBind.start, e.preBind.now = t0, func() time.Time { return now }
	WithPreBindSteps([]PreBindStep{{Name: "agent admission query", Took: 2500 * time.Millisecond}, {Name: "agent placement check", Took: 40 * time.Millisecond}})(e)
	end := e.preBind.step("home map from disk")
	now = now.Add(1200 * time.Millisecond)
	end()
	got := e.preBind.boundLine()
	want := "; bound 6.2s after the process started; pre-bind steps of 1s or more: agent admission query 2.5s, home map from disk 1.2s, edge other setup 2.46s"
	if got != want {
		t.Fatalf("boundLine = %q, want %q", got, want)
	}
}
