package activator

import (
	"errors"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestAwakeAppsUsesOwnedEntries(t *testing.T) {
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "one.example.com", Account: "acct", App: "shop", Kind: "instance", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	for _, host := range []string{"alias.example.com", "second-alias.example.com"} {
		if err := reg.UpsertAlias(registry.RouteAlias{Alias: host, Host: "one.example.com", Account: "acct", App: "shop"}); err != nil {
			t.Fatal(err)
		}
	}
	a := &Service{fences: make(map[string]uint64), Routes: reg}
	add := func(host, account, app string) *actEntry {
		e := &actEntry{host: host, state: actAwake, rep: &fakeRep{},
			route: registry.Route{Host: host, Account: account, App: app, Hibernate: true}}
		a.putEntryLocked(host, e)
		return e
	}
	add("one.example.com", "acct", "shop").sidecar = &fakeProc{}
	add("two.example.com", "acct", "shop")
	add("other.example.com", "other", "shop")
	worker := add("worker.example.com", "acct", "jobs")
	worker.worker = true
	worker.route.Kind = "sidecar"
	worker.route.Hibernate = false
	add("waking.example.com", "acct", "shop").state = actWaking
	add("stopping.example.com", "acct", "shop").state = actStopping
	add("fenced.example.com", "acct", "shop")
	a.fences["fenced.example.com"] = 1
	add("lost.example.com", "acct", "shop").rep = &fakeRep{err: errors.New("lease lost")}
	add("no-lease.example.com", "acct", "shop").rep = nil
	add("invalid-app.example.com", "acct", "../shop")
	add("no-app.example.com", "acct", "")
	add("legacy.example.com", "", "legacy")
	want := map[string]int{"acct/shop": 2, "other/shop": 1, "acct/jobs": 1, release.OpsAccount + "/legacy": 1}
	if got := a.AwakeApps(); !reflect.DeepEqual(got, want) {
		t.Fatalf("awake apps = %v, want %v", got, want)
	}
	got := a.AwakeApps()
	got["acct/shop"] = 99
	delete(got, "acct/jobs")
	if fresh := a.AwakeApps(); !reflect.DeepEqual(fresh, want) {
		t.Fatalf("returned map changed service: %v", fresh)
	}
	a.shuttingDown = true
	if got := a.AwakeApps(); len(got) != 0 {
		t.Fatalf("shutdown counts = %v", got)
	}
	if got := (&Service{}).AwakeApps(); got == nil || len(got) != 0 {
		t.Fatalf("empty service must return fresh empty map: %v", got)
	}
}
