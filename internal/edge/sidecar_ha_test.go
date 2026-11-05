package edge

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"reflect"
	"testing"
)

func TestSidecarDutyPoolProjection(t *testing.T) {
	rt := registry.Route{Host: "bot.shop.bab.sidecar.internal", Account: "bab", App: "shop", Kind: provision.SidecarKind, Provisioned: true, HA: true, Pool: "hapair"}
	file := func(ref string, pools any) map[string]any {
		f := wakeFile(ref)
		delete(f, "placement")
		f["hosts"] = map[string]any{}
		f["served_pools"] = pools
		f["accepts_inbound"] = true
		return f
	}
	for _, tc := range []struct {
		name  string
		pools any
		want  bool
	}{
		{"named", []string{"hapair"}, true}, {"shared-only", []string{""}, false}, {"empty", []string{}, false}, {"null", nil, false}, {"absent", "absent", false}, {"wrong-type", 12, false}, {"null-entry", []any{nil, "hapair"}, false}, {"space", []string{" hapair"}, false}, {"case", []string{"HAPAIR"}, false}, {"duplicate", []string{"hapair", "hapair"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			peer := file("peer", tc.pools)
			if tc.name == "absent" {
				delete(peer, "served_pools")
			}
			m := wakeMap(t, file("self", []string{"", "hapair"}), peer)
			snap := m.dutySnapshot(rt, wakeNow, provision.PlacementAny)
			want := []string{"self"}
			if tc.want {
				want = []string{"peer", "self"}
			}
			if !snap.Usable || !reflect.DeepEqual(wakeRefs(snap), want) {
				t.Fatalf("projection %+v want %v", snap, want)
			}
			if len(m.Hosts()) != 0 || len(m.ServedHosts()) != 0 {
				t.Fatal("synthetic public host")
			}
		})
	}
}

func TestSidecarDutyPoolProjectionPlacement(t *testing.T) {
	rt := registry.Route{Host: "bot.shop.bab.sidecar.internal", Account: "bab", App: "shop", Kind: provision.SidecarKind, Provisioned: true, HA: true}
	file := func(ref string) map[string]any {
		f := wakeFile(ref)
		f["hosts"] = map[string]any{}
		delete(f, "placement")
		f["served_pools"] = []string{""}
		return f
	}
	for _, tc := range []struct {
		name    string
		value   any
		present bool
		want    bool
	}{
		{"no-inbound", false, true, true}, {"inbound", true, true, false}, {"unknown", nil, false, false}, {"null", nil, true, false}, {"malformed", "false", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			self, peer := file("self"), file("peer")
			self["accepts_inbound"] = false
			if tc.present {
				peer["accepts_inbound"] = tc.value
			}
			m := wakeMap(t, self, peer)
			s := m.dutySnapshot(rt, wakeNow, provision.PlacementNoInbound)
			want := []string{"self"}
			if tc.want {
				want = []string{"peer", "self"}
			}
			if !reflect.DeepEqual(wakeRefs(s), want) {
				t.Fatalf("%v want %v", wakeRefs(s), want)
			}
		})
	}
	for _, field := range []string{"served_pools", "placement", "box_role"} {
		t.Run("local-refusal-"+field, func(t *testing.T) {
			self := file("self")
			self["accepts_inbound"] = false
			if field == "served_pools" {
				delete(self, field)
			} else if field == "box_role" {
				self[field] = "booting"
			} else {
				self[field] = nil
			}
			if !wakeMap(t, self).dutySnapshot(rt, wakeNow, provision.PlacementAny).LocalDenied {
				t.Fatal("unknown or excluded local policy allowed duty")
			}
		})
	}
}

func TestSidecarDutyPoolProjectionRawWinner(t *testing.T) {
	rt := registry.Route{Host: "never.shop.bab.sidecar.internal", Account: "bab", App: "shop", Kind: provision.SidecarKind, Provisioned: true, HA: true, Pool: "hapair"}
	ownScore := sha256.Sum256([]byte(rt.Host + "\x00self"))
	peer := ""
	for n := 0; n < 10000; n++ {
		ref := fmt.Sprintf("shared%d", n)
		score := sha256.Sum256([]byte(rt.Host + "\x00" + ref))
		if bytes.Compare(score[:], ownScore[:]) > 0 {
			peer = ref
			break
		}
	}
	if peer == "" {
		t.Fatal("no raw winner found")
	}
	own, other := wakeFile("self"), wakeFile(peer)
	for _, f := range []map[string]any{own, other} {
		delete(f, "placement")
		f["hosts"] = map[string]any{}
	}
	own["served_pools"] = []string{"hapair"}
	other["served_pools"] = []string{""}
	got := wakeMap(t, own, other).dutySnapshot(rt, wakeNow, provision.PlacementAny)
	if !reflect.DeepEqual(wakeRefs(got), []string{"self"}) {
		t.Fatalf("raw shared winner entered HRW: %+v", got)
	}
}
