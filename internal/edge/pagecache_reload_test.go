package edge

import (
	"database/sql"
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/pageindex"
	"github.com/carlosframework/platform/internal/registry"
)

// Route changes and the page cache (edge page cache plan 1, Task 9). A
// reload resets an instance's pages whenever its route stops being one the
// page cache serves. Only two things clear the durable opt-in mark as well:
// the route leaving this box (no row for its host, or a row for another
// account or app), and the page switch. Every other change keeps the mark,
// so the LRU stays off for the instance.

// reloadApp answers /p as a marked page, and every other path as a plain
// LRU-cacheable response naming the request's provenance.
func reloadApp(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/p" {
		pageOK(pcBody)(w, r)
		return
	}
	_, cookie := r.Header["Cookie"]
	w.Header().Set("Content-Type", "text/html")
	w.Header().Set("Cache-Control", "public, max-age=600")
	fmt.Fprintf(w, "plain %s cookie=%v", r.URL.Path, cookie)
}

// seedPersonalLRU stores a personal answer to path in the LRU, before the
// instance opts in, and checks the LRU serves it.
func (s *pcScene) seedPersonalLRU(path string) {
	s.t.Helper()
	if s.idx.OptedIn(s.scope()) {
		s.t.Fatal("seeding the LRU after the opt-in")
	}
	s.get(path, "Cookie", "session=seeded")
	before := s.b.n.Load()
	rec := s.get(path)
	if s.b.n.Load() != before || rec.Body.String() != "plain "+path+" cookie=true" {
		s.t.Fatalf("the LRU did not serve the seeded %s: %q", path, rec.Body.String())
	}
}

// optIn publishes /p, which opts the instance in, and checks it hits.
func (s *pcScene) optIn() {
	s.t.Helper()
	wantCache(s.t, s.get("/p"), "miss")
	wantCache(s.t, s.get("/p"), "hit")
	if !s.idx.OptedIn(s.scope()) {
		s.t.Fatal("publishing /p did not opt the instance in")
	}
}

// wantFromApp asks for path and fails unless the app answered it.
func (s *pcScene) wantFromApp(path string, hdr ...string) *httptest.ResponseRecorder {
	s.t.Helper()
	before := s.b.n.Load()
	rec := s.get(path, hdr...)
	if rec.Code != http.StatusOK || s.b.n.Load() != before+1 {
		s.t.Fatalf("%s was not answered by the app: %d %q", path, rec.Code, rec.Body.String())
	}
	return rec
}

func (s *pcScene) wantMarked(want bool, why string) {
	s.t.Helper()
	if got := s.idx.OptedIn(s.scope()); got != want {
		s.t.Fatalf("%s: opted in = %v, want %v", why, got, want)
	}
}

func (s *pcScene) reload() {
	s.t.Helper()
	if err := s.e.Reload(); err != nil {
		s.t.Fatalf("reload: %v", err)
	}
}

// wantLRUIsTodays checks the LRU stores and serves path again: the instance
// holds no mark.
func (s *pcScene) wantLRUIsTodays(path string) {
	s.t.Helper()
	s.get(path)
	before := s.b.n.Load()
	s.get(path)
	if s.b.n.Load() != before {
		s.t.Fatalf("the LRU did not serve %s: the instance still behaves as opted in", path)
	}
}

