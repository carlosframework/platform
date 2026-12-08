package console

// The console half of the app-policy token (#1357): every write or delete
// of a control/app-policy/ object moves control/serial's app_policy_rev, so
// a fleet box lists the policies on the tick that sees it. Writes that leave
// every policy's content as it was (an ordinary re-sign) do not.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/apppolicy"
	"github.com/carlosframework/platform/internal/release"
)

// policyToken is the serial's app-policy token and its counter.
func policyToken(t *testing.T, rel release.Store) (string, int64) {
	t.Helper()
	doc, _, err := release.ReadSerial(context.Background(), rel)
	if err != nil {
		t.Fatal(err)
	}
	return doc.AppPolicyRev, doc.Serial
}

// TestPolicySetMovesTheAppPolicyToken: a grant and then a revoke through
// the apps set door each move the token, to a value not seen before, and
// each bumps the serial once.
func TestPolicySetMovesTheAppPolicyToken(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-token")
	before, serial0 := policyToken(t, fx.rel)
	if before != "" {
		t.Fatalf("token before any write = %q, want none", before)
	}
	r := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	grant, serial1 := policyToken(t, fx.rel)
	if grant == "" || serial1 != serial0+1 {
		t.Fatalf("after the grant: token %q serial %d, want a token and serial %d", grant, serial1, serial0+1)
	}
	fx.mustPut(t, "shop", `{"egress_allow":[]}`, policyIfMatch(r.ETag))
	revoke, serial2 := policyToken(t, fx.rel)
	if revoke == "" || revoke == grant || serial2 != serial1+1 {
		t.Fatalf("after the revoke: token %q (grant's %q) serial %d, want a new token and serial %d",
			revoke, grant, serial2, serial1+1)
	}
}

// TestPolicySetWhoseReplyWasLostMovesTheToken: a write that landed but
// answered an error is refused to the caller, yet the object changed, so
// the token moves (a spurious listing is cheap, a missed revoke is not).
func TestPolicySetWhoseReplyWasLostMovesTheToken(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-token-lost")
	r := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	grant, _ := policyToken(t, fx.rel)
	hs := &appPolicyHookStore{Store: fx.rel, key: apppolicy.Key(fx.sqid, "shop")}
	hs.hook = func(ctx context.Context, n int, body []byte, ifMatch string) (bool, string, error) {
		if n == 1 {
			if _, err := fx.rel.Put(ctx, apppolicy.Key(fx.sqid, "shop"), body, ifMatch); err != nil {
				t.Error(err)
			}
			return true, "", errors.New("test: the reply was lost")
		}
		return false, "", nil
	}
	fx.srv.cfg.Releases = hs
	if st, _, out := fx.put(t, "shop", `{"egress_allow":[]}`, policyIfMatch(r.ETag)); st != http.StatusBadGateway {
		t.Fatalf("PUT whose write landed and errored = %d %s, want 502", st, out)
	}
	if got, _ := policyToken(t, fx.rel); got == "" || got == grant {
		t.Fatalf("token after the landed revoke = %q (grant's %q), want a new one", got, grant)
	}
}

// TestPolicySetRefusedByTheStoreKeepsTheToken: a publication every
// attempt of which loses its compare-and-swap (the store's own sentinel for
// a request refused before writing) changed nothing, so the token stays.
// A lost reply on the next set still moves it.
func TestPolicySetRefusedByTheStoreKeepsTheToken(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-token-refused")
	r := fx.mustPut(t, "shop", `{"egress_allow":["10.0.5.20"]}`, policyCreate)
	grant, serial0 := policyToken(t, fx.rel)
	hs := &appPolicyHookStore{Store: fx.rel, key: apppolicy.Key(fx.sqid, "shop")}
	hs.hook = func(ctx context.Context, n int, body []byte, ifMatch string) (bool, string, error) {
		return true, "", fmt.Errorf("test: %w", release.ErrCASConflict)
	}
	fx.srv.cfg.Releases = hs
	if st, _, out := fx.put(t, "shop", `{"egress_allow":[]}`, policyIfMatch(r.ETag)); st != http.StatusBadGateway {
		t.Fatalf("PUT whose every attempt lost = %d %s, want 502", st, out)
	}
	if got, n := policyToken(t, fx.rel); got != grant || n != serial0 {
		t.Fatalf("after a refused set: token %q serial %d, want %q and %d unchanged", got, n, grant, serial0)
	}

	hs.mu.Lock()
	hs.puts = 0
	hs.mu.Unlock()
	hs.hook = func(ctx context.Context, n int, body []byte, ifMatch string) (bool, string, error) {
		if n == 1 {
			if _, err := fx.rel.Put(ctx, apppolicy.Key(fx.sqid, "shop"), body, ifMatch); err != nil {
				t.Error(err)
			}
			return true, "", errors.New("test: the reply was lost")
		}
		return false, "", nil
	}
	if st, _, out := fx.put(t, "shop", `{"egress_allow":[]}`, policyIfMatch(r.ETag)); st != http.StatusBadGateway {
		t.Fatalf("PUT whose write landed and errored = %d %s, want 502", st, out)
	}
	if got, _ := policyToken(t, fx.rel); got == "" || got == grant {
		t.Fatalf("token after the landed revoke = %q (grant's %q), want a new one", got, grant)
	}
}

