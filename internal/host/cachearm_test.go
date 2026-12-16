package host

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/assetcache"
	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/pageindex"
)

// The edge caches arm after the bind (v0.47.0 flagship incident, amadan
// discussion #421 on carlos/platform). The ready hook used to open the asset
// store (every entry's .meta read) and the page index (every page object
// deleted) before the edge listened: 37 s on a store of 34,555 entries, so
// the release gate's 20 s ran out and the update rolled back.

// fakeCacheEdge stands in for the *edge.Edge armEdgeCaches arms: it holds
// the OnServing work until serve, and ArmUnlessStopping and stop share one
// mutex, as the edge's handoff and beginShutdown do.
type fakeCacheEdge struct {
	assets  *enableRecorder
	onAsset func() // called inside the asset handoff, after the recorder

	mu        sync.Mutex // the handoff mutex
	stopping  bool
	onServing []func()
	published *pageindex.Index
	publishes int
	reloads   int
	opening   []bool
	images    []edge.ImageResizeConfig
}

func newFakeCacheEdge() *fakeCacheEdge { return &fakeCacheEdge{assets: &enableRecorder{}} }

func (f *fakeCacheEdge) EnableAssetCache(s *assetcache.Store, local edge.LocalAssets) {
	f.assets.enable(s, local)
	if f.onAsset != nil {
		f.onAsset()
	}
}

func (f *fakeCacheEdge) PublishPageIndex(x *pageindex.Index) {
	f.published = x
	f.publishes++
	f.opening = append(f.opening, false)
}

func (f *fakeCacheEdge) ReloadAfterPageArm() { f.reloads++ }

func (f *fakeCacheEdge) SetPageCacheOpening(on bool) { f.opening = append(f.opening, on) }

func (f *fakeCacheEdge) EnableImageResize(c edge.ImageResizeConfig) { f.images = append(f.images, c) }

func (f *fakeCacheEdge) OnServing(fn func()) { f.onServing = append(f.onServing, fn) }

// serve runs the OnServing work, as the edge does once it serves.
func (f *fakeCacheEdge) serve() {
	for _, fn := range f.onServing {
		go fn()
	}
}

func (f *fakeCacheEdge) ArmUnlessStopping(fn func()) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.stopping {
		return false
	}
	fn()
	return true
}

// stop is beginShutdown's half: it waits out a handoff in progress.
func (f *fakeCacheEdge) stop() { f.mu.Lock(); f.stopping = true; f.mu.Unlock() }

// stopInside is stop from inside a handoff, which already holds the mutex.
func (f *fakeCacheEdge) stopInside() { f.stopping = true }

var _ edgeCacheTarget = (*edge.Edge)(nil)

func bothCachesEnv(k string) string {
	switch k {
	case "CARLOS_ASSET_CACHE", "CARLOS_PAGE_CACHE":
		return "1"
	}
	return ""
}

// H1 and H2: armEdgeCaches sets the page-cache-opening state at once and
// returns; it touches the store only once the edge serves, then arms both
// caches, and publishing the index ends the opening state.
func TestArmEdgeCachesWaitsForServing(t *testing.T) {
	w := catchingWorld(t)
	p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	asked := make(chan struct{}, 1)
	fs := askedFS{asked: asked, fs: roomyFS}
	f := newFakeCacheEdge()
	done := armEdgeCaches(t.Context(), bothCachesEnv, t.TempDir(), fs, p, imageHelper{}, f)
	if fmt.Sprint(f.opening) != "[true]" {
		t.Fatalf("opening state %v before serving, want [true]", f.opening)
	}
	select {
	case <-asked:
		t.Fatal("the asset store was touched before the edge served")
	case <-done:
		t.Fatal("arming finished before the edge served")
	default:
	}
	f.serve()
	<-done
	if f.assets.calls != 1 || f.assets.store == nil || f.publishes != 1 || f.published == nil || f.reloads != 1 {
		t.Fatalf("after serving: %d asset arming(s), %d page publication(s), %d reload(s); want one each", f.assets.calls, f.publishes, f.reloads)
	}
	if fmt.Sprint(f.opening) != "[true false]" {
		t.Fatalf("opening state %v, want set then ended by the publication", f.opening)
	}
	if p.active() == nil {
		t.Fatal("the policy does not publish after the store opened and armed")
	}
}

// askedFS says when Space is first asked: the first touch of the store.
type askedFS struct {
	asked chan struct{}
	fs    assetcache.FS
}