// putRow writes rt to reg in full. Upsert keeps a stored gate, page switch
// and HA mark, so those go through their narrow setters, and HA, which
// nothing clears in production, is cleared by hand as other edge tests edit
// a row.
func putRow(t *testing.T, reg *registry.Registry, rt registry.Route) {
	t.Helper()
	if err := reg.Upsert(rt); err != nil {
		t.Fatalf("upsert: %v", err)
	}
	if err := reg.SetGate(rt.Host, rt.Gate, ""); err != nil {
		t.Fatal(err)
	}
	if err := reg.SetPages(rt.Host, rt.PagesOff); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", reg.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec(`UPDATE routes SET ha = ? WHERE host = ?`, b2i(rt.HA), rt.Host); err != nil {
		t.Fatal(err)
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// rewrite changes the scene's route row in full (putRow) and reloads.
func (s *pcScene) rewrite(mod func(*registry.Route)) {
	s.t.Helper()
	s.mu.Lock()
	mod(&s.rt)
	rt := s.rt
	s.mu.Unlock()
	putRow(s.t, s.reg, rt)
	s.reload()
}

func TestRouteDepartureResetsAndClearsMark(t *testing.T) {
	for _, c := range []struct {
		name   string
		depart func(s *pcScene)
	}{
		{"row deleted", func(s *pcScene) {
			if err := s.reg.Delete(pcHost); err != nil {
				t.Fatal(err)
			}
			s.reload()
		}},
		{"another app", func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.App = "other" }) }},
		{"another account", func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.Account = "ghi" }) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newPCScene(t, reloadApp)
			s.optIn()
			c.depart(s)
			s.wantMarked(false, "after the departure")
			if n := s.pages(); n != 0 {
				t.Fatalf("%d pages survived the departure", n)
			}
			// The instance comes back: it starts unmarked, so the LRU is
			// today's, and its old page is gone.
			s.mu.Lock()
			s.rt.App, s.rt.Account = "blog", "abc"
			s.mu.Unlock()
			s.rewrite(func(*registry.Route) {})
			// A returning instance spawns before it serves, and the spawn
			// publishes its inputs; a departure dropped the old ones.
			s.publish()
			s.wantMarked(false, "after the return")
			s.wantLRUIsTodays("/q")
			wantCache(t, s.get("/p"), "miss")
		})
	}
}

func TestPagesOffResetsAndClearsMark(t *testing.T) {
	s := newPCScene(t, reloadApp)
	s.optIn()
	s.rewrite(func(r *registry.Route) { r.PagesOff = true })
	s.wantMarked(false, "after the switch")
	if n := s.pages(); n != 0 {
		t.Fatalf("%d pages survived the switch", n)
	}
	s.wantLRUIsTodays("/q")
	s.rewrite(func(r *registry.Route) { r.PagesOff = false })
	s.wantMarked(false, "after the switch back")
	s.optIn()
}

// keepsMark seeds a personal LRU entry, opts in, and runs change (which
// reloads into an ineligible route and asks for paths with hdr) then
// restore. The mark survives both, the seeded URL reaches the app each
// time, and the page misses once the route is back.
func keepsMark(t *testing.T, change, restore func(s *pcScene), hdr ...string) {
	s := newPCScene(t, reloadApp)
	s.seedPersonalLRU("/q")
	s.optIn()
	change(s)
	s.wantMarked(true, "after the change")
	if n := s.pages(); n != 0 {
		t.Fatalf("%d pages survived the change", n)
	}
	if hdr != nil {
		rec := s.wantFromApp("/q", hdr...)
		wantBody(t, rec, 200, "plain /q cookie=false")
		s.wantFromApp("/p", hdr...)
	}
	restore(s)
	s.wantMarked(true, "after the restore")
	wantBody(t, s.wantFromApp("/q"), 200, "plain /q cookie=false")
	wantCache(t, s.wantFromApp("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
}

func TestGateKeepsMarkAndLRUStaysOff(t *testing.T) {
	h, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	cookie := gate.CookieName + "=" + gate.Mint(pcHost, h, time.Now().Add(time.Hour))
	keepsMark(t,
		func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.Gate = h }) },
		func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.Gate = "" }) },
		"Cookie", cookie)
}

func TestHAFlipKeepsMark(t *testing.T) {
	keepsMark(t,
		func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.HA = true }) },
		func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.HA = false }) },
		"Accept", "text/html")
}

// TestNotReadyAndBackKeepsMark (R3-3): a route that is not ready is absent
// from the live table, but its row is still in the registry: it has not
// left the box.
func TestNotReadyAndBackKeepsMark(t *testing.T) {
	keepsMark(t,
		func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.Status = "stopped" }) },
		func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.Status = "ready" }) })
}

