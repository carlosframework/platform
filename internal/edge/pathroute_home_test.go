package edge

import (
	"fmt"
	"testing"

	"github.com/carlosframework/platform/internal/edgesfile"
)

// putPathFile lands one box's file holding the given host entries (raw JSON
// bodies keyed by host).
func putPathFile(t *testing.T, m *homeMap, box, eip string, hosts map[string]string) {
	t.Helper()
	body := ""
	for h, e := range hosts {
		if body != "" {
			body += ","
		}
		body += fmt.Sprintf("%q:%s", h, e)
	}
	putJSON(t, m.s, "control/edges/"+box+".json", fmt.Sprintf(`{"v":1,"box":%q,"eip":%q,"hosts":{%s}}`, box, eip, body))
}

const pathRouteEntry = `{"role":"home","route_account":"bae","route_app":"shop","path_front":true,"path_target":true}`

// A "*." row answers no concrete name and is not itself an exact route: the
// exact lookup never falls back to a catch-all, whatever it publishes.
func TestExactPathRouteIgnoresWildcard(t *testing.T) {
	m := newHomeMap(meshTestStore(t), "annie")
	putPathFile(t, m, "betty", "2.2.2.2", map[string]string{"*.example.com": pathRouteEntry})
	refreshHomeMap(t, m)
	if _, _, ok := m.Home("shop.example.com"); !ok {
		t.Fatal("precondition: Home answers the name through the catch-all")
	}
	for _, h := range []string{"shop.example.com", "*.example.com"} {
		if got, ok := m.exactPathRoute(h); ok {
			t.Errorf("exactPathRoute(%q) = %+v, want none", h, got)
		}
	}
}

// The answer is the dial winner's own row, never merged with a loser's: the
// higher stamp wins the name and every field comes from its file.
func TestExactPathRouteReadsWinner(t *testing.T) {
	m := newHomeMap(meshTestStore(t), "annie")
	putPathFile(t, m, "betty", "2.2.2.2", map[string]string{
		"shop.example.com":  `{"role":"home","account":"bae","app":"shop","stamp":5,"route_account":"bae","route_app":"shop","path_front":true}`,
		"alias.example.com": `{"role":"home","alias":true,"target_host":"shop.example.com","route_account":"bae","route_app":"shop","path_front":true,"path_target":true}`,
	})
	putPathFile(t, m, "cindy", "3.3.3.3", map[string]string{
		"shop.example.com": `{"role":"home","account":"baf","app":"other","stamp":9,"incarnation":4,"route_account":"baf","route_app":"other","path_target":true}`,
	})
	refreshHomeMap(t, m)
	got, ok := m.exactPathRoute("shop.example.com")
	if !ok {
		t.Fatal("exactPathRoute = false for a published route row")
	}
	want := pathRouteInfo{Account: "baf", App: "other", Front: false, Target: true, Dial: "3.3.3.3", Box: "cindy",
		Owner: backhaulOwner{name: "shop.example.com", class: edgesfile.NameRoute, account: "baf", app: "other"},
		Stamp: 9, Incarnation: 4}
	if got != want {
		t.Errorf("exactPathRoute = %+v, want %+v", got, want)
	}
	// An alias is never a path route, whatever it carries.
	if got, ok := m.exactPathRoute("alias.example.com"); ok {
		t.Errorf("exactPathRoute(alias) = %+v, want none", got)
	}
	var nilMap *homeMap
	if _, ok := nilMap.exactPathRoute("shop.example.com"); ok {
		t.Error("a nil home map answered")
	}
	if _, ok := newHomeMap(m.s, "").exactPathRoute("shop.example.com"); ok {
		t.Error("a home map with no self label answered")
	}
}

// A missing mark reads false, and a row without route_account (an older
// publisher) is not a path route at all.
func TestExactPathRouteAbsentFieldsAreFalse(t *testing.T) {
	m := newHomeMap(meshTestStore(t), "annie")
	putPathFile(t, m, "betty", "2.2.2.2", map[string]string{
		"bare.example.com":  `{"role":"home","route_account":"bae","route_app":"shop"}`,
		"older.example.com": `{"role":"home","account":"bae","app":"shop","path_front":true,"path_target":true}`,
	})
	refreshHomeMap(t, m)
	got, ok := m.exactPathRoute("bare.example.com")
	if !ok {
		t.Fatal("exactPathRoute = false for a row with a route owner")
	}
	if got.Front || got.Target || got.Account != "bae" || got.App != "shop" {
		t.Errorf("exactPathRoute = %+v, want bae/shop with both marks false", got)
	}
	if got, ok := m.exactPathRoute("older.example.com"); ok {
		t.Errorf("exactPathRoute(no route_account) = %+v, want none", got)
	}
	if _, ok := m.exactPathRoute("missing.example.com"); ok {
		t.Error("exactPathRoute answered an unpublished name")
	}
}
