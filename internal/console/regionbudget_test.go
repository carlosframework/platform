package console

import (
	"context"
	"maps"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// opCountStore counts every store call, across all five release.Store
// methods, by method and the key's first segment ("Get apps", "List status").
type opCountStore struct {
	release.Store
	mu sync.Mutex
	by map[string]int
}

func (c *opCountStore) note(op, key string) {
	seg, _, _ := strings.Cut(key, "/")
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.by == nil {
		c.by = map[string]int{}
	}
	c.by[op+" "+seg]++
}

func (c *opCountStore) Get(ctx context.Context, k string) ([]byte, string, error) {
	c.note("Get", k)
	return c.Store.Get(ctx, k)
}

func (c *opCountStore) Put(ctx context.Context, k string, b []byte, ifMatch string) (string, error) {
	c.note("Put", k)
	return c.Store.Put(ctx, k, b, ifMatch)
}

func (c *opCountStore) List(ctx context.Context, p string) ([]string, error) {
	c.note("List", p)
	return c.Store.List(ctx, p)
}

func (c *opCountStore) ListDirs(ctx context.Context, p string) ([]string, error) {
	c.note("ListDirs", p)
	return c.Store.ListDirs(ctx, p)
}

func (c *opCountStore) Delete(ctx context.Context, k string) error {
	c.note("Delete", k)
	return c.Store.Delete(ctx, k)
}

func (c *opCountStore) reset() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.by = map[string]int{}
}

func (c *opCountStore) snapshot() map[string]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return maps.Clone(c.by)
}

func (c *opCountStore) total() int {
	n := 0
	for _, v := range c.snapshot() {
		n += v
	}
	return n
}

// budgetRequests are the requests whose store calls the labels must not add
// to (spec §7): every page the labels touch and every door they add fields
// to, in a fixed order (the box-report cache is shared between them).
var budgetRequests = []string{
	"GET /a/{sqid}/",
	"GET /a/{sqid}/apps/shop",
	"GET /a/{sqid}/apps/shop/instances",
	"GET /a/{sqid}/apps/shop/instances/" + remoteHost,
	"GET /a/{sqid}/apps/shop/releases",
	"GET /a/{sqid}/apps/shop/settings",
	"CLI /api/cli/apps/{sqid}/shop/instances",
	"CLI /api/cli/apps/{sqid}/shop/instances/" + remoteHost,
	"CLI /api/cli/apps/{sqid}/list",
	"CLI /api/cli/apps/{sqid}/shop/regions",
	"CLI /api/cli/apps/{sqid}/shop/routes",
}

// writeBudgetEdges names the home ie and writes the three boxes' edges
// files, as later tasks' writeRegionEdges does, so the baseline is measured
// over the same bucket the labels later read.
func writeBudgetEdges(t *testing.T, tb *twoBoxes) {
	t.Helper()
	tb.fx.srv.cfg.HomeRegion = "ie"
	for _, f := range []struct{ machine, placement, aws string }{
		{"box-a", "", "eu-west-1"}, {"box-b", "uk", "eu-west-2"}, {"box-c", "au", "ap-southeast-2"},
	} {
		label := status.Label(f.machine)
		body := `{"v":1,"box":"` + label + `","eip":"192.0.2.10","region":"` + f.aws + `","placement":"` + f.placement + `","hosts":{}}`
		if _, err := tb.fx.rel.Put(context.Background(), "control/edges/"+label+".json", []byte(body), ""); err != nil {
			t.Fatal(err)
		}
	}
}

// measureBudget runs each request once with every store call counted, the
// clock fixed and the DNS guidance's edge fold stubbed (it predates the
// labels), and returns each request's calls.
func measureBudget(t *testing.T, tb *twoBoxes) map[string]map[string]int {
	t.Helper()
	cs := &opCountStore{Store: tb.fx.rel}
	tb.fx.srv.cfg.Releases = cs
	tb.fx.srv.foldEdgeIPs = func(context.Context) []string { return nil }
	clock := time.Now()
	tb.fx.srv.boxReports.now = func() time.Time { return clock }
	out := map[string]map[string]int{}
	for _, req := range budgetRequests {
		kind, path, _ := strings.Cut(req, " ")
		path = strings.ReplaceAll(path, "{sqid}", tb.sqid)
		cs.reset()
		var code int
		if kind == "GET" {
			code, _, _ = get(t, tb.browser, tb.fx.ts.URL+path)
		} else {
			code, _, _ = rawReq(t, http.MethodGet, tb.fx.ts.URL+path, tb.token, "")
		}
		if code != http.StatusOK {
			t.Fatalf("%s = %d", req, code)
		}
		out[req] = cs.snapshot()
	}
	return out
}