// A mark that cannot be removed stays (the LRU stays off), the reload goes
// on, and the next reload removes it.
func TestPageMarkClearRetriedOnNextReload(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("directory permissions do not stop a removal here")
	}
	s := newPCScene(t, reloadApp)
	marks := filepath.Join(t.TempDir(), "marks")
	idx, err := pageindex.Open(pageindex.Config{Store: s.store, MarkDir: marks})
	if err != nil {
		t.Fatal(err)
	}
	s.idx = idx
	s.e.EnablePageCache(idx)
	s.optIn()
	if err := os.Chmod(marks, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(marks, 0o700) })
	if err := s.reg.Delete(pcHost); err != nil {
		t.Fatal(err)
	}
	s.reload()
	s.wantMarked(true, "with the mark directory read-only")
	if n := s.pages(); n != 0 {
		t.Fatalf("%d pages survived the departure", n)
	}
	if err := os.Chmod(marks, 0o700); err != nil {
		t.Fatal(err)
	}
	s.reload()
	s.wantMarked(false, "on the next reload")
	if ents, _ := os.ReadDir(marks); len(ents) != 0 {
		t.Fatalf("the mark directory still holds %d files", len(ents))
	}
}

// Arming the page cache applies the rule to the marks it loaded, over the
// last reload's rows: a mark left by an instance that left the box while
// the edge was down is cleared at once.
func TestArmingClearsDepartedMarks(t *testing.T) {
	s := newPCScene(t, reloadApp)
	marks := filepath.Join(t.TempDir(), "marks")
	gone := pageindex.Scope{Account: "abc", App: "gone", Instance: "gone.example.com"}
	first, err := pageindex.Open(pageindex.Config{Store: s.store, MarkDir: marks})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := first.MarkOptInFor(first.Begin(gone, "")); err != nil || !ok {
		t.Fatalf("mark: %v %v", ok, err)
	}
	if ok, err := first.MarkOptInFor(first.Begin(s.scope(), "")); err != nil || !ok {
		t.Fatalf("mark: %v %v", ok, err)
	}
	idx, err := pageindex.Open(pageindex.Config{Store: s.store, MarkDir: marks})
	if err != nil {
		t.Fatal(err)
	}
	s.idx = idx
	s.e.EnablePageCache(idx)
	if idx.OptedIn(gone) {
		t.Fatal("arming kept the mark of an instance that is not on the box")
	}
	s.wantMarked(true, "the instance on the box")
}

