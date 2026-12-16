package console

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// Set's bucket calls and the one wrapper they go through (#852, Paul's
// ruling R16; signin_calls.go).

// TestSigninSetCallsGoThroughTheWrapper (source): nothing reachable from set
// or its touch names the deployment store except signinReads, which wraps
// it, or to ask whether it is there at all. A call to a helper that reads
// the store itself (readRecord, observeRecord and the like) is found through
// the helper's own body.
func TestSigninSetCallsGoThroughTheWrapper(t *testing.T) {
	fset, files := consoleSourceFiles(t)
	decls := map[string][]*ast.FuncDecl{}
	for _, f := range files {
		for _, d := range f.Decls {
			if fd, ok := d.(*ast.FuncDecl); ok && fd.Body != nil {
				decls[fd.Name.Name] = append(decls[fd.Name.Name], fd)
			}
		}
	}
	allowed := map[string]bool{"signinReads": true}
	seen := map[string]bool{}
	var visit func(name string)
	visit = func(name string) {
		if seen[name] || len(decls[name]) == 0 {
			return
		}
		seen[name] = true
		for _, fd := range decls[name] {
			ok := map[ast.Node]bool{} // uses that only ask about the store
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.BinaryExpr:
					if id, isID := n.Y.(*ast.Ident); isID && id.Name == "nil" {
						ok[n.X] = true
					}
				case *ast.CallExpr:
					if sel, isSel := n.Fun.(*ast.SelectorExpr); isSel && sel.Sel.Name == "HasAtomicConditionalPut" && len(n.Args) == 1 {
						ok[n.Args[0]] = true
					}
					switch fn := n.Fun.(type) {
					case *ast.Ident:
						visit(fn.Name)
					case *ast.SelectorExpr:
						if id, isID := fn.X.(*ast.Ident); isID && id.Name == "s" {
							visit(fn.Sel.Name)
						}
					}
				case *ast.SelectorExpr:
					if x, isSel := n.X.(*ast.SelectorExpr); isSel && x.Sel.Name == "cfg" && n.Sel.Name == "Releases" && !ok[n] && !allowed[name] {
						t.Errorf("%s: %s, reachable from set, uses the store without the wrapper", fset.Position(n.Pos()), name)
					}
				}
				return true
			})
		}
	}
	visit("signinSet")
	visit("signinTouchAfterPassword")
	for _, want := range []string{"signinSetCheck", "signinOneRecord", "signinOnlyRecord", "signinTouchOnce", "signinFloorReads",
		"signinChannelFloor", "signinBoxFloor", "signinCapRecords", "signinClaimsRefusal", "signinIndexContinuous", "signinSetHold",
		"signinAppRefusal", "observeRecordIn", "readRecordIn", "listRecordsCompleteIn"} {
		if !seen[want] {
			t.Errorf("the walk from set did not reach %s", want)
		}
	}
}

// signinMarkedStore refuses every call that did not come through the
// wrapper, and counts those that did.
type signinMarkedStore struct {
	release.Store
	ok, refused atomic.Int64
	refusedKeys atomic.Pointer[[]string]
}

func (*signinMarkedStore) AtomicConditionalPut() {}

func (m *signinMarkedStore) check(ctx context.Context, what string) error {
	if ctx.Value(signinCallKey{}) == nil {
		m.refused.Add(1)
		keys := []string{what}
		if old := m.refusedKeys.Load(); old != nil {
			keys = append(slices.Clone(*old), what)
		}
		m.refusedKeys.Store(&keys)
		return errors.New("a call without the wrapper: " + what)
	}
	m.ok.Add(1)
	return nil
}

func (m *signinMarkedStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := m.check(ctx, "GET "+key); err != nil {
		return nil, "", err
	}
	return m.Store.Get(ctx, key)
}

func (m *signinMarkedStore) Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) {
	if err := m.check(ctx, "PUT "+key); err != nil {
		return "", err
	}
	return m.Store.Put(ctx, key, body, ifMatch)
}

func (m *signinMarkedStore) List(ctx context.Context, prefix string) ([]string, error) {
	if err := m.check(ctx, "LIST "+prefix); err != nil {
		return nil, err
	}
	return m.Store.List(ctx, prefix)
}

func (m *signinMarkedStore) ListDirs(ctx context.Context, prefix string) ([]string, error) {
	if err := m.check(ctx, "LISTDIRS "+prefix); err != nil {
		return nil, err
	}
	return m.Store.ListDirs(ctx, prefix)
}

func (m *signinMarkedStore) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	if err := m.check(ctx, "LISTMOD "+prefix); err != nil {
		return nil, err
	}
	return m.Store.(release.ModLister).ListMod(ctx, prefix)
}

