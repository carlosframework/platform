package console

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func TestHunt_H4_M4_MemberCannotPlaceProductionApp(t *testing.T) {
	fx, member := huntInstanceFixture(t, "hunt-m4")
	owner := huntCLIToken(t, fx, "paul@keymail.dev", "hunt-m4-owner")
	ctx := context.Background()
	if err := release.SetProduction(ctx, fx.rel, fx.priv, fx.sqid, "titogo", true, "paul@keymail.dev"); err != nil {
		t.Fatal(err)
	}
	reg := openTestReg(t, fx)
	defer reg.Close()
	host := "hunt.go.tito.io"
	if err := reg.Upsert(registry.Route{Host: host, Kind: "instance", App: "titogo", Account: fx.sqid, Region: "ie", Channel: "stable"}); err != nil {
		t.Fatal(err)
	}
	if err := provision.CreateRecord(ctx, fx.rel, provision.Record{Schema: 1, Host: host, Slug: "hunt", App: "titogo", Account: fx.sqid, Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if code, out := postJSON(t, fleetsURL(fx, fx.sqid)+"/new", map[string]string{"name": "hunt", "bucket": "hunt-data"}, owner); code != http.StatusOK {
		t.Fatalf("setup fleet: %d %v", code, out)
	}
	fx.setUser("alice@keymail.dev")
	browser := newBrowser(t)
	signUp(t, fx, browser, "hunt-m4-browser")
	code, _, _ := postForm(t, browser, fx.u("/apps/titogo/place"), url.Values{"csrf": {sessionToken(t, fx, browser)}, "target": {"fleet/hunt"}})
	if code != http.StatusNotFound {
		t.Fatalf("browser member control=%d", code)
	}
	code, out := postJSON(t, placeURL(fx, "titogo"), map[string]string{"target": "fleet/hunt"}, member)
	rt, err := reg.Get(host)
	if err != nil || rt == nil {
		t.Fatalf("read route: %v", err)
	}
	rec, err := provision.GetRecord(ctx, fx.rel, fx.sqid, "titogo", host)
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusForbidden && code != http.StatusNotFound || rt.Region != "ie" || rec.Region != "ie" {
		t.Errorf("member moved production app: status=%d route_region=%q record_region=%q; want refusal and ie; response=%v", code, rt.Region, rec.Region, out)
	}
}
