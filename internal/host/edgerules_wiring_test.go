package host

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/edge"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// agentFunc is the body of the top-level func name in file.
func agentFunc(t *testing.T, fset *token.FileSet, file, name string) *ast.BlockStmt {
	t.Helper()
	f, err := parser.ParseFile(fset, file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range f.Decls {
		if fd, ok := d.(*ast.FuncDecl); ok && fd.Name.Name == name {
			return fd.Body
		}
	}
	t.Fatalf("no func %s in %s", name, file)
	return nil
}

// readyHook is runAgent's ready hook: the func literal passed to
// edge.RunWithActivatorReady.
func readyHook(t *testing.T, fset *token.FileSet) *ast.FuncLit {
	t.Helper()
	var hook *ast.FuncLit
	ast.Inspect(agentFunc(t, fset, "agent.go", "runAgent"), func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := c.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "RunWithActivatorReady" {
			for _, a := range c.Args {
				if fl, ok := a.(*ast.FuncLit); ok {
					hook = fl
				}
			}
		}
		return true
	})
	if hook == nil {
		t.Fatal("runAgent no longer hands edge.RunWithActivatorReady a ready hook; update this test")
	}
	return hook
}

// edgeRulesCallName is a call's function name: f for f(...), Sel for x.Sel(...).
func edgeRulesCallName(c *ast.CallExpr) string {
	switch f := c.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// TestReadyHookArmsEdgeRulesFirst pins the startup order (Astra R1 P1-2):
// the ready hook arms edge rules (armEdgeRules) as its first statement,
// before the tunnel and link loops start and before anything else is
// handed the edge, so the first request either channel delivers is
// checked. A full channel witness through the hook itself is not
// practical (the hook is a closure over runAgent's whole startup);
// TestArmedBeforeDeliveryLinkWitness shows what this order buys.
func TestReadyHookArmsEdgeRulesFirst(t *testing.T) {
	fset := token.NewFileSet()
	hook := readyHook(t, fset)
	if len(hook.Body.List) == 0 {
		t.Fatal("the ready hook is empty")
	}
	first, ok := hook.Body.List[0].(*ast.ExprStmt)
	call, _ := func() (*ast.CallExpr, bool) {
		if !ok {
			return nil, false
		}
		c, ok := first.X.(*ast.CallExpr)
		return c, ok
	}()
	if call == nil || edgeRulesCallName(call) != "armEdgeRules" {
		t.Errorf("the ready hook's first statement is not armEdgeRules (%s)", fset.Position(hook.Body.List[0].Pos()))
	}
	at := map[string]token.Pos{}
	ast.Inspect(hook.Body, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok {
			if name := edgeRulesCallName(c); name != "" && at[name] == token.NoPos {
				at[name] = c.Pos()
			}
		}
		return true
	})
	if at["armEdgeRules"] == token.NoPos {
		t.Fatal("the ready hook never calls armEdgeRules")
	}
	for _, later := range []string{"tunnelLoop", "linkLoop", "EnableEdgeRules"} {
		if at[later] != token.NoPos && at[later] < at["armEdgeRules"] {
			t.Errorf("%s (%s) comes before armEdgeRules", later, fset.Position(at[later]))
		}
	}
	for _, must := range []string{"tunnelLoop", "linkLoop"} {
		if at[must] == token.NoPos {
			t.Errorf("the ready hook no longer starts %s; update this test", must)
		}
	}
}