// TestEdgeSimulationNoPersonalLeak (I2; R2-7, R3-8) drives random requests,
// reloads and clears through one armed box serving two instances, and
// checks that no personal page ever leaks from either cache. Unlike Task
// 7's simulation (TestPageSimulationNoPersonalLeak) it changes the routes
// under the requests: password gates, HA, a status that is not ready, the
// page switch and departures, each written to the real registry and applied
// by Reload.
//
// The app's every body names the request it answered (an id, its host and
// path, and whether it carried a cookie or Authorization). Paths under /m
// are marked pages, which opt the instance in; the others are s-maxage
// responses today's LRU stores, including from personal requests before the
// mark (the adversarial fixtures, seeded at the start and again whenever a
// mark is cleared). The oracle tracks each instance's row, its opt-in state
// and the pages stored since its last reset, and asserts:
//   - every page-cache hit carries an anonymous body for the same host and
//     path, was asked for by a request with no Authorization and only
//     ignorable cookies, while the route was eligible, for a page stored
//     since the last reset or clear;
//   - only an anonymous request is ever recorded as a page;
//   - while an instance is opted in, no response comes from the LRU;
//   - a host the box does not serve gets nothing from either cache;
//   - the index's mark is the oracle's after every step: it survives gates,
//     HA and status flips, and is cleared by departure and the switch;
//   - before opt-in the LRU is today's, and is not judged.
//
// CARLOS_EDGE_SIM_SEED replays a seed; the seed is printed on failure.
func TestEdgeSimulationNoPersonalLeak(t *testing.T) {
	seed := time.Now().UnixNano()
	if v := os.Getenv("CARLOS_EDGE_SIM_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seed = n
	}
	steps := 1000
	if testing.Short() {
		steps = 200
	}
	rng := rand.New(rand.NewSource(seed))
	defer func() {
		if t.Failed() {
			t.Logf("seed %d (replay with CARLOS_EDGE_SIM_SEED=%d)", seed, seed)
		}
	}()
	gateHash, err := gate.Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}

	const two = "two.example.com"
	app := func(w http.ResponseWriter, r *http.Request) {
		_, cookie := r.Header["Cookie"]
		_, auth := r.Header["Authorization"]
		body := fmt.Sprintf("id=%s host=%s path=%s cookie=%v auth=%v", r.Header.Get("X-Sim-Id"), r.Host, r.URL.RequestURI(), cookie, auth)
		h := w.Header()
		h.Set("Content-Type", "text/html")
		h.Set("Cache-Control", "public, s-maxage=600")
		if strings.HasPrefix(r.URL.Path, "/m") {
			h.Set(pageCacheHeader, `on; ignore-cookies="consent"`)
		}
		io.WriteString(w, body)
	}
	s := newPCScene(t, app)
	s.decl.loadFor("def", "shop", pcBuild, "/assets/")

	type instance struct {
		row     registry.Route
		present bool
		optedIn bool
		stored  map[string]bool // pages stored since the last reset or clear
	}
	model := map[string]*instance{
		pcHost: {row: s.rt, present: true, stored: map[string]bool{}},
		two: {row: registry.Route{Host: two, Kind: "instance", Addr: s.b.srv.Listener.Addr().String(),
			Status: "ready", Account: "def", App: "shop", Version: pcBuild}, present: true, stored: map[string]bool{}},
	}
	disturbed := func(m *instance, field string) bool {
		switch field {
		case "gate":
			return m.row.Gate != ""
		case "ha":
			return m.row.HA
		case "status":
			return m.row.Status != "ready"
		case "pages-off":
			return m.row.PagesOff
		}
		return !m.present
	}
	served := func(m *instance) bool { return m.present && m.row.Status == "ready" }
	eligible := func(m *instance) bool {
		return served(m) && m.row.Gate == "" && !m.row.HA && !m.row.PagesOff
	}
	hosts := []string{pcHost, two}
	paths := []string{"/m1", "/m2?x=1", "/u1", "/u2"}
	kinds := []string{"anon", "consent", "session", "consent+session", "auth"}
	var ids atomic.Int64
	var pageHits, lruBefore, notServed, optedInAnswers, optIns, markClears, resets int
	reloads := map[string]int{}

	// apply writes m's row to the registry (or deletes it), reloads, and
	// moves the oracle: departure and the switch clear the mark, and a
	// route that is not eligible after the reload has had its pages reset.
	apply := func(m *instance) {
		t.Helper()
		if m.present {
			putRow(t, s.reg, m.row)
		} else if err := s.reg.Delete(m.row.Host); err != nil {
			t.Fatal(err)
		}
		if err := s.e.Reload(); err != nil {
			t.Fatal(err)
		}
		if m.present {
			s.publishFor(m.row)
		}
		if (!m.present || m.row.PagesOff) && m.optedIn {
			m.optedIn = false
			markClears++
		}
		if !eligible(m) {
			if len(m.stored) > 0 {
				resets++
			}
			m.stored = map[string]bool{}
		}
	}
	apply(model[two])

	// request sends one request and judges its answer.
	request := func(step int, host, path, kind string) {
		t.Helper()
		m := model[host]
		id := strconv.FormatInt(ids.Add(1), 10)
		req := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
		req.Header.Set("X-Sim-Id", id)
		var cookies []string
		if m.row.Gate != "" {
			cookies = append(cookies, gate.CookieName+"="+gate.Mint(host, gateHash, time.Now().Add(time.Hour)))
		}
		switch kind {
		case "consent":
			cookies = append(cookies, "consent=yes")
		case "session":
			cookies = append(cookies, "session=s-"+id)
		case "consent+session":
			cookies = append(cookies, "consent=yes", "session=s-"+id)
		case "auth":
			req.Header.Set("Authorization", "Bearer t-"+id)
		}
		if cookies != nil {
			req.Header.Set("Cookie", strings.Join(cookies, "; "))
		}
		optedIn := m.optedIn
		rec := httptest.NewRecorder()
		s.e.ServeHTTP(rec, req)
		body := rec.Body.String()
		verdict := rec.Header().Get(assetCacheHeader)
		where := fmt.Sprintf("step %d: a %s request to %s%s", step, kind, host, path)
		if !served(m) {
			notServed++
			if verdict == "hit" || strings.Contains(body, "id=") {
				t.Fatalf("%s, which the box does not serve, was answered from a cache: %d %q", where, rec.Code, body)
			}
			return
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s = %d %q", where, rec.Code, body)
		}
		fromApp := strings.HasPrefix(body, "id="+id+" ")
		if optedIn {
			optedInAnswers++
		}
		switch {
		case verdict == "hit":
			pageHits++
			if kind != "anon" && kind != "consent" {
				t.Fatalf("%s was answered from the page cache: %q", where, body)
			}
			if !strings.HasSuffix(body, "cookie=false auth=false") {
				t.Fatalf("%s got a personal page: %q", where, body)
			}
			if !strings.Contains(body, " host="+host+" path="+path+" ") {
				t.Fatalf("%s got another page: %q", where, body)
			}
			if !eligible(m) {
				t.Fatalf("%s got a page while the route %+v is not eligible", where, m.row)
			}
			if !m.stored[path] {
				t.Fatalf("%s got a page stored before the last reset or clear: %q", where, body)
			}
		case !fromApp:
			if optedIn {
				t.Fatalf("%s was answered from the LRU while the instance is opted in: %q", where, body)
			}
			lruBefore++
		case verdict == "miss":
			if kind != "anon" {
				t.Fatalf("%s was recorded as a page", where)
			}
			if !m.optedIn {
				optIns++
			}
			m.stored[path], m.optedIn = true, true
		}
	}

	// The adversarial fixtures: before either instance opts in, today's LRU
	// stores personal answers to its unmarked paths.
	seedLRU := func(host string) {
		for _, path := range paths[2:] {
			request(-1, host, path, "session")
		}
	}
	for _, host := range hosts {
		seedLRU(host)
	}
	if s.lruLen() == 0 {
		t.Fatal("no personal LRU entries were seeded")
	}

	for step := 0; step < steps; step++ {
		host := hosts[rng.Intn(len(hosts))]
		m := model[host]
		switch r := rng.Intn(100); {
		case r < 3:
			s.idx.Clear(pageindex.Scope{Account: m.row.Account, App: m.row.App, Instance: host}, pageindex.Clear{})
			m.stored = map[string]bool{}
			reloads["clear"]++
		case r < 15:
			// A reload of this instance's row: mostly a disturbance put
			// right, sometimes a new one (stacked on another or not), and
			// sometimes nothing at all, which must change nothing.
			var on, off []string
			for _, f := range []string{"gate", "ha", "status", "pages-off", "presence"} {
				if disturbed(m, f) {
					on = append(on, f)
				} else {
					off = append(off, f)
				}
			}
			op := "none"
			switch {
			case len(on) > 0 && (len(off) == 0 || rng.Intn(4) != 0):
				op = on[rng.Intn(len(on))]
			case len(off) > 0 && (len(on) > 0 || rng.Intn(3) == 0):
				op = off[rng.Intn(len(off))]
			}
			reloads[op]++
			switch op {
			case "gate":
				if m.row.Gate == "" {
					m.row.Gate = gateHash
				} else {
					m.row.Gate = ""
				}
			case "ha":
				m.row.HA = !m.row.HA
			case "status":
				if m.row.Status == "ready" {
					m.row.Status = "stopped"
				} else {
					m.row.Status = "ready"
				}
			case "pages-off":
				m.row.PagesOff = !m.row.PagesOff
			case "presence":
				m.present = !m.present
			}
			wasOptedIn := m.optedIn
			apply(m)
			if wasOptedIn && !m.optedIn && served(m) {
				// The mark is gone, so the LRU is today's again: seed it
				// with personal answers for the next opt-in to ignore.
				seedLRU(host)
			}
		default:
			request(step, host, paths[rng.Intn(len(paths))], kinds[rng.Intn(len(kinds))])
		}
		for _, h := range hosts {
			mh := model[h]
			sc := pageindex.Scope{Account: mh.row.Account, App: mh.row.App, Instance: h}
			if got := s.idx.OptedIn(sc); got != mh.optedIn {
				t.Fatalf("step %d: %s opted in = %v, the oracle says %v (row %+v, present %v)", step, h, got, mh.optedIn, mh.row, mh.present)
			}
		}
	}
	if pageHits == 0 {
		t.Fatalf("the run produced no page hits (seed %d): the oracle judged nothing", seed)
	}
	t.Logf("seed %d: %d steps, %d page hits, %d answers while opted in, %d LRU answers before opt-in, %d unserved, %d opt-ins, %d mark clears, %d resets, ops %v",
		seed, steps, pageHits, optedInAnswers, lruBefore, notServed, optIns, markClears, resets, reloads)
}

