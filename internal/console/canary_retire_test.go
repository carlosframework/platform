package console

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
)

// The CLI retire door (#1634): `carlos canary retire` for a member, and
// the repair listing's mark on an app the console has no row for.

func retireURL(tb *twoBoxes, app string) string {
	return tb.fx.ts.URL + "/api/cli/apps/" + tb.sqid + "/" + app + "/canary/retire"
}

func pointerExists(t *testing.T, tb *twoBoxes, app, channel string) bool {
	t.Helper()
	_, _, err := tb.fx.rel.Get(context.Background(), release.ChannelKey(tb.sqid, app, channel))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return err == nil
}

// settledApp leaves shop with one instance on stable on box B, reported and
// older than the settle window, so a retire's guard can say "nobody".
func settledApp(t *testing.T, tb *twoBoxes) {
	t.Helper()
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "stable")
	tb.reconcile(t, "v3")
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	ageRecords(t, tb)
	tb.fx.srv.boxReports.expire()
}

// The member door: refused while a host follows the canary, refused while
// the app has not settled, then it deletes the pointer and only the
// pointer, writes the activity row, and a second retire is a 404.
func TestAPIRetireCanary(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v5", "canary/next")
	tb.create(t, tb.token, tb.sqid, "shop", remoteHost, "uk", "canary/rc")
	tb.reconcile(t, "v4")

	status, _, out := rawReq(t, http.MethodPost, retireURL(tb, "shop"), tb.token, `{"name":"rc"}`)
	if status != http.StatusConflict || !strings.Contains(out, "still has a host ("+remoteHost+") following it") {
		t.Fatalf("retire with a remote follower = %d %s", status, out)
	}
	if !pointerExists(t, tb, "shop", "canary/rc") {
		t.Fatal("a followed canary was retired")
	}

	// Moved off the canary just now: no record names it, but the app has
	// not been still for the window.
	if status, _, out := rawReq(t, http.MethodPost, instancesURL(tb.fx, tb.sqid, "shop")+"/"+remoteHost+"/channel", tb.token,
		`{"channel":"canary/next"}`); status != http.StatusOK {
		t.Fatalf("channel move = %d %s", status, out)
	}
	if err := tb.regB.SetVersions(remoteHost, "v5", "v4"); err != nil {
		t.Fatal(err)
	}
	report(t, tb.fx.rel, tb.regB, "box-b", "uk", time.Now(), nil, 4096)
	tb.fx.srv.boxReports.expire()
	status, _, out = rawReq(t, http.MethodPost, retireURL(tb, "shop"), tb.token, `{"name":"rc"}`)
	if status != http.StatusConflict || !strings.Contains(out, "Nothing was deleted") || !pointerExists(t, tb, "shop", "canary/rc") {
		t.Fatalf("retire right after a channel change = %d %s", status, out)
	}

	ageRecords(t, tb)
	status, _, out = rawReq(t, http.MethodPost, retireURL(tb, "shop"), tb.token, `{"name":"rc"}`)
	if status != http.StatusOK || !strings.Contains(out, `"channel":"canary/rc"`) {
		t.Fatalf("retire once the app was still = %d %s", status, out)
	}
	if pointerExists(t, tb, "shop", "canary/rc") {
		t.Fatal("the canary pointer is still there")
	}
	if _, err := release.GetManifest(context.Background(), tb.fx.rel, tb.sqid, "shop", "v4"); err != nil {
		t.Fatalf("retire touched a shipped release: %v", err)
	}
	ev, err := tb.fx.st.Events(5151, "shop", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ev) == 0 || ev[0].Action != "canary-retire" {
		t.Fatalf("no canary-retire activity row: %+v", ev)
	}

	status, _, out = rawReq(t, http.MethodPost, retireURL(tb, "shop"), tb.token, `{"name":"rc"}`)
	if status != http.StatusNotFound || !strings.Contains(out, "shop has no canary named rc") {
		t.Fatalf("retire of a canary that is gone = %d %s", status, out)
	}
	for _, bad := range []string{``, `a/b`, `..`, `has space`} {
		body, _ := json.Marshal(map[string]string{"name": bad})
		if status, _, out := rawReq(t, http.MethodPost, retireURL(tb, "shop"), tb.token, string(body)); status != http.StatusBadRequest {
			t.Fatalf("retire of name %q = %d %s, want 400", bad, status, out)
		}
	}
}

// A record that will not read could be a follower: the member door fails
// closed with a 500, and the pointer stays.
func TestAPIRetireCanaryFailsClosed(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	settledApp(t, tb)
	if _, err := tb.fx.rel.Put(context.Background(), provision.RecordKey(tb.sqid, "shop", "broken.shop.example.com"), []byte("{not json"), ""); err != nil {
		t.Fatal(err)
	}
	status, _, out := rawReq(t, http.MethodPost, retireURL(tb, "shop"), tb.token, `{"name":"rc"}`)
	if status != http.StatusInternalServerError || !strings.Contains(out, "nothing was deleted") {
		t.Fatalf("retire with an unreadable record = %d %s", status, out)
	}
	if !pointerExists(t, tb, "shop", "canary/rc") {
		t.Fatal("the pointer went although the check could not be made")
	}
}