// TestArmedBeforeDeliveryLinkWitness: with a rules row already on the box,
// an edge armed by armEdgeRules before the link loop starts checks the
// first request the link delivers: the private path is 404 and the app
// never sees it. Started the other way round, the same first request
// reaches the app, which is the defect the order in the ready hook
// prevents (Astra R1 P1-2).
func TestArmedBeforeDeliveryLinkWitness(t *testing.T) {
	for _, armFirst := range []bool{true, false} {
		name := "armed first"
		if !armFirst {
			name = "loop first"
		}
		t.Run(name, func(t *testing.T) {
			w := newLinkWorld(t, true, map[string]string{"shop": "shop"})
			if err := w.homeReg.SetEdgeRules(context.Background(), registry.EdgeRulesRow{Account: linkHomeAcct, App: "shop",
				Rules: []byte(`{"schema":1,"headers":[],"paths":["/__internal"]}`)}); err != nil {
				t.Fatal(err)
			}
			if armFirst {
				armEdgeRules(t.Context(), w.home, w.homeReg)
			}
			w.startLoop(t)
			w.waitConnected(t)
			resp, body := w.via(t, "GET", "shop", "/__internal/x", nil, "")
			seen := len(w.apps["shop"].requests())
			if armFirst {
				wantStatus(t, "the first linked request", resp, body, http.StatusNotFound, "404 page not found")
				if seen != 0 {
					t.Fatalf("the app saw %d request(s) for its private path", seen)
				}
				return
			}
			if resp.StatusCode == http.StatusNotFound || seen != 1 {
				t.Fatalf("loop first: %d, app saw %d; the witness no longer shows the unarmed window", resp.StatusCode, seen)
			}
		})
	}
}

// ciEdgeRulesRows reports whether the CI world's two apps have rows.
func ciEdgeRulesRows(t *testing.T, w *ciWorld, reg *registry.Registry) {
	t.Helper()
	for _, app := range []string{"shop", "cafe"} {
		wantEdgeRulesRow(t, reg, w.acct, app, emptyEdgeRules, false)
	}
}

// The fast loop's pass set runs the edge-rules leg: a full pass over the
// routes its reconcile minted leaves each app a row (Astra R1 P2
// witnesses). Not parallel: it arms the process's change watch.
func TestPassLegsRunEdgeRules(t *testing.T) {
	w := newCIWorld(t)
	armView(t, w.live)
	reg := restartTestRegistry(t)
	rcfg := ciReconcileConfig(t)
	legs := &passLegs{store: w.live, reg: reg, optDir: t.TempDir(), dd: t.TempDir(),
		cfg: func() provision.ReconcileConfig { return rcfg }}
	legs.full(t.Context())
	ciEdgeRulesRows(t, w, reg)
}

// The 5-minute instances floor runs the edge-rules leg too.
func TestInstancesFloorPassRunsEdgeRules(t *testing.T) {
	w := newCIWorld(t)
	reg := restartTestRegistry(t)
	rcfg := ciReconcileConfig(t)
	instancesFloorPass(t.Context(), w.live, reg, rcfg, nil, func(context.Context) error { return nil }, false)
	ciEdgeRulesRows(t, w, reg)
}

// seedEdgeRules publishes the store for the fetcher and fills the rows of
// the apps already routed; fastConvergeLoop calls it as soon as its store
// opens, before anything else it does with the store. Not parallel: it
// publishes the process's fetcher store.
func TestFastConvergeLoopSeedsEdgeRules(t *testing.T) {
	prev := edgeRulesStoreRef.Load()
	edgeRulesStoreRef.Store(nil)
	t.Cleanup(func() { edgeRulesStoreRef.Store(prev) })
	s := release.NewDirStore(t.TempDir())
	putEdgeRules(t, s, "bab", "shop", realEdgeRules)
	reg := telemetryRoutes(t, "bab", "shop")
	<-seedEdgeRules(t.Context(), s, reg)
	if edgeRulesStore() != release.Store(s) {
		t.Fatal("the seed did not publish its store for the fetcher")
	}
	wantEdgeRulesRow(t, reg, "bab", "shop", realEdgeRules, false)

	fset := token.NewFileSet()
	body := agentFunc(t, fset, "agent.go", "fastConvergeLoop")
	openAt, seedAt := token.NoPos, token.NoPos
	var seedStore ast.Expr
	ast.Inspect(body, func(n ast.Node) bool {
		c, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		switch edgeRulesCallName(c) {
		case "openDeployStore":
			if openAt == token.NoPos {
				openAt = c.Pos()
			}
		case "seedEdgeRules":
			if seedAt == token.NoPos {
				seedAt = c.Pos()
				if len(c.Args) == 3 {
					seedStore = c.Args[1]
				}
			}
		}
		return true
	})
	if seedAt == token.NoPos || openAt == token.NoPos || seedAt < openAt {
		t.Fatal("fastConvergeLoop does not seed the edge rules after opening its store")
	}
	if id, ok := seedStore.(*ast.Ident); !ok || id.Name != "store" {
		t.Fatal("fastConvergeLoop seeds the edge rules with something other than the store it opened")
	}
}

