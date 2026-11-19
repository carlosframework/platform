package lease_test

import (
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/replicagen"
)

// Task 11c (8a3d302 for Paul): every time storage generations retirement
// compares is the store's, never the box's. head.json's times and the trim
// come from the holder's store clock (the Date of its lock writes plus
// the monotonic time since), retirement's now is the Date of the switch's
// own PUT, and abandoned ages are LastModified.

// TestRetirementReadsNoBoxClock: the trim and retirement functions never
// read a wall clock, the box's (boxNow) or the process's (time.Now,
// time.Since).
func TestRetirementReadsNoBoxClock(t *testing.T) {
	guarded := map[string]bool{
		"Switch": true, "startFirst": true, "SwitchedAt": true, "switchedHead": true, "setSwitched": true,
		"RetireGenerations": true, "retireOne": true, "Retire": true,
		"TrimHistory": true, "leftHistory": true, "PutHeadAt": true,
	}
	found := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range []string{"gentake.go", "genretire.go", "head.go"} {
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok || !guarded[fn.Name.Name] {
				continue
			}
			found[fn.Name.Name] = true
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.SelectorExpr:
					if id, ok := x.X.(*ast.Ident); ok && id.Name == "time" && (x.Sel.Name == "Now" || x.Sel.Name == "Since" || x.Sel.Name == "Until") {
						t.Errorf("%s (%s) reads time.%s: retirement times are the store's", fn.Name.Name, fset.Position(x.Pos()), x.Sel.Name)
					}
				case *ast.Ident:
					if x.Name == "boxNow" {
						t.Errorf("%s (%s) reads the box clock: retirement times are the store's", fn.Name.Name, fset.Position(x.Pos()))
					}
				}
				return true
			})
		}
	}
	for name := range guarded {
		if !found[name] {
			t.Errorf("guarded function %s not found: renamed? keep the guard current", name)
		}
	}
}