// TestClearAppPolicyMovesTheTokenOnlyWhenItDeletes: the create-time clear
// moves the token when it deletes a present object, and announces nothing
// when the key is already absent.
func TestClearAppPolicyMovesTheTokenOnlyWhenItDeletes(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-token-clear")
	acct := tokenAccount(t, fx)
	ctx := context.Background()
	if announce, err := fx.srv.clearAppPolicy(ctx, acct, "shop"); err != nil || announce {
		t.Fatalf("clearing an absent policy = %v %v, want no announcement", announce, err)
	}
	seedTokenPolicy(t, fx)
	if announce, err := fx.srv.clearAppPolicy(ctx, acct, "shop"); err != nil || !announce {
		t.Fatalf("clearing a present policy = %v %v, want an announcement", announce, err)
	}
	fx.noObject(t, "shop")
}

// TestCreateClearMovesTheToken: the create's clear moves the token after
// it has settled the delete, and a create over no policy moves nothing.
func TestCreateClearMovesTheToken(t *testing.T) {
	t.Parallel()
	w := newPolicyCreateWorld(t, false)
	if st, out := w.createCLI(t, "fresh"); st != http.StatusOK {
		t.Fatalf("create = %d %s", st, out)
	}
	if tok, _ := policyToken(t, w.rel); tok != "" {
		t.Fatalf("a create over no policy moved the token to %q", tok)
	}
	seedPredecessorPolicy(t, w.consoleFixture, "shop")
	if st, out := w.createCLI(t, "shop"); st != http.StatusOK {
		t.Fatalf("create = %d %s", st, out)
	}
	if got := policyObject(t, w.consoleFixture, "shop"); got != nil {
		t.Fatalf("the predecessor's policy is still there: %s", got)
	}
	if tok, _ := policyToken(t, w.rel); tok == "" {
		t.Fatal("the create's clear did not move the token")
	}
}

// TestClearAppPolicyRefusedKeepsTheToken: a delete the store refuses with
// its own sentinel (a conditional delete that lost) keeps the token; a
// delete that landed and lost its reply, or one refused with no sentinel
// to say it was refused before writing, moves it.
func TestClearAppPolicyRefusedKeepsTheToken(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-token-clear-refused")
	acct := tokenAccount(t, fx)
	ctx := context.Background()
	d, ok := fx.rel.(*deletableStore)
	if !ok {
		t.Fatalf("the fixture bucket is %T, want *deletableStore", fx.rel)
	}
	key := apppolicy.Key(fx.sqid, "shop")
	before := mustBumpToken(t, fx)
	seedTokenPolicy(t, fx)

	d.setDeleteHook(func(ctx context.Context, k string) error {
		return fmt.Errorf("test: %w", release.ErrCASConflict)
	})
	if announce, err := fx.srv.clearAppPolicy(ctx, acct, "shop"); err == nil || announce {
		t.Fatalf("a refused clear = %v %v, want an error and no announcement", announce, err)
	}
	if got, _ := policyToken(t, fx.rel); got != before {
		t.Fatalf("token after a refused clear = %q, want %q", got, before)
	}

	// No sentinel says an access denial was refused before writing.
	d.setDeleteHook(func(ctx context.Context, k string) error { return errDeleteDenied })
	if announce, err := fx.srv.clearAppPolicy(ctx, acct, "shop"); err == nil || !announce {
		t.Fatalf("a denied clear = %v %v, want an error and an announcement", announce, err)
	}

	d.setDeleteHook(func(ctx context.Context, k string) error {
		if err := d.Store.Delete(ctx, k); err != nil {
			t.Error(err)
		}
		return errors.New("test: the reply was lost")
	})
	if announce, err := fx.srv.clearAppPolicy(ctx, acct, "shop"); err == nil || !announce {
		t.Fatalf("a clear whose reply was lost = %v %v, want an error and an announcement", announce, err)
	}
	if _, _, err := fx.rel.Get(ctx, key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the object survived the landed delete: %v", err)
	}
}