// edgeRulesBoxEnvs are the box environments the fleet exclusion is judged
// on (#1689 R3 P1-4): fleet membership by role and placement, whatever the
// deploy store. asBox clears every variable the predicate reads first.
var edgeRulesBoxEnvs = map[string]struct {
	fleet bool
	env   map[string]string
}{
	"fleet box on the store door": {true, map[string]string{"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "box-a"}},
	"fleet box on a directory": {true, map[string]string{"CARLOS_DEPLOYMENT_DIR": "/srv/deploy",
		"CARLOS_FLEET": "pi", "CARLOS_FLEET_BOX": "box-a"}},
	"fleet box with an invalid identity": {true, map[string]string{"CARLOS_FLEET": "pi",
		"CARLOS_TUNNEL_NAME": "legacy-box"}},
	"fleet placement, no fleet set": {true, map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "deploy",
		"CARLOS_REGION": "fleet/pi"}},
	"region box on a bucket":    {false, map[string]string{"CARLOS_DEPLOYMENT_BUCKET": "deploy", "CARLOS_REGION": "eu"}},
	"region box on a directory": {false, map[string]string{"CARLOS_DEPLOYMENT_DIR": "/srv/deploy"}},
}

// asBox sets the process environment to env, every variable the fleet
// predicate reads cleared first.
func asBox(t *testing.T, env map[string]string) {
	t.Helper()
	for _, k := range []string{"CARLOS_DEPLOYMENT_BUCKET", "CARLOS_DEPLOYMENT_DIR", "CARLOS_FLEET",
		"CARLOS_FLEET_BOX", "CARLOS_TUNNEL_NAME", "CARLOS_REGION"} {
		t.Setenv(k, env[k])
	}
}

// Fleet boxes are out of edge rules v1 (#1689 R2 C2, R3 P1-4): through the
// production wiring, a box on a fleet by role or placement, whatever its
// deploy store, leaves its edge unarmed and its seed and both pass legs
// read and write nothing. A region box, on a bucket or a directory, arms.
// Not parallel: it sets the process environment and the fetcher's store.
func TestFleetBoxRunsNoEdgeRules(t *testing.T) {
	for name, box := range edgeRulesBoxEnvs {
		t.Run(name, func(t *testing.T) {
			asBox(t, box.env)
			if box.fleet {
				fleetBoxRunsNoEdgeRules(t)
			} else {
				regionBoxArmsEdgeRules(t)
			}
		})
	}
}

// regionBoxArmsEdgeRules: the production arm makes an app with no row
// pending, and the seed publishes its store for the fetcher.
func regionBoxArmsEdgeRules(t *testing.T) {
	prev := edgeRulesStoreRef.Load()
	edgeRulesStoreRef.Store(nil)
	t.Cleanup(func() { edgeRulesStoreRef.Store(prev) })
	reg := edgesTestRegistry(t)
	if err := reg.Upsert(registry.Route{Host: "shop.example.com", Kind: "instance", Account: "bab", App: "shop",
		Status: "ready", Addr: "127.0.0.1:1"}); err != nil {
		t.Fatal(err)
	}
	e, err := edge.New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	armEdgeRules(t.Context(), e, reg)
	w := httptest.NewRecorder()
	e.ServeHTTP(w, httptest.NewRequest("GET", "http://shop.example.com/", nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Carlos-Answer") != "edge-rules-pending" {
		t.Fatalf("GET with no row = %d (%s), want pending: a region box's edge was not armed",
			w.Code, w.Header().Get("X-Carlos-Answer"))
	}
	<-seedEdgeRules(t.Context(), release.NewDirStore(t.TempDir()), telemetryRoutes(t, "bab", "shop"))
	if edgeRulesStore() == nil {
		t.Fatal("a region box's seed published no store for the fetcher")
	}
}

// fleetBoxRunsNoEdgeRules: an app with no row is served, a row's private
// path is not enforced, and the seed and both pass legs write no row.
func fleetBoxRunsNoEdgeRules(t *testing.T) {
	prev := edgeRulesStoreRef.Load()
	edgeRulesStoreRef.Store(nil)
	t.Cleanup(func() { edgeRulesStoreRef.Store(prev) })

	t.Run("edge unarmed", func(t *testing.T) {
		app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Write([]byte("app " + r.URL.Path))
		}))
		t.Cleanup(app.Close)
		reg := edgesTestRegistry(t)
		for _, name := range []string{"shop", "cafe"} {
			if err := reg.Upsert(registry.Route{Host: name + ".example.com", Kind: "instance", Account: "bab", App: name,
				Status: "ready", Addr: app.Listener.Addr().String()}); err != nil {
				t.Fatal(err)
			}
		}
		setEdgeRulesRow(t, reg, "bab", "cafe", realEdgeRules, false)
		e, err := edge.New(reg, nil)
		if err != nil {
			t.Fatal(err)
		}
		armEdgeRules(t.Context(), e, reg)
		for _, target := range []string{"http://shop.example.com/", "http://cafe.example.com/__internal/x"} {
			w := httptest.NewRecorder()
			e.ServeHTTP(w, httptest.NewRequest("GET", target, nil))
			if w.Code != http.StatusOK || !strings.HasPrefix(w.Body.String(), "app /") {
				t.Fatalf("GET %s = %d %q (%s), want the app's answer: a fleet box's edge was armed",
					target, w.Code, w.Body.String(), w.Header().Get("X-Carlos-Answer"))
			}
		}
	})

	t.Run("seed", func(t *testing.T) {
		s := release.NewDirStore(t.TempDir())
		putEdgeRules(t, s, "bab", "shop", realEdgeRules)
		reg := telemetryRoutes(t, "bab", "shop")
		<-seedEdgeRules(t.Context(), s, reg)
		if edgeRulesStore() != nil {
			t.Fatal("a fleet box's seed published a store for the fetcher")
		}
		if row, ok := edgeRulesRowOf(t, reg, "bab", "shop"); ok {
			t.Fatalf("a fleet box's seed wrote %+v", row)
		}
	})

	t.Run("pass legs", func(t *testing.T) {
		w := newCIWorld(t)
		reg := restartTestRegistry(t)
		rcfg := ciReconcileConfig(t)
		legs := &passLegs{store: w.live, reg: reg, optDir: t.TempDir(), dd: t.TempDir(),
			cfg: func() provision.ReconcileConfig { return rcfg }}
		legs.full(t.Context())
		instancesFloorPass(t.Context(), w.live, reg, rcfg, nil, func(context.Context) error { return nil }, false)
		if routes, err := reg.List(); err != nil || len(routes) == 0 {
			t.Fatalf("the passes minted no routes (%v): the witness shows nothing", err)
		}
		rows, err := reg.ListEdgeRules()
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 0 {
			t.Fatalf("a fleet box's pass legs wrote edge-rules rows: %+v", rows)
		}
	})
}
