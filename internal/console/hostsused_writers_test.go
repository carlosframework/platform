package console

// The hostname history at every create writer (nearest-region never-reuse
// plan, Task 3; spec 2026-10-26-nearest-region-without-claims-design.md §2).
// Every witness goes through the real door, with lifetimes off and on, over
// the fixture's bucket behind an ltStore that records and can fail calls.

import (
	"context"
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// markCase is one create through one door, ready to run.
type markCase struct {
	fx        *consoleFixture
	bucket    *ltStore
	host      string
	recordKey string
	kind      string // the mark's kind
	created   int    // the door's success status
	duplicate string // the door's ordinary duplicate answer
	create    func(t *testing.T) (int, string)
}

// markDoor builds a markCase for one door with lifetimes off or on.
type markDoor struct {
	name  string
	build func(t *testing.T) markCase
}

// lifetimesFor runs body once with lifetimes off and once on. useClock is
// set before any fixture exists, as newLtOn does.
func lifetimesFor(t *testing.T, body func(t *testing.T, on func(*testing.T, markCase))) {
	t.Run("lifetimes off", func(t *testing.T) { body(t, func(*testing.T, markCase) {}) })
	t.Run("lifetimes on", func(t *testing.T) {
		clock := useLifetimesClock(t)
		body(t, func(t *testing.T, c markCase) {
			t.Helper()
			turnLifetimesOn(t, c.fx.srv, clock)
		})
	})
}

// wrapBucket puts the fixture's bucket behind an ltStore.
func wrapBucket(fx *consoleFixture) *ltStore {
	b := &ltStore{Store: fx.srv.cfg.Releases}
	fx.srv.cfg.Releases = b
	return b
}

func postCase(fx *consoleFixture, url, token, body string) func(t *testing.T) (int, string) {
	return func(t *testing.T) (int, string) {
		t.Helper()
		code, _, out := rawReq(t, http.MethodPost, url, token, body)
		fx.srv.seedCopies.Wait()
		return code, out
	}
}

// markDoors is every data-kind create door, in each placement shape.
var markDoors = []markDoor{
	{"instance", func(t *testing.T) markCase {
		fx, member, domain := canaryDoorFixture(t, "code-mark-instance")
		host := "plain." + domain
		return markCase{fx: fx, bucket: wrapBucket(fx), host: host,
			recordKey: provision.RecordKey("bab", "titogo", host), kind: "instance", created: http.StatusCreated,
			duplicate: "instance " + host + " already exists",
			create:    postCase(fx, instancesURL(fx, "bab", "titogo"), member, `{"host":"`+host+`"}`)}
	}},
	{"addr-backed instance", func(t *testing.T) markCase {
		fx, member, domain := canaryDoorFixture(t, "code-mark-addr")
		letStateUpstreams(t, fx, "alice@keymail.dev")
		host := "addr." + domain
		return markCase{fx: fx, bucket: wrapBucket(fx), host: host,
			recordKey: provision.RecordKey("bab", "titogo", host), kind: "instance", created: http.StatusCreated,
			duplicate: "instance " + host + " already exists",
			create: postCase(fx, instancesURL(fx, "bab", "titogo"), member,
				`{"host":"`+host+`","addrs":["10.0.0.4:8080"],"hibernate":false}`)}
	}},
	{"canary", func(t *testing.T) markCase {
		fx, member, domain := canaryDoorFixture(t, "code-mark-canary")
		host := "new-queue-titogo." + domain
		return markCase{fx: fx, bucket: wrapBucket(fx), host: host,
			recordKey: provision.RecordKey("bab", "titogo", host), kind: "instance", created: http.StatusCreated,
			duplicate: "instance " + host + " already exists",
			create:    postCase(fx, instancesURL(fx, "bab", "titogo"), member, `{"host":"`+host+`","channel":"canary/new-queue"}`)}
	}},
	{"region", func(t *testing.T) markCase {
		fx := leftoverFixture(t, "code-mark-region")
		return markCase{fx: fx.consoleFixture, bucket: wrapBucket(fx.consoleFixture), host: "acme.go.tito.io",
			recordKey: provision.RecordKey("bab", "titogo", "acme.go.tito.io"), kind: "instance", created: http.StatusCreated,
			duplicate: "instance acme.go.tito.io already exists",
			create:    postCase(fx.consoleFixture, instancesURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"host":"acme.go.tito.io","region":"ie"}`)}
	}},
	{"app region", func(t *testing.T) markCase {
		fx, token, u := fillFixture(t, "uk")
		return markCase{fx: fx, bucket: wrapBucket(fx), host: "a.go.tito.io",
			recordKey: provision.RecordKey("bab", "titogo", "a.go.tito.io"), kind: "instance", created: http.StatusCreated,
			duplicate: "instance a.go.tito.io already exists",
			create:    postCase(fx, u, token, `{"host":"a.go.tito.io"}`)}
	}},
	{"seed", func(t *testing.T) markCase {
		f := newFromFixture(t, 3)
		return markCase{fx: f.fx, bucket: wrapBucket(f.fx), host: fromHost,
			recordKey: provision.RecordKey("bab", fromApp, fromHost), kind: "instance", created: http.StatusAccepted,
			duplicate: "instance " + fromHost + " already exists",
			create:    postCase(f.fx, f.url, f.token, fromBody)}
	}},
	{"import", func(t *testing.T) markCase {
		f := newImportFixture(t)
		return markCase{fx: f.fx, bucket: wrapBucket(f.fx), host: importHost,
			recordKey: provision.RecordKey("bab", fromApp, importHost), kind: "instance", created: http.StatusCreated,
			duplicate: "instance " + importHost + " already exists",
			create:    postCase(f.fx, f.url, f.token, importBody(importHost, importSHA, 4096, importAddr))}
	}},
	{"sidecar", func(t *testing.T) markCase {
		fx := leftoverFixture(t, "code-mark-sidecar")
		return markCase{fx: fx.consoleFixture, bucket: wrapBucket(fx.consoleFixture), host: botHost,
			recordKey: provision.SidecarRecordKey("bab", "titogo", "bot"), kind: "sidecar", created: http.StatusCreated,
			duplicate: "sidecar bot already exists",
			create:    postCase(fx.consoleFixture, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot","region":"ie"}`)}
	}},
}