func tokenAccount(t *testing.T, fx *policyFx) *Account {
	t.Helper()
	acct, err := fx.st.AccountBySqid(fx.sqid)
	if err != nil || acct == nil {
		t.Fatalf("account %s: %+v %v", fx.sqid, acct, err)
	}
	return acct
}

// seedTokenPolicy writes a signed policy for shop straight to its key.
func seedTokenPolicy(t *testing.T, fx *policyFx) {
	t.Helper()
	putAtKey(t, fx.rel, fx.sqid, "shop", signPolicy(t, fx.consoleFixture, apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop",
		Revision: 1, SignedAt: time.Now().UTC(), EgressAllow: []string{"10.0.5.20"}}))
}

// mustBumpToken gives the serial a token and answers it.
func mustBumpToken(t *testing.T, fx *policyFx) string {
	t.Helper()
	fx.srv.bumpSerialAppPolicy(context.Background())
	tok, _ := policyToken(t, fx.rel)
	if tok == "" {
		t.Fatal("no token after a bump")
	}
	return tok
}

// TestResignMovesTheTokenOnlyOnRepair: the 12-hour re-sign of an unchanged
// policy rewrites the object but leaves the token alone; a re-sign that
// publishes the recorded revision over different bytes in the bucket moves
// it.
func TestResignMovesTheTokenOnlyOnRepair(t *testing.T) {
	t.Parallel()
	fx := newPolicyFx(t, "code-policy-token-resign")
	p := apppolicy.Policy{V: 1, Account: fx.sqid, App: "shop", Revision: 2,
		SignedAt: time.Now().UTC().Add(-50 * time.Hour).Truncate(time.Second), EgressAllow: nil, DefaultSize: "small"}
	wire, etag := recordPolicyAt(t, fx, p)

	fx.srv.resignAppPolicies(context.Background())
	if _, got, gotETag := fx.stored(t, "shop"); bytes.Equal(got, wire) || gotETag == etag {
		t.Fatal("the ordinary re-sign did not rewrite the object")
	}
	if tok, _ := policyToken(t, fx.rel); tok != "" {
		t.Fatalf("token after an ordinary re-sign = %q, want none", tok)
	}

	// A replayed older revision granting an address: the repair publishes
	// the recorded revocation over it.
	old := p
	old.Revision, old.EgressAllow, old.SignedAt = 1, []string{"10.0.5.20"}, time.Now().UTC()
	putAtKey(t, fx.rel, fx.sqid, "shop", signPolicy(t, fx.consoleFixture, old))
	fx.srv.resignAppPolicies(context.Background())
	fx.logs.has(t, "console: app policy bab/shop: the bucket held revision 1, not the recorded 2; publishing the recorded one")
	if tok, _ := policyToken(t, fx.rel); tok == "" {
		t.Fatal("the repair re-sign did not move the token")
	}
}

// policyTokenExempt is the functions in internal/console that write or
// delete a policy object, or call one that does, without moving the token
// themselves, each with its reason, keyed by receiver type and name. Every
// caller of an exempt function is held to the same rule in turn.
var policyTokenExempt = map[string]string{
	"Server.publishPolicy":         "returns whether a write may have landed; its callers bump once their holding and mutation have settled",
	"Server.writePolicy":           "passes publishPolicy's answer to its callers, which bump after their mutation",
	"Server.resignAppPolicyLocked": "runs inside resignAppPolicy's mutation; reports a repair, which resignAppPolicy announces after it",
	"Server.clearAppPolicy":        "reports the delete; clearForCreate bumps after settling it against the holding",
	"Server.writeDemoPolicy":       "reports whether its write may have landed; publishDemo bumps after the round that holds its policy attempt",
	"Server.recordProcessSize":     "runs inside writeProcessSize's mutation; reports whether its write may have landed, which writeProcessSize announces after it (#1743)",
	"Server.republishProcessSizes": "runs inside resignAppPolicy's mutation (through resignAppPolicyLocked); reports whether its repair may have landed, which resignAppPolicy announces after it (#1743)",
}

