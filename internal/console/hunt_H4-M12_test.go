package console

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/gate"
	"github.com/carlosframework/platform/internal/provision"
)

func TestHunt_H4_M12_MemberCannotClearPasswordGate(t *testing.T) {
	fx, member := huntInstanceFixture(t, "hunt-m12")
	hash, err := gate.Hash("hunt password gate")
	if err != nil {
		t.Fatal(err)
	}
	rec := provision.Record{Schema: 1, Host: "hunt.go.tito.io", Slug: "hunt", App: "titogo", Account: fx.sqid, Region: "ie", Channel: "stable", CreatedAt: time.Now().UTC(), Gate: hash}
	if err := provision.CreateRecord(context.Background(), fx.rel, rec); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(OpsAccountID, "sibling", "paul@keymail.dev", time.Now()); err != nil {
		t.Fatal(err)
	}
	sibling := mintInstanceToken(t, fx, member, "sibling")
	if code, _, _ := rawReq(t, http.MethodPatch, instancesURL(fx, "bab", "titogo")+"/"+rec.Host, sibling, `{"gate":""}`); code != http.StatusNotFound {
		t.Fatalf("sibling token control: %d", code)
	}
	fx.setUser("stranger@keymail.dev")
	stranger := newBrowser(t)
	signUp(t, fx, stranger, "hunt-m12-stranger")
	if code, _, _ := postForm(t, stranger, fx.u("/apps/titogo/gate"), url.Values{"csrf": {sessionToken(t, fx, stranger)}, "host": {rec.Host}, "action": {"clear"}}); code != http.StatusNotFound {
		t.Fatalf("foreign member control: %d", code)
	}
	untouched, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "titogo", rec.Host)
	if err != nil || untouched.Gate != hash {
		t.Fatal("negative control changed gate")
	}
	fx.setUser("alice@keymail.dev")
	browser := newBrowser(t)
	signUp(t, fx, browser, "hunt-m12-browser")
	code, _, _ := postForm(t, browser, fx.u("/apps/titogo/gate"), url.Values{"csrf": {sessionToken(t, fx, browser)}, "host": {rec.Host}, "action": {"clear"}})
	got, err := provision.GetRecord(context.Background(), fx.rel, fx.sqid, "titogo", rec.Host)
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusForbidden && code != http.StatusNotFound || got.Gate != hash {
		t.Errorf("member cleared password gate without step-up: status=%d gate_empty=%v; want refusal and unchanged gate", code, got.Gate == "")
	}
}
