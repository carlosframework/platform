package host

import (
	"context"
	"crypto/ed25519"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// policyReqStore is a DirStore that counts the requests the policy budget
// is stated in (#1357): listings that could return a control/app-policy/
// key, and reads of keys under it. Every other request passes uncounted.
// failSerial makes the serial read fail, as a network error does.
type policyReqStore struct {
	*release.DirStore

	mu         sync.Mutex
	lists      int
	gets       int
	failSerial bool
}

func policyListing(prefix string) bool {
	return strings.HasPrefix(prefix, apppolicy.Prefix) || strings.HasPrefix(apppolicy.Prefix, prefix)
}

func (s *policyReqStore) countGet(key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(key, apppolicy.Prefix) {
		s.gets++
	}
	if s.failSerial && key == release.SerialKey {
		return errors.New("connection reset")
	}
	return nil
}

func (s *policyReqStore) List(ctx context.Context, prefix string) ([]string, error) {
	if policyListing(prefix) {
		s.mu.Lock()
		s.lists++
		s.mu.Unlock()
	}
	return s.DirStore.List(ctx, prefix)
}

func (s *policyReqStore) ListETags(ctx context.Context, prefix string) ([]release.KeyETag, error) {
	if policyListing(prefix) {
		s.mu.Lock()
		s.lists++
		s.mu.Unlock()
	}
	return s.DirStore.ListETags(ctx, prefix)
}

func (s *policyReqStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := s.countGet(key); err != nil {
		return nil, "", err
	}
	return s.DirStore.Get(ctx, key)
}

func (s *policyReqStore) GetIfChanged(ctx context.Context, key, etag string) ([]byte, string, bool, error) {
	if err := s.countGet(key); err != nil {
		return nil, "", false, err
	}
	return s.DirStore.GetIfChanged(ctx, key, etag)
}

func (s *policyReqStore) Open(ctx context.Context, key string) (io.ReadCloser, string, error) {
	if err := s.countGet(key); err != nil {
		return nil, "", err
	}
	return s.DirStore.Open(ctx, key)
}

// take returns the policy listings and GETs since the last take.
func (s *policyReqStore) take() (lists, gets int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	lists, gets = s.lists, s.gets
	s.lists, s.gets = 0, 0
	return lists, gets
}

// policyRevBox is one box's fast loop over a real reconcile: fastTick reads
// the serial from store, and its full pass is provision.Reconcile with the
// process's armed policy cache, so the registry row shows what the pass
// read.
type policyRevBox struct {
	t      *testing.T
	store  *policyReqStore
	reg    *registry.Registry
	clock  *testClock
	priv   ed25519.PrivateKey
	sqid   string
	etag   string // the policy object's current ETag
	d      *fastDeps
	passes int
}

const policyRevHost = "shop-a.example.com"

// newPolicyRevBox arms the policy cache as RunAgent does for getenv's box
// (armPolicyCache, no change index) and builds the fast loop's deps with
// the production policyRev (policyRevNoter). Not parallel: it swaps the
// armed watch and the armed cache, and sets CARLOS_FLEET.
func newPolicyRevBox(t *testing.T, fleet string) *policyRevBox {
	t.Helper()
	prevCache := armedPolicyCache.Load()
	keepChangeIndex(t)
	t.Cleanup(func() { armedPolicyCache.Store(prevCache) })
	changeIndexGlobals{}.restore()
	t.Setenv("CARLOS_FLEET", fleet)
	armPolicyCache()

	reg, dd := egressRegistry(t)
	b := &policyRevBox{t: t, reg: reg,
		store: &policyReqStore{DirStore: release.NewDirStore(t.TempDir())},
		clock: &testClock{now: time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)}}
	var pub ed25519.PublicKey
	b.sqid, b.priv, pub = seedShopInstance(t, b.store, policyRevHost, b.clock.Now())
	cfg := provision.ReconcileConfig{Region: "ie", DataDir: dd, ReleasePub: pub, Now: b.clock.Now,
		Policies: armedPolicyCache.Load(),
		Layout:   func(context.Context, release.Store) (string, error) { return release.LayoutModeNested, nil }}
	b.d = &fastDeps{reg: reg, store: b.store, pub: pub, optDir: t.TempDir(), policyRev: policyRevNoter(os.Getenv),
		fullPass: func(ctx context.Context) {
			b.passes++
			if err := provision.Reconcile(ctx, b.store, reg, cfg); err != nil {
				t.Fatal(err)
			}
		}}
	return b
}

// putPolicy signs p for shop at the clock's time and writes it over the
// current object.
func (b *policyRevBox) putPolicy(rev uint64, egress ...string) {
	b.t.Helper()
	etag, err := apppolicy.PutIfMatchETag(context.Background(), b.store, b.priv, apppolicy.Policy{V: 1, Account: b.sqid, App: "shop",
		Revision: rev, SignedAt: b.clock.Now(), EgressAllow: egress, DefaultSize: "large"}, b.etag)
	if err != nil {
		b.t.Fatal(err)
	}
	b.etag = etag
}

