package metrics

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/carlosframework/platform/internal/registry"
)

const ownHost = "eu.shop.example.com"

func execUnit(host string) string { return "carlos-exec@" + host }

// TestVouchedJoinsLiveEntryToRow: a host is vouched only while the
// activator's live entry and the registry row name the same tenant.
func TestVouchedJoinsLiveEntryToRow(t *testing.T) {
	shop := Owner{Account: "bdn", App: "shop"}
	rows := []registry.Route{
		{Host: ownHost, Account: "bdn", App: "shop"},
		{Host: "b.example.com", Account: "bdn", App: "shop"},
		{Host: "c.example.com", Account: "", App: "shop"},
		{Host: "d.example.com", Account: "bdn", App: "shop"},
		{Host: "e.example.com", Account: "bdn", App: "shop"},
	}
	live := map[string]Live{
		ownHost:         {Account: "bdn", App: "shop", Entry: 7},
		"b.example.com": {Account: "rival", App: "shop", Entry: 8}, // predecessor still stopping
		"c.example.com": {Account: "", App: "shop", Entry: 9},      // unstamped row
		"d.example.com": {Account: "bdn", App: "shop", Entry: 10},  // a leftover cgroup
		"x.example.com": {Account: "bdn", App: "shop", Entry: 11},  // no row
	}
	leftover := func(host string) bool { return host == "d.example.com" }
	got := Vouched(rows, live, leftover)
	want := map[string]Vouch{execUnit(ownHost): {Owner: shop, Entry: 7}}
	if len(got) != len(want) || got[execUnit(ownHost)] != want[execUnit(ownHost)] {
		t.Fatalf("Vouched = %+v, want %+v", got, want)
	}
	for unit := range got {
		if !strings.HasPrefix(unit, "carlos-exec@") {
			t.Fatalf("vouched a non-exec unit %q", unit)
		}
	}
	if Vouched(rows, nil, nil) != nil && len(Vouched(rows, nil, nil)) != 0 {
		t.Fatal("no live entries vouched something")
	}
}

// TestTagUnitsNeedsBothReads: a unit is tagged only when the reads before
// and after the cgroup read agree on the tenant and the entry.
func TestTagUnitsNeedsBothReads(t *testing.T) {
	shop := Owner{Account: "bdn", App: "shop"}
	rival := Owner{Account: "rival", App: "shop"}
	f := 0.5
	units := func() map[string]UnitSample {
		return map[string]UnitSample{execUnit(ownHost): {CPUFrac: &f}, "carlos-edge.service": {CPUFrac: &f}}
	}
	cases := []struct {
		name          string
		before, after map[string]Vouch
		want          *Owner
	}{
		{"agree", map[string]Vouch{execUnit(ownHost): {shop, 1}}, map[string]Vouch{execUnit(ownHost): {shop, 1}}, &shop},
		{"new entry during the read", map[string]Vouch{execUnit(ownHost): {shop, 1}}, map[string]Vouch{execUnit(ownHost): {shop, 2}}, nil},
		{"tenant changed during the read", map[string]Vouch{execUnit(ownHost): {rival, 1}}, map[string]Vouch{execUnit(ownHost): {shop, 1}}, nil},
		{"vouched only before", map[string]Vouch{execUnit(ownHost): {shop, 1}}, nil, nil},
		{"vouched only after", nil, map[string]Vouch{execUnit(ownHost): {shop, 1}}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := units()
			TagUnits(u, c.before, c.after)
			got := u[execUnit(ownHost)].Owner
			if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
				t.Fatalf("owner = %+v, want %+v", got, c.want)
			}
			if u["carlos-edge.service"].Owner != nil {
				t.Fatal("tagged a unit nothing vouched for")
			}
		})
	}
}

// TestOwnerWireShape: the tag is additive and omitted when unset, so a
// chunk without it reads as before and an old reader ignores it.
func TestOwnerWireShape(t *testing.T) {
	f := 0.25
	b, _ := json.Marshal(UnitSample{CPUFrac: &f})
	if strings.Contains(string(b), "owner") {
		t.Fatalf("untagged sample carries an owner key: %s", b)
	}
	b, _ = json.Marshal(UnitSample{CPUFrac: &f, Owner: &Owner{Account: "bdn", App: "shop"}})
	if !strings.Contains(string(b), `"owner":{"account":"bdn","app":"shop"}`) {
		t.Fatalf("tagged sample = %s", b)
	}
	var old struct {
		CPUFrac *float64 `json:"cpu"`
	}
	if err := json.Unmarshal(b, &old); err != nil || old.CPUFrac == nil {
		t.Fatalf("an old reader cannot read a tagged sample: %v", err)
	}
}

// TestCarryTagsAcrossTicks: a unit's CPU fraction is a delta from the
// previous tick's counter, so a reading stays tagged only when the
// previous tick read the unit for the same tenant, or did not read it at
// all (no previous counter, no delta). Astra round 1 on the note.
func TestCarryTagsAcrossTicks(t *testing.T) {
	shop := &Owner{Account: "bdn", App: "shop"}
	rival := &Owner{Account: "rival", App: "shop"}
	f := 0.25
	tagged := func(o *Owner) UnitSample { return UnitSample{CPUFrac: &f, Owner: o} }
	cases := []struct {
		name string
		prev map[string]*Owner
		now  *Owner
		want *Owner
	}{
		{"first reading of the unit", map[string]*Owner{}, shop, shop},
		{"same tenant before", map[string]*Owner{"u": {Account: "bdn", App: "shop"}}, shop, shop},
		{"another tenant before", map[string]*Owner{"u": rival}, shop, nil},
		{"untagged before", map[string]*Owner{"u": nil}, shop, nil},
		{"untagged now", map[string]*Owner{"u": shop}, nil, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			units := map[string]UnitSample{"u": tagged(c.now)}
			next := CarryTags(units, c.prev)
			got := units["u"].Owner
			if (got == nil) != (c.want == nil) || (got != nil && *got != *c.want) {
				t.Fatalf("owner = %+v, want %+v", got, c.want)
			}
			if o, ok := next["u"]; !ok || (o == nil) != (c.now == nil) {
				t.Fatalf("next tick's memory = %+v (present %v), want what the box vouched now (%+v)", o, ok, c.now)
			}
		})
	}
}
