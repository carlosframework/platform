package edge

import (
	"encoding/json"
	"testing"

	"github.com/carlosframework/platform/internal/edgesfile"
)

func TestRoleServingProjection(t *testing.T) {
	for _, tc := range []struct {
		key   string
		value any
	}{{"box_role", "booting"}, {"box_role", "drain"}, {"box_role", "platform"}, {"box_role", false}, {"admitted", false}, {"admitted", nil}, {"admitted", "true"}, {"drained", true}, {"drained", nil}} {
		peer := wakeFile("peer")
		peer["box_role"], peer["admitted"], peer["drained"] = "serve", true, false
		peer[tc.key] = tc.value
		m := wakeMap(t, wakeFile("self"), peer)
		wantWakeRefs(t, m, "self")
		if _, ok := m.boxInView("peer", wakeNow); !ok {
			t.Fatal("safety addition removed holder")
		}
	}
	peer := wakeFile("peer")
	peer["box_role"] = "serve"
	peer["admitted"] = true
	peer["drained"] = false
	wantWakeRefs(t, wakeMap(t, wakeFile("self"), peer), "peer", "self")
}
func TestRoleHomeElection(t *testing.T) {
	for _, role := range []string{"booting", "drain", "platform"} {
		closed := wakeFile("g-first")
		closed["box_role"] = role
		closed["admitted"] = role != "booting"
		closed["drained"] = false
		closed["hosts"] = map[string]any{wakeRoute.Host: map[string]any{"role": "home", "stamp": 99, "account": wakeRoute.Account, "app": wakeRoute.App}}
		peer := wakeFile("z-peer")
		peer["box_role"], peer["admitted"], peer["drained"] = "serve", true, false
		bodies := map[string][]byte{edgesfile.Key("g-first"): wakeBody(t, closed), edgesfile.Key("z-peer"): wakeBody(t, peer)}
		var files []edgesfile.PlacementView
		for key, body := range bodies {
			var f edgesfile.PlacementView
			if err := json.Unmarshal(body, &f); err != nil {
				t.Fatal(err)
			}
			f.Key = key
			files = append(files, f)
		}
		home, ok, err := FoldedHome(bodies, "observer", wakeRoute.Host)
		if err != nil || !ok || home != "z-peer" {
			t.Fatalf("role %s elected %s %v %v", role, home, ok, err)
		}
		won, _, err := edgesfile.ElectHomesForEveryReader(files)
		if err != nil || won[wakeRoute.Host].Box != "z-peer" {
			t.Fatalf("console %v %v", won, err)
		}
		delete(bodies, edgesfile.Key("z-peer"))
		if home, ok, err = FoldedHome(bodies, "observer", wakeRoute.Host); err != nil || ok {
			t.Fatalf("closed home %s %v %v", home, ok, err)
		}
	}
}
