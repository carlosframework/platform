package edge

import (
	"fmt"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/pageindex"
	"github.com/carlosframework/platform/internal/registry"
)

// TestPageSimulationNoPersonalLeak drives random requests through one armed
// box serving two instances, and checks I2 and I3 at the serving point (edge
// page cache design §12; plan 1 Task 7). Task 9's simulation adds reloads,
// switches and departures on top of this one.
//
// The app's every body names the request it answered (an id, its host and
// path, and whether it carried a cookie or Authorization). Marked paths opt
// the instance in; unmarked ones are LRU-cacheable today, and are stored
// from personal requests before the mark (the adversarial fixtures). The
// oracle asserts:
//   - every page-cache hit carries an anonymous body for the same host and
//     path, and was asked for by a request with no Authorization and only
//     ignorable cookies;
//   - while an instance is opted in, no response comes from the LRU;
//   - before opt-in the LRU is today's, and is not judged.
//
// CARLOS_PAGE_SIM_SEED replays a seed; the seed is printed on failure.
func TestPageSimulationNoPersonalLeak(t *testing.T) {
	seed := time.Now().UnixNano()
	if v := os.Getenv("CARLOS_PAGE_SIM_SEED"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		seed = n
	}
	steps := 600
	if testing.Short() {
		steps = 150
	}
	rng := rand.New(rand.NewSource(seed))
	defer func() {
		if t.Failed() {
			t.Logf("seed %d (replay with CARLOS_PAGE_SIM_SEED=%d)", seed, seed)
		}
	}()

	const two = "two.example.com"
	app := func(w http.ResponseWriter, r *http.Request) {
		_, cookie := r.Header["Cookie"]
		_, auth := r.Header["Authorization"]
		body := fmt.Sprintf("id=%s host=%s path=%s cookie=%v auth=%v", r.Header.Get("X-Sim-Id"), r.Host, r.URL.RequestURI(), cookie, auth)
		h := w.Header()
		h.Set("Content-Type", "text/html")
		if strings.HasPrefix(r.URL.Path, "/m") {
			h.Set("Cache-Control", "public, s-maxage=600")
			h.Set(pageCacheHeader, `on; ignore-cookies="consent"`)
		} else {
			h.Set("Cache-Control", "public, s-maxage=600")
		}
		io.WriteString(w, body)
	}
	s := newPCScene(t, app)
	// The second instance's build declarations, so its pages are eligible
	// too (the scene loads only the first's).
	s.decl.loadFor("def", "shop", pcBuild, "/assets/")
	if err := s.reg.Upsert(registry.Route{Host: two, Kind: "instance", Addr: s.b.srv.Listener.Addr().String(),
		Status: "ready", Account: "def", App: "shop", Version: pcBuild}); err != nil {
		t.Fatal(err)
	}
	if err := s.e.Reload(); err != nil {
		t.Fatal(err)
	}
	s.publishFor(registry.Route{Host: two, Version: pcBuild})
	scopes := map[string]pageindex.Scope{
		pcHost: s.scope(),
		two:    {Account: "def", App: "shop", Instance: two},
	}
	hosts := []string{pcHost, two}
	paths := []string{"/m1", "/m2?x=1", "/u1", "/u2"}
	kinds := []string{"anon", "consent", "session", "consent+session", "auth"}

	var ids atomic.Int64
	// The adversarial fixtures: before either instance opts in, today's LRU
	// stores personal answers to its unmarked paths.
	for _, host := range hosts {
		for _, path := range paths[2:] {
			req := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
			req.Header.Set("X-Sim-Id", "seed")
			req.Header.Set("Cookie", "session=seeded")
			s.e.ServeHTTP(httptest.NewRecorder(), req)
		}
	}
	if s.lruLen() == 0 {
		t.Fatal("no personal LRU entries were seeded")
	}
	var pageHits, lruBefore int
	hitsBy := map[string]int{}
	for step := 0; step < steps; step++ {
		host := hosts[rng.Intn(len(hosts))]
		if rng.Intn(40) == 0 {
			s.idx.Clear(scopes[host], pageindex.Clear{})
			continue
		}
		path := paths[rng.Intn(len(paths))]
		kind := kinds[rng.Intn(len(kinds))]
		id := strconv.FormatInt(ids.Add(1), 10)
		req := httptest.NewRequest(http.MethodGet, "http://"+host+path, nil)
		req.Header.Set("X-Sim-Id", id)
		switch kind {
		case "consent":
			req.Header.Set("Cookie", "consent=yes")
		case "session":
			req.Header.Set("Cookie", "session=s-"+id)
		case "consent+session":
			req.Header.Set("Cookie", "consent=yes; session=s-"+id)
		case "auth":
			req.Header.Set("Authorization", "Bearer t-"+id)
		}
		optedIn := s.idx.OptedIn(scopes[host])
		rec := httptest.NewRecorder()
		s.e.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("step %d: %s %s (%s) = %d", step, host, path, kind, rec.Code)
		}
		body := rec.Body.String()
		fromApp := strings.HasPrefix(body, "id="+id+" ")
		switch {
		case rec.Header().Get(assetCacheHeader) == "hit":
			pageHits++
			hitsBy[host]++
			if kind != "anon" && kind != "consent" {
				t.Fatalf("step %d: a %s request to %s%s was answered from the page cache: %q", step, kind, host, path, body)
			}
			if !strings.HasSuffix(body, "cookie=false auth=false") {
				t.Fatalf("step %d: a page hit for %s%s served a personal body: %q", step, host, path, body)
			}
			if !strings.Contains(body, " host="+host+" path="+path+" ") {
				t.Fatalf("step %d: a page hit for %s%s served another page: %q", step, host, path, body)
			}
		case !fromApp:
			if optedIn {
				t.Fatalf("step %d: the LRU answered %s%s for an opted-in instance: %q", step, host, path, body)
			}
			lruBefore++
		}
	}
	for _, host := range hosts {
		if hitsBy[host] == 0 {
			t.Fatalf("the run produced no page hits for %s (seed %d): the oracle judged nothing of it", host, seed)
		}
	}
	t.Logf("seed %d: %d steps, %d page hits %v, %d LRU answers before opt-in", seed, steps, pageHits, hitsBy, lruBefore)
}