// recordPresent reports whether key holds a body in the bucket under the
// wrapper.
func recordPresent(t *testing.T, c markCase, key string) bool {
	t.Helper()
	_, _, err := c.bucket.Store.Get(context.Background(), key)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// markOf reads host's mark; nil when absent.
func markOf(t *testing.T, c markCase) *provision.HostUse {
	t.Helper()
	raw, _, err := c.bucket.Store.Get(context.Background(), provision.HostsUsedKey(c.host))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var u provision.HostUse
	if err := json.Unmarshal(raw, &u); err != nil {
		t.Fatal(err)
	}
	return &u
}

// forceHostsMode writes mode to the control store and has srv read it again,
// as a console start would.
func forceHostsMode(t *testing.T, srv *Server, mode string) {
	t.Helper()
	ctx := context.Background()
	_, etag, err := provision.ReadHostsMode(ctx, srv.cfg.Releases)
	if err != nil {
		t.Fatal(err)
	}
	// Active with every fixture region examined (merge B's S4 refuses an
	// unexamined one; its own tests are in hostsused_active_test.go).
	st := provision.HostsState{Mode: mode}
	if mode == provision.HostsModeActive {
		st.Examined = []string{"region:ie", "region:uk"}
		st = recordedTargets(srv, st)
	}
	if _, err := provision.WriteHostsState(ctx, srv.cfg.Releases, st, etag); err != nil {
		t.Fatal(err)
	}
	srv.hosts.reset()
	if got, err := srv.hostsMode(ctx); err != nil || got != mode {
		t.Fatalf("hostsMode = %q %v, want %q", got, err, mode)
	}
	srv.hosts.mu.Lock()
	srv.hosts.verified = true // as if the start-up check had passed
	srv.hosts.mu.Unlock()
}

func eachMarkDoor(t *testing.T, body func(t *testing.T, c markCase)) {
	for _, d := range markDoors {
		t.Run(d.name, func(t *testing.T) {
			lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
				c := d.build(t)
				on(t, c)
				body(t, c)
			})
		})
	}
}