// TestSigninSetCallsAreMarked: a set that touches and is told to wait, then
// one that commits, every bucket call made through a store that refuses
// calls the wrapper did not make.
func TestSigninSetCallsAreMarked(t *testing.T) {
	fx := newSigninSetFx(t)
	ctx := context.Background()
	acct := &Account{ID: fx.acctID, Sqid: fx.acct}
	fx.rawRecord(t, func(m map[string]any) { delete(m, "gate_since"); delete(m, "gate_index_gen") })
	m := &signinMarkedStore{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = m
	refused := func(what string) {
		t.Helper()
		if n := m.refused.Load(); n != 0 {
			t.Fatalf("%s: %d calls without the wrapper: %v", what, n, *m.refusedKeys.Load())
		}
	}
	_, ref := fx.srv.signinSet(ctx, acct, fx.app, fx.owner)
	refused("set that touches")
	if ref == nil || !strings.HasPrefix(ref.Msg, "the app needs its password gate on for 65 minutes first.") {
		t.Fatalf("the first set = %+v", ref)
	}
	fx.advance(t, 66*time.Minute)
	gate, ref := fx.srv.signinSet(ctx, acct, fx.app, fx.owner)
	refused("set that commits")
	if ref != nil || gate.State != signinOn {
		t.Fatalf("the second set = %+v %+v", gate, ref)
	}
	if m.ok.Load() < 20 {
		t.Fatalf("only %d calls went through the store", m.ok.Load())
	}
}

// slowGets is the console's atomic store with every GET taking d, and the
// GETs of hang waiting for their context.
type slowGets struct {
	release.Store
	d    time.Duration
	hang string
	gets atomic.Int64
}

func (*slowGets) AtomicConditionalPut() {}

func (s *slowGets) Get(ctx context.Context, key string) ([]byte, string, error) {
	s.gets.Add(1)
	wait := time.After(s.d)
	if s.hang != "" && key == s.hang {
		wait = nil
	}
	select {
	case <-wait:
	case <-ctx.Done():
		return nil, "", ctx.Err()
	}
	return s.Store.Get(ctx, key)
}

func (s *slowGets) ListMod(ctx context.Context, prefix string) ([]release.KeyMod, error) {
	return s.Store.(release.ModLister).ListMod(ctx, prefix)
}

// signinBigFleet is a fixture with 16 platform boxes and 31 other accounts'
// gates, one of whose records its slot no longer vouches for, so that the
// lifetime judge reads it again.
func signinBigFleet(t *testing.T) *signinSetFx {
	t.Helper()
	fx := newSigninSetFx(t)
	for i := 2; i <= 16; i++ {
		fx.box(t, fmt.Sprintf("box-%d", i), nil)
	}
	for id := int64(100); id < 131; id++ {
		sfOtherApp(t, fx.signinFx, id, "", true)
	}
	stale := signinTestHost(100, "app")
	_, etag, err := provision.ReadHostIncarnation(context.Background(), fx.rel, stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := provision.WriteHostIncarnation(context.Background(), fx.rel, stale, provision.HostIncarnation{
		Incarnation: 9, State: provision.SlotLive, Account: accountSqid(100), App: "app"}, etag); err != nil {
		t.Fatal(err)
	}
	return fx
}

// TestSigninSetSlowHealthyFleet: 16 boxes, 31 gated apps and one stale
// record, every GET taking 350 ms. Each call has its own limit, so set
// commits, its floor reads inside their 20 seconds.
func TestSigninSetSlowHealthyFleet(t *testing.T) {
	fx := signinBigFleet(t)
	slow := &slowGets{Store: fx.srv.cfg.Releases, d: 350 * time.Millisecond}
	fx.srv.cfg.Releases = slow
	var reads, judged time.Time
	useSetStage(t, func(stage string) {
		switch stage {
		case "reads":
			reads = time.Now()
		case "judged":
			judged = time.Now()
		}
	})
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	if code != 200 || a.State != "on" {
		t.Fatalf("set on a slow, healthy fleet = %d %+v", code, a)
	}
	if d := judged.Sub(reads); d >= signinSetWithin || d < 10*350*time.Millisecond {
		t.Fatalf("the floor reads took %v (%d GETs)", d, slow.gets.Load())
	}
	t.Logf("the floor reads took %v; %d GETs in all", judged.Sub(reads), slow.gets.Load())
}

// TestSigninSetOneCallHangs: one box's edges file never answers. That call
// alone fails, after its own limit, and set answers the floor's 503.
func TestSigninSetOneCallHangs(t *testing.T) {
	fx := signinBigFleet(t)
	slow := &slowGets{Store: fx.srv.cfg.Releases, hang: "control/edges/box-7.json"}
	fx.srv.cfg.Releases = slow
	start := time.Now()
	code, _, a := fx.door(t, http.MethodPut, fx.app, fx.ownerTok)
	took := time.Since(start)
	if code != 503 || a.Error != sfUnread {
		t.Fatalf("set with a hung call = %d %q", code, a.Error)
	}
	if took < signinCallWithin || took > signinCallWithin+10*time.Second {
		t.Fatalf("set answered after %v, want just past the call's own %v", took, signinCallWithin)
	}
	if fx.gateRow(t, fx.app) != nil {
		t.Fatal("a refused set left a row")
	}
}