// storeTimeRetirement is the scenario both the fake (fx.m.Date following
// its own clock) and MinIO run: the box's clock is two days ahead of the
// store's, and the switch and retirement still judge every age by store
// time. head.json holds, besides the seed's generation, g-3 that ended six
// days ago (inside the window) and g-2 that ended eight days ago
// (outside); g-4 is an abandoned generation written just now. A box clock
// two days ahead would see g-3 at eight days and g-4 at two; the store
// time keeps both, and retires only g-2.
func storeTimeRetirement(t *testing.T, fx *genFixture) {
	t.Helper()
	timer, ok := fx.st.(release.StoreTimer)
	if !ok {
		t.Fatalf("fixture: %T reports no store time", fx.st)
	}
	storeNow := func() time.Time {
		t.Helper()
		_, at, err := timer.PutAt(ctx, fx.loc+"/probe", []byte(time.Now().String()), "")
		if err != nil {
			_ = fx.st.Delete(ctx, fx.loc+"/probe")
			if _, at, err = timer.PutAt(ctx, fx.loc+"/probe", []byte("probe"), ""); err != nil {
				t.Fatal(err)
			}
		}
		if err := fx.st.Delete(ctx, fx.loc+"/probe"); err != nil {
			t.Fatal(err)
		}
		if at.IsZero() {
			t.Fatal("fixture: the store sent no Date")
		}
		return at
	}
	seedGen, _ := fx.seed(t, time.Minute, 3)
	for range 4 { // lock generations 2-5 never switch: mine will be 6
		h := fx.acquire(t, time.Minute)
		if err := h.Release(ctx); err != nil {
			t.Fatal(err)
		}
	}
	g2, g3, g4 := replicagen.Name(2), replicagen.Name(3), replicagen.Name(4)
	for _, g := range []string{g2, g3, g4} {
		if _, err := fx.vs.PutIfAbsent(ctx, fx.bucket, replicagen.Prefix(fx.loc, g)+"0000/0000000000000001-0000000000000001.ltx", []byte("ltx of "+g)); err != nil {
			t.Fatal(err)
		}
	}
	head, etag, found := fx.head(t)
	if !found || head.Generation != seedGen {
		t.Fatalf("head.json %+v, want %s", head, seedGen)
	}
	now0 := storeNow()
	head.History = []lease.HeadHistory{
		{Generation: g3, EndedAt: now0.Add(-6 * 24 * time.Hour)},
		{Generation: g2, EndedAt: now0.Add(-lease.SnapshotRetention - lease.RetireGrace - time.Hour)},
	}
	if _, err := lease.PutHead(ctx, fx.st, fx.loc, head, etag); err != nil {
		t.Fatal(err)
	}

	box := time.Now().Add(48 * time.Hour)
	t.Cleanup(lease.SetBoxNowForTest(func() time.Time { return time.Now().Add(48 * time.Hour) }))
	boxB()
	held := fx.acquire(t, time.Minute)
	tk, err := held.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L2"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lease.RestoreTake(ctx, filepath.Join(t.TempDir(), "w.example.com.db"), tk); err != nil {
		t.Fatal(err)
	}
	before := storeNow()
	if err := tk.Switch(ctx); err != nil {
		t.Fatal(err)
	}
	after := storeNow()
	at := tk.SwitchedAt()
	if at.Before(before.Add(-time.Second)) || at.After(after.Add(time.Second)) {
		t.Fatalf("the switch's store time %s is not between the store's %s and %s", at, before, after)
	}
	written, _, _ := fx.head(t)
	if d := written.CreatedBy.At.Sub(at); d < -5*time.Second || d > 5*time.Second || written.CreatedBy.At.After(box.Add(-time.Hour)) {
		t.Fatalf("head.json created_by.at %s: want the store's time (switch %s), not the box's (%s)", written.CreatedBy.At, at, box)
	}
	var names []string
	for _, e := range written.History {
		names = append(names, e.Generation)
		if e.Generation == seedGen && !e.EndedAt.Equal(written.CreatedBy.At) {
			t.Errorf("%s ended_at %s, want the switch's created_by.at %s", seedGen, e.EndedAt, written.CreatedBy.At)
		}
	}
	if !slices.Equal(names, []string{seedGen, g3}) {
		t.Fatalf("history %v, want %s and %s (inside the window by store time); %s trimmed", names, seedGen, g3, g2)
	}
	stats, err := held.Retire(ctx, fx.st, fx.vs, held.Err)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(stats.Retired, []string{g2}) || !slices.Equal(stats.Young, []string{g4}) {
		t.Fatalf("retirement %+v: want only %s retired and %s kept young", stats, g2, g4)
	}
	for g, want := range map[string]bool{g2: false, g3: true, g4: true, seedGen: true} {
		if got := len(currentBodies(t, fx, replicagen.Prefix(fx.loc, g))) > 0; got != want {
			t.Errorf("%s current %v, want %v", g, got, want)
		}
	}
	if err := held.Release(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestRetirementUsesStoreTime(t *testing.T) {
	haBox(t)
	fx := newGenFixture(t)
	fx.m.Date = fx.m.Now // the store's Date follows its own clock: 2026-10-05, well behind this box's
	storeTimeRetirement(t, fx)
}

// No Date header, no store time: a take whose lock writes carried none
// cannot write head.json's times and fails its switch, writing nothing; a
// switch whose own PUT carried none lands, and its retirement is skipped
// (ErrNoStoreTime), never judged by the box's clock.
func TestNoStoreTime(t *testing.T) {
	haBox(t)
	t.Run("no-date-at-all", func(t *testing.T) {
		fx := newGenFixture(t)
		_, _ = fx.seed(t, time.Minute, 3)
		fx.m.Date = func() time.Time { return time.Time{} }
		held := fx.acquire(t, time.Minute)
		tk, err := held.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L2"})
		if err != nil {
			t.Fatal(err)
		}
		before, etag, _ := fx.head(t)
		if err := tk.Switch(ctx); !errors.Is(err, lease.ErrNoStoreTime) {
			t.Fatalf("switch with no store time: %v, want ErrNoStoreTime", err)
		}
		if after, etag2, _ := fx.head(t); etag2 != etag || after.Generation != before.Generation {
			t.Fatalf("head.json changed: %+v", after)
		}
		if err := held.Release(ctx); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("no-date-on-the-switch", func(t *testing.T) {
		fx := newGenFixture(t)
		_, _ = fx.seed(t, time.Minute, 3)
		held := fx.acquire(t, time.Minute)
		tk, err := held.StartGeneration(ctx, fx.st, fx.vs, lease.TakeOptions{Self: selfB, Lifetime: "L2"})
		if err != nil {
			t.Fatal(err)
		}
		fx.m.Date = func() time.Time { return time.Time{} }
		if err := tk.Switch(ctx); err != nil {
			t.Fatal(err)
		}
		if !tk.SwitchedAt().IsZero() {
			t.Fatalf("switched at %s with no Date", tk.SwitchedAt())
		}
		fx.setPhase("retire")
		if _, err := held.Retire(ctx, fx.st, fx.vs, held.Err); !errors.Is(err, lease.ErrNoStoreTime) {
			t.Fatalf("retire: %v, want ErrNoStoreTime", err)
		}
		if r := fx.requests("retire"); len(r) != 0 {
			t.Fatalf("a skipped retirement sent %v", r)
		}
		fx.setPhase("")
		fx.m.Date = nil
		if err := held.Release(ctx); err != nil {
			t.Fatal(err)
		}
	})
}
