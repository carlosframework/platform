package console

import (
	"context"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// S3 polling part 4, Task 9 (spec §3.3, §4): the readers that stay exactly
// as today. Each judges every record it walks, because each decides
// something only a whole, judged set can answer; part 4's selectors are not
// theirs to use. These witnesses pin that, beside part 3's request pins.

// TestFleetRelabelGateHoldsOnOffPlacementFailure: fleet inventory
// (fleetbox.go) judges every record of an app placed on the fleet, its
// off-placement ones included, and any record it cannot judge makes the
// inventory incomplete, which refuses relabelling (fleetrelabel.go, codex 1).
// shop has a record in region ie, which no fleet decision uses; its slot
// will not read, and a record on a lost box would otherwise move. The pass
// writes nothing; once the slot reads, the move is made.
func TestFleetRelabelGateHoldsOnOffPlacementFailure(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-rl-offplacement", "pi-1", "pi-2")
	for i, h := range []string{"a.example.com", "b.example.com"} {
		box := []string{"pi-1", "pi-2"}[i]
		putFleetRecord(t, fx, "shop", h, func(r *provision.Record) { r.FleetBox, r.Incarnation = box, 1 })
		writeSlot(t, fx.rel, h, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: fx.sqid, App: "shop"})
	}
	const off = "ie.example.com"
	putFleetRecord(t, fx, "shop", off, func(r *provision.Record) { r.Region, r.Incarnation = "ie", 1 })
	writeSlot(t, fx.rel, off, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: fx.sqid, App: "shop"})

	ctx := provision.WithLifetimes(context.Background(), provision.NewLifetimeJudge())
	pass := func() {
		t.Helper()
		if err := fx.srv.fleetRelabelPass(ctx, time.Now()); err != nil {
			t.Fatalf("relabel pass: %v", err)
		}
	}
	pass() // warm, every slot readable
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
		t.Fatalf("fixture: a is on %q before pi-1 is lost", r.FleetBox)
	}

	// pi-1 is lost, so a would move; the off-placement record's slot cannot
	// be read.
	piBeat(t, fx, "pi-1", true, time.Now().Add(-21*time.Minute), release.FleetBoxLabelFloor)
	cs := newCountStore(fx.rel)
	fx.srv.cfg.Releases = &failGetStore{Store: cs, key: provision.HostIncarnationKey(off)}
	recs, _, complete, err := fx.srv.fleetInventoryFor(ctx, "pi")
	if err != nil {
		t.Fatal(err)
	}
	if complete {
		t.Fatal("the inventory is complete with an off-placement slot unread")
	}
	if len(recs) != 2 {
		t.Fatalf("the inventory holds %d records; want the 2 placed on pi", len(recs))
	}
	cs.reset()
	pass()
	if n := cs.recordPuts(); n != 0 {
		t.Fatalf("a pass with an off-placement slot unread wrote %d records; want none", n)
	}
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-1" {
		t.Fatalf("a moved to %q while an off-placement slot was unreadable", r.FleetBox)
	}

	// The slot reads again: the move the pass held back is made.
	fx.srv.cfg.Releases = fx.rel
	pass()
	if r := shopRec(t, fx, "a.example.com"); r.FleetBox != "pi-2" {
		t.Fatalf("a is on %q once every slot reads; want pi-2", r.FleetBox)
	}
}

// TestAppNamesFallbackRowUnchanged: status appNames (usageattrib.go) judges
// every record, so a record whose lifetime has ended (its slot retired) or
// cannot be judged (its slot unreadable) gives no app, and the live view's
// row falls back to the console box's route or stays blank-app, as today.
// A body alone cannot tell (codex 4): unjudged, every record names its app.
func TestAppNamesFallbackRowUnchanged(t *testing.T) {
	fx, _, _ := fleetBoxWorld(t, "code-appnames-fallback")
	const live, stale, unread = "live.example.com", "stale.example.com", "unread.example.com"
	for _, h := range []string{live, stale, unread} {
		putFleetRecord(t, fx, "shop", h, func(r *provision.Record) { r.Incarnation = 1 })
	}
	writeSlot(t, fx.rel, live, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: fx.sqid, App: "shop"})
	writeSlot(t, fx.rel, stale, provision.HostIncarnation{Incarnation: 1, State: provision.SlotRetired, Account: fx.sqid, App: "shop", Intent: "retire stale"})
	writeSlot(t, fx.rel, unread, provision.HostIncarnation{Incarnation: 1, State: provision.SlotLive, Account: fx.sqid, App: "shop"})
	fx.srv.cfg.Releases = &failGetStore{Store: fx.rel, key: provision.HostIncarnationKey(unread)}

	// Fixture: unjudged, every record's body names its app.
	all := fx.srv.appNames(context.Background())
	for _, h := range []string{live, stale, unread} {
		if o, ok := all[h]; !ok || o.App != "shop" || o.Account != fx.sqid {
			t.Fatalf("fixture: unjudged, %s names %+v (%v); want %s's shop", h, o, ok, fx.sqid)
		}
	}

	got := fx.srv.appNames(provision.WithLifetimes(context.Background(), provision.NewLifetimeJudge()))
	if o, ok := got[live]; !ok || o.App != "shop" || o.Account != fx.sqid {
		t.Fatalf("the live record names %+v (%v); want %s's shop", o, ok, fx.sqid)
	}
	for _, h := range []string{stale, unread} {
		if o, ok := got[h]; ok {
			t.Fatalf("%s names %+v; want no app (the row falls back)", h, o)
		}
	}
}