func (f askedFS) Space(dir string) (uint64, uint64, error) {
	select {
	case f.asked <- struct{}{}:
	default:
	}
	return f.fs.Space(dir)
}

// H1: a page cache that will not arm (here, no asset cache under it) ends
// the opening state; a box without the page cache never sets it.
func TestArmEdgeCachesOpeningEndsWhenThePageCacheWillNotArm(t *testing.T) {
	pagesOnly := func(k string) string {
		if k == "CARLOS_PAGE_CACHE" {
			return "1"
		}
		return ""
	}
	f := newFakeCacheEdge()
	done := armEdgeCaches(t.Context(), pagesOnly, t.TempDir(), roomyFS, nil, imageHelper{}, f)
	f.serve()
	<-done
	if fmt.Sprint(f.opening) != "[true false]" || f.publishes != 0 {
		t.Fatalf("opening state %v, %d publication(s); want set then ended, none published", f.opening, f.publishes)
	}
	f = newFakeCacheEdge()
	done = armEdgeCaches(t.Context(), func(string) string { return "" }, t.TempDir(), roomyFS, nil, imageHelper{}, f)
	f.serve()
	<-done
	if len(f.opening) != 0 {
		t.Fatalf("opening state %v on a box without the page cache", f.opening)
	}
}

// gatedFS answers Space only once gate is closed: an open that is slow to
// start.
type gatedFS struct {
	entered chan struct{} // closed when Space is first entered; may be nil
	gate    <-chan struct{}
	fs      assetcache.FS
}

func (f gatedFS) Space(dir string) (uint64, uint64, error) {
	if f.entered != nil {
		select {
		case <-f.entered:
		default:
			close(f.entered)
		}
	}
	<-f.gate
	return f.fs.Space(dir)
}

// H5: an open that completes after the shutdown began hands nothing over:
// no cache on the edge, no publication permit, no page index, and the
// opening state stays (the LRU stays off for instances while the edge
// drains). The shutdown starts while the open is blocked; the open is then
// released across it.
func TestArmEdgeCachesHandoffAcrossShutdown(t *testing.T) {
	w := catchingWorld(t)
	p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	gate, entered := make(chan struct{}), make(chan struct{})
	f := newFakeCacheEdge()
	done := armEdgeCaches(t.Context(), bothCachesEnv, t.TempDir(), gatedFS{entered: entered, gate: gate, fs: roomyFS}, p, imageHelper{}, f)
	f.serve()
	<-entered // the open is under way
	f.stop()
	close(gate)
	<-done
	if f.assets.calls != 0 || f.publishes != 0 || f.reloads != 0 {
		t.Fatalf("after the shutdown began: %d asset arming(s), %d publication(s), %d reload(s); want none", f.assets.calls, f.publishes, f.reloads)
	}
	if p.active() != nil {
		t.Fatal("a policy whose store was never handed over publishes")
	}
	if fmt.Sprint(f.opening) != "[true]" {
		t.Fatalf("opening state %v: the shutdown path ended it", f.opening)
	}

	// The shutdown begins right after the asset handoff: the asset cache
	// is the edge's, the page index is neither opened nor published.
	f = newFakeCacheEdge()
	f.onAsset = f.stopInside
	p = armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	done = armEdgeCaches(t.Context(), bothCachesEnv, t.TempDir(), roomyFS, p, imageHelper{}, f)
	f.serve()
	<-done
	if f.assets.calls != 1 || p.active() == nil {
		t.Fatalf("the asset handoff before the shutdown: %d arming(s), publishing %v", f.assets.calls, p.active() != nil)
	}
	if f.publishes != 0 || fmt.Sprint(f.opening) != "[true]" {
		t.Fatalf("after the shutdown began: %d publication(s), opening state %v", f.publishes, f.opening)
	}
}