// announce is the console's bump after a policy write: a fresh token and the
// serial, in one write.
func (b *policyRevBox) announce() {
	b.t.Helper()
	if err := release.BumpSerialAppPolicy(context.Background(), b.store, b.clock.Now()); err != nil {
		b.t.Fatal(err)
	}
}

// tickAt moves the clock to at and runs one fast tick.
func (b *policyRevBox) tickAt(at time.Time) {
	b.clock.Set(at)
	fastTick(context.Background(), b.d, at)
}

func (b *policyRevBox) wantRow(egress, what string) {
	b.t.Helper()
	rt, err := b.reg.Get(policyRevHost)
	if err != nil || rt == nil {
		b.t.Fatalf("%s: no row for %s: %v", what, policyRevHost, err)
	}
	if rt.EgressAllow != egress || rt.Size != "large" {
		b.t.Fatalf("%s: row egress %q size %q, want %q %q", what, rt.EgressAllow, rt.Size, egress, "large")
	}
}

func (b *policyRevBox) wantRequests(lists, gets int, what string) {
	b.t.Helper()
	if l, g := b.store.take(); l != lists || g != gets {
		b.t.Fatalf("%s: %d policy listings and %d policy GETs, want %d and %d", what, l, g, lists, gets)
	}
}

// boot is the box coming up with the policy granting 10.0.5.20 and the
// serial carrying a token: the first tick seeds the serial and the token,
// and the boot's full pass (adoptLoop's first pass) runs the first
// backstop, which lists and reads the policy.
func (b *policyRevBox) boot() time.Time {
	b.t.Helper()
	b.putPolicy(1, "10.0.5.20")
	b.announce()
	t0 := b.clock.Now()
	b.tickAt(t0)
	if b.passes != 0 {
		b.t.Fatalf("the seed tick ran %d full passes, want 0", b.passes)
	}
	b.d.fullPass(context.Background())
	b.wantRequests(1, 1, "the boot pass")
	b.wantRow("10.0.5.20", "the boot pass")
	b.passes = 0
	return t0
}

// #1357, on a fleet box: a bare serial move costs no policy request, a policy
// write the console announces reaches the registry row on the very next
// tick (a revoke included, well inside the 5-minute backstop), and a box
// that missed one announcement still lists on the next.
func TestFleetBoxFastTickPicksUpAnAnnouncedPolicyChange(t *testing.T) {
	b := newPolicyRevBox(t, "classic")
	t0 := b.boot()

	// 1. A bare serial bump (an unrelated console edit): the tick runs the
	// full pass, which reads no policy.
	if err := release.BumpSerial(context.Background(), b.store, t0); err != nil {
		t.Fatal(err)
	}
	b.tickAt(t0.Add(10 * time.Second))
	if b.passes != 1 {
		t.Fatalf("a bare serial move ran %d full passes, want 1", b.passes)
	}
	b.wantRequests(0, 0, "a bare serial move")
	b.wantRow("10.0.5.20", "a bare serial move")

	// 2. The egress entry is revoked and announced, past the clamp: the
	// next tick lists once and the row loses the allow.
	b.clock.Set(t0.Add(provision.PolicyRevisionClamp + 10*time.Second))
	b.putPolicy(2)
	b.announce()
	b.tickAt(t0.Add(provision.PolicyRevisionClamp + 12*time.Second))
	if b.passes != 2 {
		t.Fatalf("an announced revoke ran %d full passes in all, want 2", b.passes)
	}
	b.wantRequests(1, 1, "the tick after an announced revoke")
	b.wantRow("", "the tick after an announced revoke")

	// A tick with nothing new reads nothing.
	b.tickAt(t0.Add(provision.PolicyRevisionClamp + 20*time.Second))
	b.wantRequests(0, 0, "a tick after, nothing moved")

	// 3. Two writes, two announcements, and the box reads only the second:
	// it lists and applies the latest.
	b.clock.Set(t0.Add(3 * provision.PolicyRevisionClamp))
	b.putPolicy(3, "10.0.5.21")
	b.announce()
	b.putPolicy(4, "10.0.5.22")
	b.announce()
	b.tickAt(t0.Add(3*provision.PolicyRevisionClamp + 2*time.Second))
	if b.passes != 3 {
		t.Fatalf("a missed announcement: %d full passes in all, want 3", b.passes)
	}
	b.wantRequests(1, 1, "the tick after a missed announcement")
	b.wantRow("10.0.5.22", "the tick after a missed announcement")
}

