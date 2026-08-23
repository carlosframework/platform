package schedule

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func convergeFixture(t *testing.T) (*registry.Registry, *release.DirStore) {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "r.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	for _, rt := range []registry.Route{
		{Host: "a.bab.oncarlos.com", Kind: "instance", Account: "bab", App: "app", Status: "ready", Hibernate: true},
		{Host: "b.bab.oncarlos.com", Kind: "instance", Account: "bab", App: "app", Status: "ready", Hibernate: true},
		{Host: "u.bab.oncarlos.com", Kind: "instance", Account: "bab", App: "app", Status: "ready", Backing: registry.BackingUnit},
		{Host: "other.bab.oncarlos.com", Kind: "instance", Account: "bab", App: "other", Status: "ready"},
		{Host: "site.bab.oncarlos.com", Kind: "static", Account: "bab", App: "site", Status: "ready"},
	} {
		if err := reg.Upsert(rt); err != nil {
			t.Fatal(err)
		}
	}
	return reg, release.NewDirStore(t.TempDir())
}

func TestConvergeMaterialisesDeclarationPerExecInstance(t *testing.T) {
	reg, st := convergeFixture(t)
	ctx := context.Background()
	now := at("2026-08-23T13:07:00Z")
	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sync", Every: "6h", Path: "/jobs/sync"}, now)
	var reports []Status
	c := NewConverger(reg, st, "box1", func(_ registry.Route, s Status) { reports = append(reports, s) })
	c.Now = func() time.Time { return now }
	if err := c.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"a.bab.oncarlos.com", "b.bab.oncarlos.com"} {
		tm, err := reg.GetTimer(h, "sync")
		if err != nil {
			t.Fatalf("%s: %v", h, err)
		}
		if tm.Kind != KindSchedule || tm.Spec != "every 6h0m0s" || tm.Path != "/jobs/sync" || tm.NextAt != at("2026-08-23T18:00:00Z").Unix() {
			t.Fatalf("%s: %+v", h, tm)
		}
	}
	if rows, _ := reg.TimersFor("u.bab.oncarlos.com"); len(rows) != 0 {
		t.Fatal("unit-backed host got rows")
	}
	if rows, _ := reg.TimersFor("other.bab.oncarlos.com"); len(rows) != 0 {
		t.Fatal("undeclared app got rows")
	}
	// Reports: a and b with a timer each, u as unsupported. Nothing for site.
	byHost := map[string]Status{}
	for _, r := range reports {
		byHost[r.Host] = r
	}
	if len(byHost["a.bab.oncarlos.com"].Timers) != 1 || byHost["a.bab.oncarlos.com"].Box != "box1" {
		t.Fatalf("report a = %+v", byHost["a.bab.oncarlos.com"])
	}
	if byHost["u.bab.oncarlos.com"].Unsupported == "" {
		t.Fatalf("unit host not reported unsupported: %+v", byHost)
	}
	if _, ok := byHost["site.bab.oncarlos.com"]; ok {
		t.Fatal("static route reported")
	}

	// A second pass with nothing changed: no new reports, next_at untouched.
	reports = nil
	reg.MarkTimerFired("a.bab.oncarlos.com", "sync", now.Unix(), "204", 10, 0, 999)
	if err := c.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if len(reports) != 0 {
		t.Fatalf("unchanged pass reported %d hosts", len(reports))
	}
	if tm, _ := reg.GetTimer("a.bab.oncarlos.com", "sync"); tm.NextAt != 999 {
		t.Fatalf("unchanged pass moved next_at: %+v", tm)
	}
}

func TestConvergeRemovesUndeclaredAndKeepsOnce(t *testing.T) {
	reg, st := convergeFixture(t)
	ctx := context.Background()
	now := at("2026-08-23T13:07:00Z")
	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sync", Every: "6h", Path: "/jobs/sync"}, now)
	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "gone", Every: "1h", Path: "/jobs/gone"}, now)
	reg.UpsertTimer(registry.Timer{Host: "a.bab.oncarlos.com", Name: "remind", Kind: KindOnce, Spec: "at 99999999999", Path: "/r", NextAt: 99999999999})
	c := NewConverger(reg, st, "box1", nil)
	c.Now = func() time.Time { return now }
	c.Pass(ctx)
	RemoveSchedule(ctx, st, "bab", "app", "gone", now)
	if err := c.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	rows, _ := reg.TimersFor("a.bab.oncarlos.com")
	names := map[string]bool{}
	for _, r := range rows {
		names[r.Name] = true
	}
	if !names["sync"] || !names["remind"] || names["gone"] {
		t.Fatalf("rows = %v", names)
	}
}

func TestConvergeRunSignalFiresOnceAcrossInstances(t *testing.T) {
	reg, st := convergeFixture(t)
	ctx := context.Background()
	now := at("2026-08-23T13:07:00Z")
	UpsertSchedule(ctx, st, "bab", "app", Schedule{Name: "sync", Every: "6h", Path: "/jobs/sync"}, now)
	c := NewConverger(reg, st, "box1", nil)
	c.Now = func() time.Time { return now }
	c.Pass(ctx)
	// A run signal that predates this converger is history, not a request.
	TouchRun(ctx, st, "bab", "app", "sync", now)
	c2 := NewConverger(reg, st, "box1", nil)
	c2.Now = func() time.Time { return now }
	c2.Pass(ctx)
	if tm, _ := reg.GetTimer("a.bab.oncarlos.com", "sync"); tm.NextAt == now.Unix() {
		t.Fatal("a pre-existing run signal was replayed at seed")
	}
	TouchRun(ctx, st, "bab", "app", "sync", now)
	c2.Pass(ctx)
	for _, h := range []string{"a.bab.oncarlos.com", "b.bab.oncarlos.com"} {
		if tm, _ := reg.GetTimer(h, "sync"); tm.NextAt != now.Unix() {
			t.Fatalf("%s not fired: %+v", h, tm)
		}
	}
	reg.MarkTimerFired("a.bab.oncarlos.com", "sync", now.Unix(), "204", 1, 0, 777)
	c2.Pass(ctx) // same etag: must not re-fire
	if tm, _ := reg.GetTimer("a.bab.oncarlos.com", "sync"); tm.NextAt != 777 {
		t.Fatal("run signal replayed on an unchanged etag")
	}
}

func TestConvergePrunesRemovedHosts(t *testing.T) {
	reg, st := convergeFixture(t)
	ctx := context.Background()
	reg.UpsertTimer(registry.Timer{Host: "removed.bab.oncarlos.com", Name: "x", Kind: KindSchedule, Spec: "every 1h0m0s", Path: "/p", NextAt: 1})
	c := NewConverger(reg, st, "box1", nil)
	if err := c.Pass(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, _ := reg.TimersFor("removed.bab.oncarlos.com"); len(rows) != 0 {
		t.Fatal("orphan rows survived")
	}
}
