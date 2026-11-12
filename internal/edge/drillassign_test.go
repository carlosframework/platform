package edge

import (
	"fmt"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// drillMap is wakeMap seen from the box self: the same edges files, folded
// for that box.
func drillMap(t *testing.T, self string, files ...map[string]any) *homeMap {
	t.Helper()
	m := wakeMap(t, files...)
	m.self = self
	m.snap.hosts, _ = foldHomes(m.snap.files, self, m.privateDial)
	return m
}

// drillView is the agent's duty view (internal/host dutyView) over a home
// map at wakeNow: the sidecar projection for a sidecar, DutySnapshot's
// otherwise.
func drillView(m *homeMap, rt registry.Route) boxchoice.WakeSnapshot {
	if rt.IsSidecar() {
		return m.dutySnapshot(rt, wakeNow, provision.PlacementAny)
	}
	return m.wakeSnapshot(rt, wakeNow)
}

// drillers are the boxes whose nightly drill tests rt: those whose own
// view is usable and whose HRW over its serving set names themselves.
func drillers(boxes map[string]*homeMap, rt registry.Route) []string {
	var out []string
	for _, ref := range drillRefs {
		m := boxes[ref]
		if m == nil {
			continue
		}
		s := drillView(m, rt)
		if !s.Usable || len(s.Serving) == 0 {
			continue
		}
		var refs []string
		for _, c := range s.Serving {
			refs = append(refs, c.BoxID)
		}
		if w, ok := boxchoice.HRW(rt.Host, refs); ok && w == ref {
			out = append(out, ref)
		}
	}
	return out
}

var drillRefs = []string{"g-0123456789abcdef0123", "g-fedcba9876543210fedc", "g-00000000000000000000"}

// TestDrillAssignmentCoversEveryHost (F2-2, F2-5): three group boxes in
// one region, each computing the drill assignment from its own fold of
// the same edges files. Every host is drilled by at least one usable box,
// and by exactly one in steady state. A box that counts itself before it
// advertises a host, or that has no signing key to see its peers, may
// double a host; none of the cases leaves a host undrilled.
func TestDrillAssignmentCoversEveryHost(t *testing.T) {
	a, b, c := drillRefs[0], drillRefs[1], drillRefs[2]
	var routes []registry.Route
	hosts := map[string]any{}
	for n := range 60 {
		rt := registry.Route{Host: fmt.Sprintf("h%d.example.com", n), Account: release.OpsAccount, App: "shop", HA: true}
		routes = append(routes, rt)
		hosts[rt.Host] = map[string]any{"role": "home", "account": rt.Account, "app": rt.App}
	}
	var sidecars []registry.Route
	for n := range 30 {
		sidecars = append(sidecars, registry.Route{Host: fmt.Sprintf("bot%d.shop.bab.sidecar.internal", n), Account: "bab", App: "shop", Kind: provision.SidecarKind, Provisioned: true, HA: true})
	}
	file := func(ref string) map[string]any {
		f := wakeFile(ref)
		f["hosts"] = hosts
		return f
	}
	sidecarFile := func(ref string) map[string]any {
		f := wakeFile(ref)
		delete(f, "placement")
		f["hosts"] = map[string]any{}
		f["served_pools"] = []string{""}
		return f
	}
	build := func(files map[string]map[string]any) map[string]*homeMap {
		all := []map[string]any{files[a], files[b], files[c]}
		out := map[string]*homeMap{}
		for _, ref := range drillRefs {
			out[ref] = drillMap(t, ref, all...)
		}
		return out
	}
	for _, tc := range []struct {
		name string
		// mutate edits the files (and then the maps) before the check.
		mutate    func(files map[string]map[string]any)
		mutateMap func(boxes map[string]*homeMap)
		routes    []registry.Route
		file      func(string) map[string]any
		// want is how many boxes drill rt, given the winner over all three.
		want func(all string) int
		// never drills nothing.
		never string
	}{
		{name: "steady", want: func(string) int { return 1 }},
		{
			// A box counts itself before it advertises a host
			// (TestWakeSnapshotSelfAdoptsBeforePublication); its peers
			// don't count it yet, so the host may be drilled twice.
			name:   "own file not advertising yet",
			mutate: func(f map[string]map[string]any) { f[c]["hosts"] = map[string]any{} },
			want: func(all string) int {
				if all == c {
					return 2
				}
				return 1
			},
		},
		{
			name:   "draining box",
			mutate: func(f map[string]map[string]any) { f[c]["draining"] = true },
			want:   func(string) int { return 1 },
			never:  c,
		},
		{
			name: "peer file older than 15 minutes",
			mutate: func(f map[string]map[string]any) {
				f[c]["generation"] = wakeNow.Add(-15*time.Minute - time.Second).Format(time.RFC3339Nano)
			},
			want:  func(string) int { return 1 },
			never: c,
		},
		{
			// Without a signing key a box sees no peer, so it names itself
			// for every host; its peers still count it.
			name:      "box with no signing key",
			mutateMap: func(m map[string]*homeMap) { m[c].keyCurrent = nil },
			want: func(all string) int {
				if all == c {
					return 1
				}
				return 2
			},
		},
		{name: "sidecar routes", routes: sidecars, file: sidecarFile, want: func(string) int { return 1 }},
		{
			// An HA box rewrites its edges file every 5 minutes whether or
			// not its hosts changed (internal/host/edgesfile.go), so a quiet
			// box's file is at most about that old and still counts.
			name: "quiet box",
			mutate: func(f map[string]map[string]any) {
				f[c]["generation"] = wakeNow.Add(-5*time.Minute - 30*time.Second).Format(time.RFC3339Nano)
			},
			want: func(string) int { return 1 },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mk := file
			if tc.file != nil {
				mk = tc.file
			}
			files := map[string]map[string]any{a: mk(a), b: mk(b), c: mk(c)}
			if tc.mutate != nil {
				tc.mutate(files)
			}
			boxes := build(files)
			if tc.mutateMap != nil {
				tc.mutateMap(boxes)
			}
			rts := routes
			if tc.routes != nil {
				rts = tc.routes
			}
			counts := map[int]int{}
			drilled := map[string]int{}
			for _, rt := range rts {
				all, _ := boxchoice.HRW(rt.Host, drillRefs)
				got := drillers(boxes, rt)
				if len(got) == 0 {
					t.Fatalf("%s: drilled by no box", rt.Host)
				}
				if want := tc.want(all); len(got) != want {
					t.Fatalf("%s: drilled by %v, want %d box(es) (winner over all three %s)", rt.Host, got, want, all)
				}
				counts[len(got)]++
				for _, ref := range got {
					drilled[ref]++
					if ref == tc.never {
						t.Fatalf("%s: drilled by %s, which must drill nothing", rt.Host, ref)
					}
				}
			}
			for _, ref := range drillRefs {
				if ref != tc.never && drilled[ref] == 0 {
					t.Fatalf("%s drilled no host: %v", ref, drilled)
				}
			}
			if tc.want(c) != tc.want(a) && counts[2] == 0 {
				t.Fatalf("no host was doubled, so the case is not exercised: %v", counts)
			}
		})
	}
}