// TestCreateDoorsMarkBeforePersisting: the mark's Put lands while nothing of
// the create is persisted (no record body, no allocation row), and the
// create then persists its record.
func TestCreateDoorsMarkBeforePersisting(t *testing.T) {
	eachMarkDoor(t, func(t *testing.T, c markCase) {
		markKey := provision.HostsUsedKey(c.host)
		var mu sync.Mutex
		var problems []string
		marked := false
		c.bucket.setHook(func(op, key string) error {
			if op != "put" {
				return nil
			}
			mu.Lock()
			defer mu.Unlock()
			switch key {
			case markKey:
				marked = true
				if _, _, err := c.bucket.Store.Get(context.Background(), c.recordKey); !errors.Is(err, os.ErrNotExist) {
					problems = append(problems, "the record was present when the mark was written")
				}
				if rows, err := c.fx.st.allocations(`host = ?`, c.host); err != nil || len(rows) != 0 {
					problems = append(problems, "an allocation row existed when the mark was written")
				}
			case c.recordKey:
				if !marked {
					problems = append(problems, "the record was written before the mark")
				}
			}
			return nil
		})
		code, out := c.create(t)
		c.bucket.setHook(nil)
		if code != c.created {
			t.Fatalf("create = %d %s, want %d", code, out, c.created)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(problems) > 0 {
			t.Fatal(strings.Join(problems, "; "))
		}
		u := markOf(t, c)
		if u == nil || u.Host != c.host || u.Account != "bab" || u.Kind != c.kind || u.At.IsZero() {
			t.Fatalf("mark = %+v, want %s's, kind %s", u, c.host, c.kind)
		}
		if !recordPresent(t, c, c.recordKey) {
			t.Fatal("no record after the create")
		}
	})
}

// TestRetryAfterLandedCreateIsDuplicate: the same create again gets the
// door's ordinary duplicate answer, never S1, before and after activation.
func TestRetryAfterLandedCreateIsDuplicate(t *testing.T) {
	for _, mode := range []string{provision.HostsModeIncomplete, provision.HostsModeActive} {
		t.Run(mode, func(t *testing.T) {
			eachMarkDoor(t, func(t *testing.T, c markCase) {
				if code, out := c.create(t); code != c.created {
					t.Fatalf("first create = %d %s", code, out)
				}
				forceHostsMode(t, c.fx.srv, mode)
				before, _, err := c.bucket.Store.Get(context.Background(), c.recordKey)
				if err != nil {
					t.Fatal(err)
				}
				code, out := c.create(t)
				if code != http.StatusConflict || !strings.Contains(out, c.duplicate) {
					t.Fatalf("retry = %d %s, want the door's 409 %q", code, out, c.duplicate)
				}
				after, _, err := c.bucket.Store.Get(context.Background(), c.recordKey)
				if err != nil || string(after) != string(before) {
					t.Fatalf("the retry changed the record (%v)", err)
				}
			})
		})
	}
}

// TestMarkErrorRefusesInIncomplete: a mark that cannot be written refuses
// the create with S2 before anything is persisted.
func TestMarkErrorRefusesInIncomplete(t *testing.T) {
	eachMarkDoor(t, func(t *testing.T, c markCase) {
		c.bucket.setHook(failNth("put", provision.HostsUsedKey(c.host), 1, true))
		code, out := c.create(t)
		c.bucket.setHook(nil)
		if code != http.StatusServiceUnavailable || ltErr(out) != msgHostUnchecked(c.host) {
			t.Fatalf("create with the mark failing = %d %s, want 503 %q", code, out, msgHostUnchecked(c.host))
		}
		if recordPresent(t, c, c.recordKey) {
			t.Fatal("a record was written unmarked")
		}
		if rows, err := c.fx.st.allocations(`host = ?`, c.host); err != nil || len(rows) != 0 {
			t.Fatalf("allocation rows = %+v %v, want none", rows, err)
		}
	})
}

// TestModeReadErrorRefuses: a mode that cannot be read is never a default.
func TestModeReadErrorRefuses(t *testing.T) {
	eachMarkDoor(t, func(t *testing.T, c markCase) {
		c.fx.srv.hosts.reset()
		c.bucket.setHook(failNth("get", provision.HostsModeKey, 1, true))
		code, out := c.create(t)
		c.bucket.setHook(nil)
		if code != http.StatusServiceUnavailable || ltErr(out) != msgHostUnchecked(c.host) {
			t.Fatalf("create with the mode unreadable = %d %s, want 503 %q", code, out, msgHostUnchecked(c.host))
		}
		if recordPresent(t, c, c.recordKey) || markOf(t, c) != nil {
			t.Fatal("the create wrote something with its mode unread")
		}
		// The next create reads it again and goes ahead.
		if code, out := c.create(t); code != c.created {
			t.Fatalf("create once the mode reads = %d %s", code, out)
		}
	})
}

// TestUsedHostRefusedEverywhereWhenActive: once active, a hostname with a
// mark is refused with S1 at every door and placement, and nothing is
// written.
func TestUsedHostRefusedEverywhereWhenActive(t *testing.T) {
	eachMarkDoor(t, func(t *testing.T, c markCase) {
		if _, err := provision.MarkHostUsed(context.Background(), c.bucket.Store, provision.HostUse{Host: c.host, Account: "zzz", App: "gone", Kind: "instance", Source: "test"}); err != nil {
			t.Fatal(err)
		}
		forceHostsMode(t, c.fx.srv, provision.HostsModeActive)
		code, out := c.create(t)
		if code != http.StatusConflict || ltErr(out) != msgHostUsed(c.host) {
			t.Fatalf("create of a used host = %d %s, want 409 %q", code, out, msgHostUsed(c.host))
		}
		if recordPresent(t, c, c.recordKey) {
			t.Fatal("a record was written over a used host")
		}
		if rows, err := c.fx.st.allocations(`host = ?`, c.host); err != nil || len(rows) != 0 {
			t.Fatalf("allocation rows = %+v %v, want none", rows, err)
		}
	})
}

// TestIncompleteModePassesAUsedHost: before activation a mark already there
// changes nothing a user sees.
func TestIncompleteModePassesAUsedHost(t *testing.T) {
	eachMarkDoor(t, func(t *testing.T, c markCase) {
		if _, err := provision.MarkHostUsed(context.Background(), c.bucket.Store, provision.HostUse{Host: c.host, Account: "zzz", App: "gone", Kind: "instance", Source: "test"}); err != nil {
			t.Fatal(err)
		}
		if code, out := c.create(t); code != c.created {
			t.Fatalf("create of a marked host before activation = %d %s, want %d", code, out, c.created)
		}
		if u := markOf(t, c); u == nil || u.Account != "zzz" {
			t.Fatalf("mark = %+v, want the first writer's, unchanged", u)
		}
	})
}

// TestExemptCreatesDoNotMark: static and service records, the attach
// doors' first routes and temporary apps write no mark.
func TestExemptCreatesDoNotMark(t *testing.T) {
	noMarks := func(t *testing.T, st release.Store) {
		t.Helper()
		keys, err := st.List(context.Background(), provision.HostsUsedPrefix)
		if err != nil {
			t.Fatal(err)
		}
		if len(keys) != 0 {
			t.Fatalf("marks written: %v", keys)
		}
	}
	lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
		t.Run("static and service", func(t *testing.T) {
			fx, member, domain := canaryDoorFixture(t, "code-exempt-kinds")
			letStateUpstreams(t, fx, "alice@keymail.dev")
			c := markCase{fx: fx, bucket: wrapBucket(fx)}
			on(t, c)
			for _, body := range []string{
				`{"host":"site.` + domain + `","kind":"static"}`,
				`{"host":"svc.` + domain + `","kind":"service","addrs":["10.0.0.4:8080"],"hibernate":false}`,
			} {
				if code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "titogo"), member, body); code != http.StatusCreated {
					t.Fatalf("%s = %d %s", body, code, out)
				}
			}
			noMarks(t, c.bucket.Store)
		})
		t.Run("attach first route", func(t *testing.T) {
			fx, member := domainOwnerFixture(t, "code-exempt-attach") // attach is owner-only (H4-M7)
			c := markCase{fx: fx, bucket: wrapBucket(fx)}
			on(t, c)
			shipVersion(t, fx, "titogo", "v1")
			seedChannel(t, fx, "titogo", "canary/live", "v1")
			code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), member, `{"host":"fresh.example.com","kind":"static"}`)
			if code != http.StatusOK {
				t.Fatalf("attach = %d %s", code, out)
			}
			if _, err := provision.GetRecord(context.Background(), c.bucket.Store, "bab", "titogo", "fresh.example.com"); err != nil {
				t.Fatalf("the first route's record: %v", err)
			}
			noMarks(t, c.bucket.Store)
		})
		t.Run("temporary app", func(t *testing.T) {
			fx, token := temporaryFixture(t)
			c := markCase{fx: fx, bucket: wrapBucket(fx)}
			on(t, c)
			fx.srv.cfg.AppsDomain = "oncarlos.test"
			if code, out := createTemporary(t, fx, token, "tmp-docs", 0); code != http.StatusOK {
				t.Fatalf("temporary create = %d %v", code, out)
			}
			// Its site's first record, as carlos deploy mints it
			// (mintPlatformHost): instances enabled, then a static create
			// of the app's platform host through the instance door.
			code, _, out := rawReq(t, http.MethodPut, enableURL(fx, fx.sqid, "tmp-docs"), token, `{}`)
			if code != http.StatusOK {
				t.Fatalf("enable = %d %s", code, out)
			}
			var m provision.Manifest
			if err := json.Unmarshal([]byte(out), &m); err != nil || m.Domain == "" {
				t.Fatalf("enable answer %s: %v", out, err)
			}
			host := "tmp-docs." + m.Domain
			if code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, fx.sqid, "tmp-docs"), token, `{"host":"`+host+`","kind":"static"}`); code != http.StatusCreated {
				t.Fatalf("the temporary site's static create = %d %s", code, out)
			}
			if _, err := provision.GetRecord(context.Background(), c.bucket.Store, fx.sqid, "tmp-docs", host); err != nil {
				t.Fatalf("the temporary site's record: %v", err)
			}
			noMarks(t, c.bucket.Store)
		})
	})
}