// regionBudgetBaseline is measureBudget at the branch base, before any
// region-label code: first at a64f5a41, re-measured at origin/main ed03ca7d
// when that was merged (the Deployments tab became Releases). The account
// home's "Get apps" is 5, not 4, since console-perf-quick-wins: its first
// (cold) view reads each app's frame (appframe.go), which carries the
// pipeline the home did not read before; a warm view reads none of it. Its
// "metrics" and "alerts" reads are the shared, cached sweep: the list says
// which apps have copies not responding, and waits appsReadTimeout for it.
var regionBudgetBaseline = map[string]map[string]int{
	"CLI /api/cli/apps/{sqid}/list":                               {},
	"CLI /api/cli/apps/{sqid}/shop/instances":                     {"Get apps": 3, "Get control": 3, "Get status": 2, "List apps": 1, "List control": 1, "List status": 1},
	"CLI /api/cli/apps/{sqid}/shop/instances/eu.shop.example.com": {"Get apps": 1, "Get control": 3, "List control": 1},
	"CLI /api/cli/apps/{sqid}/shop/regions":                       {"Get apps": 1, "Get control": 9, "Get status": 4, "List control": 3, "List status": 2},
	"CLI /api/cli/apps/{sqid}/shop/routes":                        {"Get status": 2, "List status": 1},
	"GET /a/{sqid}/":                                              {"Get apps": 5, "Get metrics": 48, "Get status": 2, "List alerts": 1, "List apps": 2, "List metrics": 1, "List status": 1},
	// The Overview's traffic card (console-analytics-ui, 2026-10-28) adds the
	// account's analytics setting and the listing of the app's analytics
	// boxes; the labels add nothing.
	"GET /a/{sqid}/apps/shop":                               {"Get accounts": 2, "Get apps": 4, "Get metrics": 48, "List alerts": 1, "List apps": 2, "ListDirs apps": 1, "List metrics": 1},
	"GET /a/{sqid}/apps/shop/releases":                      {"Get accounts": 1, "Get apps": 6, "List apps": 3},
	"GET /a/{sqid}/apps/shop/instances":                     {"Get accounts": 1, "Get apps": 4, "Get control": 3, "Get status": 2, "List apps": 1, "List control": 1, "List status": 1},
	"GET /a/{sqid}/apps/shop/instances/eu.shop.example.com": {"Get accounts": 1, "Get apps": 3, "List apps": 1},
	"GET /a/{sqid}/apps/shop/settings":                      {"Get accounts": 1, "Get apps": 10, "Get status": 2, "List apps": 5, "List control": 1, "List domains": 1, "List status": 1},
}

// TestRegionLabelsAddNoStoreReads (spec §7, labels R2-1): no request makes a
// store call the base did not, and /list makes none at all. A request may
// make fewer (Task 10 drops the Running tab's second edges read).
func TestRegionLabelsAddNoStoreReads(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	writeBudgetEdges(t, tb)
	tb.fx.srv.refreshRegionNames(context.Background(), nil, time.Now())
	got := measureBudget(t, tb)
	if len(regionBudgetBaseline) == 0 {
		t.Fatalf("no baseline yet: at the branch base, paste this as regionBudgetBaseline:\n%#v", got)
	}
	for req, calls := range got {
		want, ok := regionBudgetBaseline[req]
		if !ok {
			t.Errorf("%s has no baseline", req)
			continue
		}
		for op, n := range calls {
			if n > want[op] {
				t.Errorf("%s: %d %q calls, %d at the base: the labels added a store call", req, n, op, want[op])
			}
		}
	}
	if calls := got["CLI /api/cli/apps/{sqid}/list"]; len(calls) != 0 {
		t.Errorf("/list made store calls %v, want none", calls)
	}
}

// plainAppListBaseline is GET /api/cli/apps's body at the branch base,
// pasted from Step 2's failing run. The labels never touch that door (§10).
const plainAppListBaseline = "{\"accounts\":[{\"apps\":[\"kass\"],\"name\":\"ops\",\"role\":\"owner\",\"sqid\":\"bab\"},{\"apps\":[\"shop\"],\"name\":\"Shop\",\"role\":\"owner\",\"sqid\":\"mtz\"}]}\n"

func TestPlainAppListIsUnchanged(t *testing.T) {
	tb := newTwoBoxes(t)
	tb.setUp(t, true)
	code, _, body := rawReq(t, http.MethodGet, tb.fx.ts.URL+"/api/cli/apps", tb.token, "")
	if code != http.StatusOK {
		t.Fatalf("/api/cli/apps = %d %s", code, body)
	}
	if plainAppListBaseline == "" {
		t.Fatalf("no baseline yet: at the branch base, paste this as plainAppListBaseline:\n%q", body)
	}
	if body != plainAppListBaseline {
		t.Fatalf("GET /api/cli/apps changed:\n got %q\nwant %q", body, plainAppListBaseline)
	}
}