// 4. A platform box never notes the token: its fast loop has no policyRev,
// and an announced revoke waits for its own backstop. The same moves as
// the fleet test cost it no policy request.
func TestPlatformBoxFastTickNeverNotesThePolicyToken(t *testing.T) {
	if policyRevNoter(func(string) string { return "" }) != nil {
		t.Fatal("policyRevNoter armed a token noter on a platform box")
	}
	b := newPolicyRevBox(t, "")
	if b.d.policyRev != nil {
		t.Fatal("a platform box's fast loop carries a policyRev")
	}
	t0 := b.boot()
	b.clock.Set(t0.Add(provision.PolicyRevisionClamp + 10*time.Second))
	b.putPolicy(2)
	b.announce()
	b.tickAt(t0.Add(provision.PolicyRevisionClamp + 12*time.Second))
	if b.passes != 1 {
		t.Fatalf("an announced revoke ran %d full passes, want 1", b.passes)
	}
	b.wantRequests(0, 0, "a platform box's tick after an announced revoke")
	b.wantRow("10.0.5.20", "a platform box's tick after an announced revoke")
}

// The token is handed over on every good serial read, the seed included,
// and never on a held or failed one.
func TestFastTickNotesThePolicyTokenOnlyOnAGoodRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := &policyReqStore{DirStore: release.NewDirStore(t.TempDir())}
	if err := release.BumpSerialAppPolicy(ctx, store, time.Now()); err != nil {
		t.Fatal(err)
	}
	doc, _, err := release.ReadSerial(ctx, store)
	if err != nil || doc.AppPolicyRev == "" {
		t.Fatalf("the serial carries no token: %+v %v", doc, err)
	}
	var noted []string
	hold := make(chan struct{})
	d := &fastDeps{reg: testRegistry(t), store: store, serialAfter: hold, fullPass: func(context.Context) {},
		policyRev: func(rev string) { noted = append(noted, rev) }}
	now := time.Unix(1765184400, 0)

	fastTick(ctx, d, now)
	if len(noted) != 0 {
		t.Fatalf("a held serial noted %q", noted)
	}
	close(hold)
	fastTick(ctx, d, now.Add(2*time.Second))
	if len(noted) != 1 || noted[0] != doc.AppPolicyRev {
		t.Fatalf("the seed read noted %q, want [%q]", noted, doc.AppPolicyRev)
	}
	fastTick(ctx, d, now.Add(4*time.Second))
	if len(noted) != 2 || noted[1] != doc.AppPolicyRev {
		t.Fatalf("an unchanged read noted %q, want the token again", noted)
	}
	store.mu.Lock()
	store.failSerial = true
	store.mu.Unlock()
	fastTick(ctx, d, now.Add(6*time.Second))
	if len(noted) != 2 {
		t.Fatalf("a failed read noted %q", noted)
	}
}

// fastConvergeLoop is not runnable in a test, so its wiring is checked on
// the syntax tree: the fastDeps it builds sets policyRev to
// policyRevNoter(os.Getenv), the one place the fleet test is made, and
// nothing else in the package's non-test files, package-level declarations
// included, calls policyRevNoter.
func TestFastConvergeLoopArmsThePolicyTokenNoter(t *testing.T) {
	fset := token.NewFileSet()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	isNoter := func(e ast.Expr) bool {
		call, ok := e.(*ast.CallExpr)
		if !ok || len(call.Args) != 1 {
			return false
		}
		fn, ok := call.Fun.(*ast.Ident)
		if !ok || fn.Name != "policyRevNoter" {
			return false
		}
		arg, ok := call.Args[0].(*ast.SelectorExpr)
		if !ok {
			return false
		}
		pkg, ok := arg.X.(*ast.Ident)
		return ok && pkg.Name == "os" && arg.Sel.Name == "Getenv"
	}
	var wired, calls int
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		// Every call in the file, wherever it sits.
		ast.Inspect(f, func(n ast.Node) bool {
			if call, ok := n.(*ast.CallExpr); ok {
				if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "policyRevNoter" {
					calls++
				}
			}
			return true
		})
		// The fastDeps literal fastConvergeLoop builds.
		for _, decl := range f.Decls {
			fd, ok := decl.(*ast.FuncDecl)
			if !ok || fd.Body == nil || fd.Recv != nil || fd.Name.Name != "fastConvergeLoop" {
				continue
			}
			ast.Inspect(fd.Body, func(n ast.Node) bool {
				lit, ok := n.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if id, ok := lit.Type.(*ast.Ident); !ok || id.Name != "fastDeps" {
					return true
				}
				for _, el := range lit.Elts {
					if kv, ok := el.(*ast.KeyValueExpr); ok {
						if key, ok := kv.Key.(*ast.Ident); ok && key.Name == "policyRev" && isNoter(kv.Value) {
							wired++
						}
					}
				}
				return true
			})
		}
	}
	if wired != 1 || calls != 1 {
		t.Fatalf("fastConvergeLoop's fastDeps sets policyRev: policyRevNoter(os.Getenv) %d times, and the package calls policyRevNoter %d times; want 1 and 1", wired, calls)
	}
}