// TestPolicyWritersMoveTheToken is a source scan: every function in the
// package's non-test files that calls apppolicy.PutWire or apppolicy.Delete
// (under whatever name the file imports apppolicy), or calls a function in
// policyTokenExempt, also calls s.bumpSerialAppPolicy(...), or is itself
// exempt. A new writer that forgets the token leaves fleet boxes on the
// 5-minute backstop.
func TestPolicyWritersMoveTheToken(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	type fnInfo struct {
		pos           token.Position
		name          string // the bare name, what a call names
		writes, bumps bool
		calls         map[string]bool
	}
	fset := token.NewFileSet()
	// funcs is keyed by receiver type and name ("Server.writePolicy", or
	// "clearAppPolicy" for a function), so a later method of the same name
	// on another type is scanned too, not dropped. A call is matched by its
	// bare name to every declaration of that name, which can only add
	// writers.
	funcs := map[string]*fnInfo{}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		local := ""
		for _, imp := range f.Imports {
			if ip, _ := strconv.Unquote(imp.Path.Value); ip != "github.com/carlosframework/platform/internal/apppolicy" {
				continue
			}
			local = "apppolicy"
			if imp.Name != nil {
				local = imp.Name.Name
			}
			if local == "." || local == "_" {
				t.Errorf("%s: %q import of apppolicy hides policy writes from this check", fset.Position(imp.Pos()), local)
			}
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			info := &fnInfo{pos: fset.Position(fn.Pos()), name: fn.Name.Name, calls: map[string]bool{}}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				// Any reference to a writer counts, called or not, so a
				// function value cannot hide one; the bump must be a call.
				if sel, ok := n.(*ast.SelectorExpr); ok {
					if x, ok := sel.X.(*ast.Ident); ok && local != "" && x.Name == local && (sel.Sel.Name == "PutWire" || sel.Sel.Name == "Delete") {
						info.writes = true
					}
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				switch fun := call.Fun.(type) {
				case *ast.SelectorExpr:
					if fun.Sel.Name == "bumpSerialAppPolicy" {
						info.bumps = true
					}
					info.calls[fun.Sel.Name] = true
				case *ast.Ident:
					info.calls[fun.Name] = true
				}
				return true
			})
			key := fn.Name.Name
			if r := policyScanRecv(fn); r != "" {
				key = r + "." + key
			}
			// Only build-constrained variants of one file can repeat a key.
			if prev, dup := funcs[key]; dup && (prev.writes || info.writes) {
				t.Fatalf("%s and %s both declare %s: the scan keeps one declaration per receiver and name", prev.pos, info.pos, key)
			}
			if _, dup := funcs[key]; !dup || info.writes {
				funcs[key] = info
			}
		}
	}
	// exemptWriter: some exempt declaration named callee writes.
	exemptWriter := func(callee string) bool {
		for key, info := range funcs {
			if _, ok := policyTokenExempt[key]; ok && info.name == callee && info.writes {
				return true
			}
		}
		return false
	}
	// A caller of an exempt writer is a writer too, to a fixed point.
	for changed := true; changed; {
		changed = false
		for _, info := range funcs {
			if info.writes {
				continue
			}
			for callee := range info.calls {
				if exemptWriter(callee) {
					info.writes, changed = true, true
					break
				}
			}
		}
	}
	var writers []string
	for key, info := range funcs {
		if !info.writes {
			continue
		}
		writers = append(writers, key)
		if _, ok := policyTokenExempt[key]; !ok && !info.bumps {
			t.Errorf("%s: %s writes a policy object and does not call bumpSerialAppPolicy", info.pos, key)
		}
	}
	// The door, the demo write, the re-sign, the create-time clear and the
	// process-size door and repair (#1743) write today: a scan that misses
	// one of them is broken, not clean.
	for _, want := range []string{"Server.publishPolicy", "Server.writePolicy", "Server.handleAPIPolicyPut",
		"Server.writeDemoPolicy", "Server.publishDemo", "Server.resignAppPolicyLocked", "Server.resignAppPolicy",
		"Server.clearAppPolicy", "Server.clearForCreate",
		"Server.recordProcessSize", "Server.writeProcessSize", "Server.processSizeSettled", "Server.republishProcessSizes"} {
		if !slices.Contains(writers, want) {
			slices.Sort(writers)
			t.Errorf("the scan found no policy write in %s (found %v): it is broken", want, writers)
		}
	}
	for name := range policyTokenExempt {
		if !slices.Contains(writers, name) {
			t.Errorf("policyTokenExempt names %s, which writes no policy object", name)
		}
	}
}

// policyScanRecv is fn's receiver type name without pointer or type
// parameters, "" for a plain function.
func policyScanRecv(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return ""
	}
	x := fn.Recv.List[0].Type
	for {
		switch e := x.(type) {
		case *ast.StarExpr:
			x = e.X
		case *ast.IndexExpr:
			x = e.X
		case *ast.IndexListExpr:
			x = e.X
		case *ast.ParenExpr:
			x = e.X
		case *ast.Ident:
			return e.Name
		default:
			return fmt.Sprintf("%T", e)
		}
	}
}