// createWriterSites is every call in internal/console that persists a new
// record or begins one, by file and enclosing function, with whether it
// must mark first (and through which call) or why it is exempt. A new
// writer fails TestEveryCreateWriterMarksFirst until it is listed here.
var createWriterSites = map[string]string{
	// Marked: the mark call must come first in the same function.
	"hostsused.go Server.createRecordMarkedLocked provision.CreateRecord":               "mark:markBeforeCreate",
	"hostsused.go Server.createSidecarMarked provision.CreateSidecarRecord":             "mark:markBeforeCreate",
	"lifetimes_create.go Server.createRecordWithLifetimeLocked s.store.BeginAllocation": "mark:markForCreate",
	"domainattach.go Server.attachDomainAs provision.CreateRecord":                      "exempt: a first route is a static record",
	"lifetimes_create.go Server.allocRecordLocked provision.WriteRecord":                "exempt: publishes an allocation its door marked before BeginAllocation (recovery is Task 7)",
	"lifetimes_create.go Server.fenceRecord provision.WriteRecord":                      "exempt: the fence rewrites a present body's exact bytes",
	"lifetimes_migrate.go Server.migrationMarkLocked provision.WriteRecord":             "exempt: an in-place rewrite of a present body",
	"lifetimes_migrate.go Server.migrationFinishLocked provision.WriteRecord":           "exempt: an in-place rewrite of a present body",
	"lifetimes_retire.go Server.retirementStepsLocked provision.WriteRecord":            "exempt: a tombstone of a present body",
	"signin_touch.go Server.signinTouchOnce provision.WriteRecord":                      "exempt: the sign-in touch rewrites a present body on its etag, moving only the gate evidence fields",
	"signin_converge.go Server.convergeSigninOnce provision.WriteRecord":                "exempt: the sign-in converge rewrites a present body on its etag, setting or removing only gate and signin",
	"apiinstances.go Server.handleAPIInstanceCreate Server.createRecordMarked":          "marks",
	"apiinstanceseed.go Server.createSeedRecord Server.createRecordMarked":              "marks",
	"apisidecars.go Server.handleAPISidecarCreate Server.createSidecarMarked":           "marks",
}

