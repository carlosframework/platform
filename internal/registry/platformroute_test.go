package registry

import (
	"context"
	"reflect"
	"testing"
)

const apexHost = "shop.bbw.apps.example.com"

func apexOf(src Route) Route {
	return Route{Host: apexHost, Kind: src.Kind, Socket: src.Socket, Addr: src.Addr, Backing: src.Backing,
		App: src.App, Status: "ready", Platform: true, Account: src.Account, Region: src.Region}
}

func TestAddPlatformRouteAddsOnlyWhatWasListed(t *testing.T) {
	source := legacyRow()
	source.Account = "bbw"
	set := func(q string, args ...any) func(*testing.T, *Registry) {
		return func(t *testing.T, r *Registry) {
			t.Helper()
			if _, err := r.sql.ExecContext(context.Background(), q+` WHERE host = '`+importHost+`'`, args...); err != nil {
				t.Fatal(err)
			}
		}
	}
	for name, c := range map[string]struct {
		since func(*testing.T, *Registry)
		want  bool
	}{
		"nothing changed":       {func(*testing.T, *Registry) {}, true},
		"a version was stamped": {set(`UPDATE routes SET version = 'v2'`), true},
		"the source is gone":    {set(`DELETE FROM routes`), false},
		"another account":       {set(`UPDATE routes SET account = 'baj'`), false},
		"another app":           {set(`UPDATE routes SET app = 'other'`), false},
		"another kind":          {set(`UPDATE routes SET kind = 'instance'`), false},
		"another address":       {set(`UPDATE routes SET addr = '127.0.0.1:9'`), false},
		"another socket":        {set(`UPDATE routes SET socket = '/run/x.sock'`), false},
		"another backing":       {set(`UPDATE routes SET backing = 'unit'`), false},
		"another channel":       {set(`UPDATE routes SET channel = 'edge'`), false},
		"another region":        {set(`UPDATE routes SET region = 'uk'`), false},
		"not ready":             {set(`UPDATE routes SET status = 'moving'`), false},
		"now a platform route":  {set(`UPDATE routes SET platform = 1`), false},
		"the hostname is taken": {func(t *testing.T, r *Registry) {
			mustUpsert(t, r, Route{Host: apexHost, Kind: "instance", App: "shop", Account: "bbw", Status: "ready", DBPath: "/data/x.db"})
		}, false},
		"the hostname is forward": {func(t *testing.T, r *Registry) {
			mustUpsert(t, r, Route{Host: apexHost, Kind: "instance", App: "shop", Account: "bbw", Status: "ready"})
			if _, err := r.sql.ExecContext(context.Background(), `UPDATE routes SET kind = 'forward' WHERE host = ?`, apexHost); err != nil {
				t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			reg := openTestRegistry(t)
			mustUpsert(t, reg, source)
			listed := mustRoute(t, reg, importHost)
			c.since(t, reg)
			before := dumpDB(t, reg)
			added, err := reg.AddPlatformRoute(apexOf(listed), listed)
			if err != nil || added != c.want {
				t.Fatalf("added %v, %v; want %v", added, err, c.want)
			}
			if !c.want {
				if after := dumpDB(t, reg); !reflect.DeepEqual(after, before) {
					t.Fatalf("it wrote:\nwas %v\nnow %v", before, after)
				}
				return
			}
			if got := mustRoute(t, reg, apexHost); !got.Platform || got.Addr != source.Addr || got.Account != "bbw" {
				t.Fatalf("the platform route is %+v", got)
			}
		})
	}
}