// A departure or the switch that lands after a recording has passed
// stillCurrent, and before it writes the opt-in mark, still leaves the
// instance unmarked: the recording's mark is fenced by its ticket's epoch,
// which the reload ended. Its page is not stored, and when the route comes
// back eligible the LRU is today's.
func TestPageMarkFencedAgainstInFlightRecording(t *testing.T) {
	for _, c := range []struct {
		name            string
		change, restore func(s *pcScene)
	}{
		{"departure",
			func(s *pcScene) {
				if err := s.reg.Delete(pcHost); err != nil {
					t.Error(err)
				}
				if err := s.e.Reload(); err != nil {
					t.Error(err)
				}
			},
			func(s *pcScene) { s.rewrite(func(*registry.Route) {}) }},
		{"pages off",
			func(s *pcScene) {
				s.mu.Lock()
				s.rt.PagesOff = true
				rt := s.rt
				s.mu.Unlock()
				if err := s.reg.SetPages(rt.Host, true); err != nil {
					t.Error(err)
				}
				if err := s.e.Reload(); err != nil {
					t.Error(err)
				}
			},
			func(s *pcScene) { s.rewrite(func(r *registry.Route) { r.PagesOff = false }) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newPCScene(t, reloadApp)
			var ran atomic.Bool
			pageBeforeMark = func() {
				if !ran.CompareAndSwap(false, true) {
					return
				}
				// The reload runs on its own goroutine, as Watch's does,
				// and the recording waits for it to finish.
				done := make(chan struct{})
				go func() {
					defer close(done)
					c.change(s)
				}()
				<-done
			}
			t.Cleanup(func() { pageBeforeMark = nil })
			s.get("/p")
			if !ran.Load() {
				t.Fatal("the recording never reached the mark")
			}
			pageBeforeMark = nil
			s.wantMarked(false, "after the in-flight recording")
			if n := s.pages(); n != 0 {
				t.Fatalf("the in-flight recording stored %d pages", n)
			}
			c.restore(s)
			s.wantMarked(false, "once the route is eligible again")
			s.wantLRUIsTodays("/q")
		})
	}
}