// TestEveryCreateWriterMarksFirst is a source scan of internal/console: every
// call of a record-creating primitive is listed in createWriterSites, and a
// marked one is preceded in its function by its mark call.
func TestEveryCreateWriterMarksFirst(t *testing.T) {
	primitives := map[string]bool{
		"provision.CreateRecord": true, "provision.CreateSidecarRecord": true, "provision.CreateRecordReplica": true,
		"provision.WriteRecord": true, "s.store.BeginAllocation": true,
	}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	seen := map[string]bool{}
	var problems []string
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			name := fn.Name.Name
			if fn.Recv != nil && len(fn.Recv.List) == 1 {
				if star, ok := fn.Recv.List[0].Type.(*ast.StarExpr); ok {
					if id, ok := star.X.(*ast.Ident); ok {
						name = id.Name + "." + name
					}
				}
			}
			calls := map[string]token.Pos{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				callee := exprName(call.Fun)
				if _, dup := calls[callee]; !dup {
					calls[callee] = call.Pos()
				}
				if primitives[callee] || callee == "s.createRecordMarked" || callee == "s.createSidecarMarked" {
					site := file + " " + name + " " + strings.Replace(callee, "s.create", "Server.create", 1)
					seen[site] = true
					if _, listed := createWriterSites[site]; !listed {
						problems = append(problems, "unlisted create writer: "+site+" ("+fset.Position(call.Pos()).String()+")")
					}
				}
				return true
			})
			for site, rule := range createWriterSites {
				parts := strings.SplitN(site, " ", 3)
				if parts[0] != file || parts[1] != name || !strings.HasPrefix(rule, "mark:") {
					continue
				}
				prim := strings.Replace(parts[2], "Server.", "s.", 1)
				mark, ok := calls["s."+strings.TrimPrefix(rule, "mark:")]
				if !ok || mark > calls[prim] {
					problems = append(problems, site+": its mark call does not come before it")
				}
			}
		}
	}
	for site := range createWriterSites {
		if !seen[site] {
			problems = append(problems, "listed but not found (moved or renamed?): "+site)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatal(strings.Join(problems, "\n"))
	}
}

