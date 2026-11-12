package console

// Account subdomains, final review fix (Astra P2-5): the instance list's q
// matches the host each row shows. Neutral names: bab (the ops account),
// the name harbour, the apps domain oncarlos.com.

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

// TestInstanceListQueryMatchesPublicHost: the instance list's q finds an
// instance by the name host it shows (public_host) as well as by its own.
func TestInstanceListQueryMatchesPublicHost(t *testing.T) {
	fx, member, _ := nsShopFixture(t, "code-canon-q")
	enableInstances(t, fx, "shop", nsShopManifest("shop.bab."+nsApps))
	nsHold(t, fx, "harbour", fx.sqid)
	host := "c1.shop.bab." + nsApps
	if code, _, out := rawReq(t, http.MethodPost, instancesURL(fx, "bab", "shop"), member, `{"host":"`+host+`","region":"ie"}`); code != http.StatusCreated {
		t.Fatalf("create = %d %s", code, out)
	}
	for q, want := range map[string]int{"c1.shop.harbour": 1, "c1.shop.bab": 1, "harbour." + nsApps: 1, "c9.shop": 0} {
		code, _, out := rawReq(t, http.MethodGet, instancesURL(fx, "bab", "shop")+"?q="+url.QueryEscape(q), member, "")
		var list struct {
			Instances []struct {
				Host string `json:"host"`
			} `json:"instances"`
		}
		if err := json.Unmarshal([]byte(out), &list); code != http.StatusOK || err != nil {
			t.Fatalf("list q=%s = %d %s", q, code, out)
		}
		if len(list.Instances) != want {
			t.Errorf("list q=%s = %d instance(s), want %d: %s", q, len(list.Instances), want, out)
		}
	}
}