// readyHookOnPath is every call the agent's ready hook makes on its own
// goroutine, before edge.RunWithActivatorReady binds :80 and :443, with
// why it is bounded. A step that can scale with the data on disk or wait
// on the network does not belong here: hand it to a goroutine (the caches,
// armEdgeCaches) or bound it. A new synchronous call fails
// TestReadyHookKeepsTheBindFast until it is added with its reason.
var readyHookOnPath = map[string]string{
	"act.SetHeldWakeHook":      "field store",
	"analytics.NewMeter":       "constructor; the day salt is read on first use, not here",
	"armDutyView":              "two setters; its callback only starts verifyAssignLoop on a goroutine",
	"armEdgeCaches":            "starts the asset store and page index opens on a goroutine and returns",
	"armEdgeRules":             "stays before the bind on purpose: the fail-closed edge-rules gate must be armed before any request; one Reload of the local registry, as New's own, timed as \"edge rules\" on the listeners line (EnableEdgeRules, H4); fetches run on goroutines",
	"armedGroupReaders.Store":  "atomic store",
	"armedSigninMirror.Store":  "atomic store",
	"backhaulShedSource.Store": "atomic store",
	"boxImageHelper":           "struct literal",
	"dataDir":                  "environment",
	"demoEdge.Store":           "atomic store",
	"drainSocketServed":        "environment",
	"dutyView":                 "returns a closure",
	"e.EnableAnalytics":        "field store",
	"e.EnableErrors":           "field store",
	"e.EnableRequestRecords":   "field store",
	"e.EnableUsage":            "field store",
	"e.SetDemoBoxLabel":        "field store",
	"e.SetDemoTraffic":         "field store",
	"e.SetHAIngressLookup":     "field store",
	"e.SetPeerDrainedHook":     "field store",
	"e.SetPeerUndrainedHook":   "field store",
	"e.SetPlanDisabledFor":     "field store",
	"e.SetPlanGovernedFor":     "field store",
	"e.SetPlanThrottleFor":     "field store",
	"e.SetRateCeilingFor":      "field store",
	"e.SigninMirror":           "field read; EnableStatic built and started the mirror before the hook",
	"geoIPAlertSource.Store":   "atomic store",
	"geoIPSource.Store":        "atomic store",
	"groupReferenced":          "environment",
	"healthWG.Add":             "counter",
	"heldStreamsSource.Store":  "atomic store",
	"ingress.setEdge":          "field store",
	"layoutReload.Store":       "atomic store",
	"linkBoxLabel":             "environment and /etc/machine-id; on a group box the IMDS identity, cached since the start and bounded by a 2 s client",
	"newAgentDrainSocket":      "struct literal",
	"newDrainDriver":           "struct literal",
	"newRequestRecorder":       "constructor; the day salt is read on first use, not here",
	"newStartupLog":            "constructor",
	"newStartupLog().at":       "one log line",
	"newUsageMeter":            "constructor and environment",
	"planAwakeThrottled.Store": "atomic store",
	"traffic.counter":          "nil check",
	"publishReplicaSources":    "atomic stores",
	"readMachineID":            "reads /etc/machine-id",
	"resolveFleetIdentity":     "environment",
	"setAnalyticsSink":         "atomic store",
	"setAssetOwnersSource":     "atomic store",
	"setProtectionSink":        "atomic store",
	"setUpstreamSource":        "atomic store",
	"staticTreeSource.Store":   "atomic store",
	"status.Label":             "hashes the machine id",
	"svc.SetDrainingSource":    "field store",
	"svc.SetPeerDrainView":     "field store",
	"time.NewTicker":           "timer",
}

// onPathNever are calls that scale with the data on disk and so must never
// run on the ready hook's own goroutine.
var onPathNever = []string{"armEdgeAssetCache", "armEdgePageCache", "assetcache.Open", "pageindex.Open"}

// agentReadyHook is the agent's ready hook, parsed from agent.go.
func agentReadyHook(t *testing.T) *ast.FuncLit {
	t.Helper()
	return readyHookIn(t, token.NewFileSet())
}

func readyHookIn(t *testing.T, fset *token.FileSet) *ast.FuncLit {
	t.Helper()
	f, err := parser.ParseFile(fset, "agent.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var hook *ast.FuncLit
	ast.Inspect(f, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if s, ok := c.Fun.(*ast.SelectorExpr); ok && s.Sel.Name == "RunWithActivatorReady" {
			if x, ok := s.X.(*ast.Ident); ok && x.Name == "edge" && len(c.Args) >= 4 {
				if fl, ok := c.Args[3].(*ast.FuncLit); ok {
					if hook != nil {
						t.Fatal("agent.go hands edge.RunWithActivatorReady more than one ready hook")
					}
					hook = fl
				}
			}
		}
		return true
	})
	if hook == nil {
		t.Fatal("agent.go no longer hands edge.RunWithActivatorReady a function literal as its ready hook; update this guard")
	}
	return hook
}