// exprName is a call's callee as written: s.store.BeginAllocation,
// provision.CreateRecord, s.createRecordMarked.
func exprName(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		if inner := exprName(x.X); inner != "" {
			return inner + "." + x.Sel.Name
		}
	}
	return ""
}

// ---- Task 4: the status door ----------------------------------------------

const hostsUsedStatusURL = "/api/cli/system/hosts-used/status"

// TestHostsUsedStatusDoor: operators only (a member gets the family's 404),
// the mode, and the marks counted by listing; the mode and floor objects are
// not marks. The drain counts it cannot know before Task 5 are null.
func TestHostsUsedStatusDoor(t *testing.T) {
	l := newLifetimesFx(t)
	get := func(token string) (int, map[string]any) {
		t.Helper()
		code, _, out := rawReq(t, http.MethodGet, l.fx.ts.URL+hostsUsedStatusURL, token, "")
		var m map[string]any
		_ = json.Unmarshal([]byte(out), &m)
		return code, m
	}
	if code, _ := get(l.member); code != http.StatusNotFound {
		t.Fatalf("a member's status = %d, want 404", code)
	}
	code, st := get(l.operator)
	if code != http.StatusOK || st["mode"] != provision.HostsModeIncomplete || st["marks"] != float64(0) {
		t.Fatalf("empty status = %d %v", code, st)
	}
	for _, k := range []string{"pending_allocations", "pending_retirements", "inflight_creates", "unfinished_moves"} {
		if _, ok := st[k]; ok {
			t.Fatalf("%s is still in the status: %v", k, st)
		}
	}
	for _, host := range []string{"a.shop.example.com", "b.shop.example.com"} {
		if code, out := (ltOn{lifetimesFx: l}).create(t, host); code != http.StatusCreated {
			t.Fatalf("create %s = %d %s", host, code, out)
		}
	}
	if _, err := provision.WriteHostsFloor(context.Background(), l.fx.rel, provision.HostsFloor{Version: "v0", Commit: "c"}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := provision.WriteHostsMode(context.Background(), l.fx.rel, provision.HostsModeIncomplete, ""); err != nil {
		t.Fatal(err)
	}
	if code, st = get(l.operator); code != http.StatusOK || st["marks"] != float64(2) {
		t.Fatalf("status after two creates = %d %v, want two marks", code, st)
	}
}