// TestUnchangedReadersCallFullWalks: the readers spec §3.3 keeps as they are
// call only the unchanged, unfiltered walks. A source scan of each file
// finds no selector, no ListAllRecordsSelected, no Coverage and no
// filtered-pass seam, and finds the full walk the reader is known by; and
// the provision wrappers those readers call pass ListAllRecordsSelected a
// nil selector.
func TestUnchangedReadersCallFullWalks(t *testing.T) {
	// Each file and the identifiers that show it still reads as today.
	readers := map[string][]string{
		"usageattrib.go":           {"ListAllRecordsTolerantJudged"},
		"lifetimes_read.go":        {"ListRecordsStrictJudged", "ListAllRecordsStrictJudged", "ListAllRecordsTolerantJudged", "ReadRecordJudged"},
		"fleetbox.go":              {"Observe", "ObserveWith"},
		"../host/steering_loop.go": {"ListAllRecordsStrictJudged"},
		"economicspass.go":         {"ListAllRecordsStrictJudged"},
		"../domains/claims.go":     {"ObserveInstance"},
	}
	forbidden := func(name string) bool {
		if strings.Contains(name, "Selector") {
			return true // provision.Selector and every reader's selector func
		}
		switch name {
		case "ListAllRecordsSelected", "ListedRecord", "Coverage", "Certifies",
			"JudgeSelected", "ForceFilteredForTest", "JudgeAllForced":
			return true
		}
		return false
	}
	for file, want := range readers {
		idents := sourceIdents(t, file)
		for _, name := range idents {
			if forbidden(name) {
				t.Errorf("%s uses %s: an unchanged reader passes no selector (spec §3.3)", file, name)
			}
		}
		for _, w := range want {
			if !slices.Contains(idents, w) {
				t.Errorf("%s no longer calls %s: re-check it still reads every record as today", file, w)
			}
		}
	}

	// The wrappers: each passes ListAllRecordsSelected a nil selector.
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.Join("..", "provision", "lifetime_judge.go"), nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	wrappers := map[string]bool{"ListAllRecordsStrictJudged": false, "ListAllRecordsStrictJudgedShared": false, "ListAllRecordsTolerantJudged": false}
	for _, d := range f.Decls {
		fn, ok := d.(*ast.FuncDecl)
		if !ok || fn.Body == nil {
			continue
		}
		if _, ok := wrappers[fn.Name.Name]; !ok {
			continue
		}
		ast.Inspect(fn.Body, func(n ast.Node) bool {
			call, ok := n.(*ast.CallExpr)
			if !ok {
				return true
			}
			if id, ok := call.Fun.(*ast.Ident); !ok || id.Name != "ListAllRecordsSelected" {
				return true
			}
			last, ok := call.Args[len(call.Args)-1].(*ast.Ident)
			if !ok || last.Name != "nil" {
				t.Errorf("%s passes ListAllRecordsSelected a selector", fn.Name.Name)
			}
			wrappers[fn.Name.Name] = true
			return true
		})
	}
	for name, seen := range wrappers {
		if !seen {
			t.Errorf("%s no longer calls ListAllRecordsSelected: re-check that it judges every record", name)
		}
	}
}

// sourceIdents is every identifier in the Go file at path (relative to this
// package), comments excluded.
func sourceIdents(t *testing.T, path string) []string {
	t.Helper()
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, filepath.FromSlash(path), nil, 0)
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	var out []string
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			out = append(out, id.Name)
		}
		return true
	})
	return out
}