// The repair listing marks a line of an app the console has no row for
// (no_app) under an account it has; an app with a row is not marked, and
// neither is an account only the bucket holds, which the console can tell
// nothing about.
func TestSystemDigestsDoorMarksAppsWithNoRow(t *testing.T) {
	fx := newDigestsFixture(t)
	ctx := context.Background()
	unbound := func(acct, app, channel string) {
		t.Helper()
		legacy := release.ChannelPointer{Schema: 1, App: app, Channel: channel, Version: "v1", PromotedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
		payload, _ := json.MarshalIndent(legacy, "", "  ")
		b64 := base64.StdEncoding.EncodeToString(payload)
		wire, _ := json.Marshal(map[string]string{"payload": b64, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(fx.priv, []byte(b64)))})
		key := release.ChannelKey(acct, app, channel)
		_, etag, _ := fx.store.Get(ctx, key)
		if _, err := fx.store.Put(ctx, key, wire, etag); err != nil {
			t.Fatal(err)
		}
	}
	unbound(release.OpsAccount, "km", "canary/x")
	unbound(release.OpsAccount, "direct", "canary/y")
	unbound("zqx", "shop", "canary/z")
	st, out := getRaw(t, fx.ts.URL+"/api/cli/system/pointer-digests", fx.operator)
	if st != http.StatusOK {
		t.Fatalf("report: %d %s", st, out)
	}
	var rep struct {
		Repairs []struct {
			Account, App, Channel string
			NoApp                 bool `json:"no_app"`
		} `json:"repairs"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("report body %s: %v", out, err)
	}
	got := map[string]bool{}
	for _, r := range rep.Repairs {
		got[r.Account+"/"+r.App+"/"+r.Channel] = r.NoApp
	}
	want := map[string]bool{
		release.OpsAccount + "/km/canary/x":     false,
		release.OpsAccount + "/direct/canary/y": true,
		"zqx/shop/canary/z":                     false,
	}
	for k, v := range want {
		if noApp, ok := got[k]; !ok || noApp != v {
			t.Fatalf("%s: listed %v, no_app %v; want no_app %v\n%s", k, ok, noApp, v, out)
		}
	}
}

// The member door is a person's act: a service credential of the account
// never reaches it, and the pointer stays.
func TestAPIRetireCanaryRefusesServiceCredentials(t *testing.T) {
	fx := newDigestsFixture(t)
	st, out := postRaw(t, fx.ts.URL+"/api/cli/apps/bab/km/canary/retire", map[string]string{"name": "x"}, fx.serviceToken)
	if st != http.StatusNotFound && st != http.StatusForbidden {
		t.Fatalf("a service credential reached canary retire: %d %s", st, out)
	}
	if _, _, err := fx.store.Get(context.Background(), release.ChannelKey(release.OpsAccount, "km", "canary/x")); err != nil {
		t.Fatalf("canary/x after a refused retire: %v", err)
	}
}

// promoteAfterRecheck runs promote just after the retire's second read of
// key, the ETag recheck under the lock: the pointer changes between that
// read and the conditional delete, the last window there is.
type promoteAfterRecheck struct {
	*deletableStore
	key     string
	reads   int
	promote func()
}

func (s *promoteAfterRecheck) Get(ctx context.Context, key string) ([]byte, string, error) {
	body, etag, err := s.deletableStore.Get(ctx, key)
	if key == s.key {
		if s.reads++; s.reads == 2 {
			s.promote()
		}
	}
	return body, etag, err
}

// A promotion of the canary after the delete's own recheck makes the
// conditional delete refuse: the CLI door answers 409, and the newer
// pointer stands.
func TestAPIRetireCanaryDeletesOnlyTheRevisionItChecked(t *testing.T) {
	tb := newTwoBoxes(t)
	shipAndPromote(t, tb.fx, tb.sqid, "shop", "v4", "canary/rc")
	settledApp(t, tb)
	ds := tb.fx.rel.(*deletableStore)
	tb.fx.srv.cfg.Releases = &promoteAfterRecheck{deletableStore: ds, key: release.ChannelKey(tb.sqid, "shop", "canary/rc"),
		promote: func() { shipAndPromote(t, tb.fx, tb.sqid, "shop", "v5", "canary/rc") }}
	status, _, out := rawReq(t, http.MethodPost, retireURL(tb, "shop"), tb.token, `{"name":"rc"}`)
	if status != http.StatusConflict || !strings.Contains(out, "Nothing was deleted") {
		t.Fatalf("retire with a promotion after the recheck = %d %s", status, out)
	}
	p, err := release.Channel(context.Background(), ds, tb.fx.pub, tb.sqid, "shop", "canary/rc")
	if err != nil || p == nil || p.Version != "v5" {
		t.Fatalf("the newer pointer did not stand: %+v %v", p, err)
	}
}