// TestTunnelMoveResetsPagesKeepsMark (final review finding 1): a reload that
// moves the instance behind a tunnel, with its row, build and config all
// unchanged, takes its serving off this box, so its pages are reset and the
// mark stays (the move is temporary ineligibility, not a departure). Moving
// it back serves no page from before the move: another box served it in
// between, and a clear made there never reached this index.
func TestTunnelMoveResetsPagesKeepsMark(t *testing.T) {
	s := newPCScene(t, reloadApp)
	s.e.EnableTunnels(NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"}))
	s.reload()
	s.optIn()
	tunnel := func(name string) {
		t.Helper()
		if err := s.reg.SetTunnel(pcHost, name); err != nil {
			t.Fatal(err)
		}
		s.reload()
		if up, ok := s.e.current()[pcHost]; !ok || up.viaTunnel != (name != "") {
			t.Fatalf("tunnel %q: the live entry is %+v (present %v)", name, up, ok)
		}
	}
	tunnel("pi-box")
	s.wantMarked(true, "behind the tunnel")
	if n := s.pages(); n != 0 {
		t.Fatalf("%d pages survived the move behind the tunnel", n)
	}
	tunnel("")
	s.wantMarked(true, "back on this box")
	wantCache(t, s.wantFromApp("/p"), "miss")
	wantCache(t, s.get("/p"), "hit")
}

// TestTunnelMoveFencesInFlightRecording: a recording that began while the
// instance was served here, and whose response is still being written when
// a reload moves it behind a tunnel, never publishes, even once the
// instance is back with the same inputs before the recording ends.
func TestTunnelMoveFencesInFlightRecording(t *testing.T) {
	s := newPCScene(t, reloadApp)
	s.e.EnableTunnels(NewTunnelHub("tunnel.test", map[string]string{"pi-box": "sekrit"}))
	s.reload()
	tk := s.idx.Begin(s.scope(), s.inputs())
	if err := s.reg.SetTunnel(pcHost, "pi-box"); err != nil {
		t.Fatal(err)
	}
	s.reload()
	if err := s.reg.SetTunnel(pcHost, ""); err != nil {
		t.Fatal(err)
	}
	s.reload()
	pend, err := s.idx.Reserve(tk, pageindex.Key{Host: pcHost, Path: "/p"}, int64(len(pcBody)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(pend, pcBody); err != nil {
		t.Fatal(err)
	}
	published, err := pend.Finish(assetcache.Meta{Header: http.Header{}, Lifetime: time.Hour, Expires: time.Now().Add(time.Hour)}, nil)
	if err != nil || published || s.pages() != 0 {
		t.Fatalf("a recording begun before the move published: %v %v (%d pages)", published, err, s.pages())
	}
}

// TestInstanceChurnLeavesNoState (final review finding 6): instances are
// created, opt in and are deleted, one after another, on one box. After
// each departure's reload the box keeps no page state for any departed
// instance: no page scope in the index, no process inputs in the cache,
// and the current-inputs reads behind CurrentInputs (a stand-in for the
// exec backend's cache, fed through the same hook) hold the instances on
// the box only. The scene's own instance keeps its page and its mark.
func TestInstanceChurnLeavesNoState(t *testing.T) {
	s := newPCScene(t, reloadApp)
	s.optIn()
	var mu sync.Mutex
	reads := map[string]bool{} // the hosts the inputs source holds a read for
	s.e.cache.SetCurrentInputs(func(rt registry.Route) (string, bool) {
		mu.Lock()
		reads[rt.Host] = true
		mu.Unlock()
		return s.currentInputs(rt)
	})
	s.e.cache.SetRetainInputs(func(keep func(string) bool) {
		mu.Lock()
		defer mu.Unlock()
		for h := range reads {
			if !keep(h) {
				delete(reads, h)
			}
		}
	})
	const churn = 30
	for i := 0; i < churn; i++ {
		host := "c" + strconv.Itoa(i) + ".example.com"
		rt := registry.Route{Host: host, Kind: "instance", Addr: s.b.srv.Listener.Addr().String(),
			Status: "ready", Account: "abc", App: "blog", Version: pcBuild}
		putRow(t, s.reg, rt)
		s.reload()
		s.publishFor(rt)
		wantCache(t, s.do(http.MethodGet, "http://"+host+"/p"), "miss")
		wantCache(t, s.do(http.MethodGet, "http://"+host+"/p"), "hit")
		if !s.idx.OptedIn(routeScope(rt)) {
			t.Fatalf("%s did not opt in", host)
		}
		if err := s.reg.Delete(host); err != nil {
			t.Fatal(err)
		}
		s.reload()
		if n := len(s.idx.Scopes()); n != 1 {
			t.Fatalf("after %d departures the index holds %d scopes, want the scene's 1", i+1, n)
		}
		if _, ok := s.e.cache.ProcessInputs(host); ok {
			t.Fatalf("the cache kept %s's process inputs after it left", host)
		}
		mu.Lock()
		n, gone := len(reads), reads[host]
		mu.Unlock()
		if gone || n > 1 {
			t.Fatalf("after %d departures the inputs source holds %d reads (the departed host's: %v)", i+1, n, gone)
		}
	}
	s.wantMarked(true, "the instance that stayed")
	wantCache(t, s.get("/p"), "hit")
}