// readyHookCalls is every call the agent's ready hook (the function literal
// runAgent hands edge.RunWithActivatorReady) makes on its own goroutine:
// calls under a go statement, and calls inside a function literal (which
// runs later, or on another goroutine, when it runs at all), are not on
// the path. A function literal handed to a call that runs it at once
// (armDutyView) is that call's to bound, and its entry says how.
func readyHookCalls(t *testing.T) (map[string]token.Position, *token.FileSet) {
	t.Helper()
	fset := token.NewFileSet()
	hook := readyHookIn(t, fset)
	calls := map[string]token.Position{}
	var walk func(ast.Node)
	walk = func(root ast.Node) {
		ast.Inspect(root, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.FuncLit:
				return false
			case *ast.GoStmt:
				// The go statement's function value and arguments are
				// evaluated here, on the hook's goroutine; only the call
				// itself runs elsewhere.
				if s, ok := n.Call.Fun.(*ast.SelectorExpr); ok {
					walk(s.X)
				}
				for _, a := range n.Call.Args {
					walk(a)
				}
				return false
			case *ast.CallExpr:
				name := types.ExprString(n.Fun)
				switch name {
				case "len", "make", "append", "new":
					return true
				}
				if _, ok := calls[name]; !ok {
					calls[name] = fset.Position(n.Pos())
				}
			}
			return true
		})
	}
	walk(hook.Body)
	return calls, fset
}

// TestReadyHookKeepsTheBindFast fails when the agent's ready hook gains a
// synchronous call nobody has said is bounded, or calls a cache open on
// its own goroutine again: nothing listens on :80 or :443 until the hook
// returns (RunWithActivatorReady), and a release gate rolls back an update
// whose edge does not bind within 20 s.
func TestReadyHookKeepsTheBindFast(t *testing.T) {
	calls, _ := readyHookCalls(t)
	var names []string
	for n := range calls {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		for _, never := range onPathNever {
			if n == never {
				t.Errorf("%s: the ready hook calls %s on the path to the bind; hand it to armEdgeCaches", calls[n], n)
			}
		}
		if _, ok := readyHookOnPath[n]; !ok {
			t.Errorf("%s: the ready hook calls %s before the edge binds; if it is O(1) or bounded add it to readyHookOnPath with why, otherwise run it on a goroutine", calls[n], n)
		}
	}
	if _, ok := calls["armEdgeCaches"]; !ok {
		t.Error("the ready hook no longer arms the edge caches through armEdgeCaches")
	}
	if testing.Verbose() {
		for _, n := range names {
			t.Logf("%s %s", calls[n], n)
		}
	}
}

// H1 (Fable r2 m4): a page index that will not open leaves the opt-in
// marks unread, so the opening state stays and instances stay off the LRU.
func TestArmEdgeCachesOpeningStaysOnAPageIndexError(t *testing.T) {
	w := catchingWorld(t)
	p := armAssetPolicy(armedAssetEnv, w.reg, w.auth, w.cache, w.servingBuild)
	data := t.TempDir()
	// A file where the mark directory goes: the page index cannot open.
	if err := os.WriteFile(filepath.Join(data, pageCacheDirName), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFakeCacheEdge()
	done := armEdgeCaches(t.Context(), bothCachesEnv, data, roomyFS, p, imageHelper{}, f)
	f.serve()
	<-done
	if f.assets.calls != 1 || f.publishes != 0 {
		t.Fatalf("%d asset arming(s), %d publication(s); want the asset cache alone", f.assets.calls, f.publishes)
	}
	if fmt.Sprint(f.opening) != "[true]" {
		t.Fatalf("opening state %v after a page index error, want it kept", f.opening)
	}
}

// H9: in the agent's ready hook the caches are armed (the opening state
// set) right after the edge-rules gate, before any statement can hand the
// edge to a request handler (the tunnel and link loops, the door, the
// drain socket): the hook's first two statements, in that order.
func TestReadyHookArmsTheCachesBeforeAnyHandler(t *testing.T) {
	hook := agentReadyHook(t)
	if len(hook.Body.List) < 2 {
		t.Fatal("the ready hook is too short")
	}
	for i, want := range []string{"armEdgeRules", "armEdgeCaches"} {
		es, ok := hook.Body.List[i].(*ast.ExprStmt)
		var name string
		if ok {
			if c, ok := es.X.(*ast.CallExpr); ok {
				name = types.ExprString(c.Fun)
			}
		}
		if name != want {
			t.Fatalf("the ready hook's statement %d calls %q, want %s: the cache state must be set before anything can dispatch a request", i+1, name, want)
		}
	}
}
