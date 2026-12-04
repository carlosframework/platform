package console

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/status"
)

// The box-report evidence about apps with no console row (#1634): the fold
// keeps every listed box's last word, fresh or stopped, and running picks
// the reports that name the app and the ones that cannot say.
func TestAppFactsRunningKeepsEveryBoxsLastWord(t *testing.T) {
	now := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	said := func(rcs ...status.RouteChannel) *status.BoxMetrics {
		return &status.BoxMetrics{RouteChannelsReported: true, RouteChannels: rcs}
	}
	boxes := []status.Box{
		{Label: "fresh-runs", GeneratedAt: now.Add(-time.Minute), Metrics: said(status.RouteChannel{Account: "bab", App: "old", Channel: "canary/rc"})},
		{Label: "stopped-runs", GeneratedAt: now.Add(-3 * time.Hour), Metrics: said(status.RouteChannel{Account: "bab", App: "old", Channel: "stable"})},
		{Label: "fresh-other", GeneratedAt: now.Add(-time.Minute), Metrics: said(status.RouteChannel{Account: "bab", App: "shop", Channel: "canary/rc"})},
		{Label: "other-account", GeneratedAt: now.Add(-time.Minute), Metrics: said(status.RouteChannel{Account: "bdq", App: "old", Channel: "canary/rc"})},
		{Label: "old-binary", GeneratedAt: now.Add(-time.Minute), Metrics: &status.BoxMetrics{Release: "v0.44.2"}},
		{Label: "no-metrics", GeneratedAt: now.Add(-2 * time.Hour)},
	}
	f := appFacts{acct: "bab", app: "old", reports: foldFleetReports(boxes, true, now)}
	r := f.running()
	if !r.complete || r.boxes != len(boxes) {
		t.Fatalf("complete %v, boxes %d", r.complete, r.boxes)
	}
	var running, silent []string
	for _, br := range r.running {
		running = append(running, fmt.Sprintf("%s %s stale=%v", br.box, br.rc.Channel, br.stale))
	}
	for _, b := range r.silent {
		silent = append(silent, fmt.Sprintf("%s stale=%v", b.box, b.stale))
	}
	if got, want := fmt.Sprint(running), "[fresh-runs canary/rc stale=false stopped-runs stable stale=true]"; got != want {
		t.Fatalf("running = %s, want %s", got, want)
	}
	if got, want := fmt.Sprint(silent), "[no-metrics stale=true old-binary stale=false]"; got != want {
		t.Fatalf("silent = %s, want %s", got, want)
	}
}

// The digests report carries the evidence for an app the repair listing
// marks "no app on this console", and none for an app the console has.
func TestSystemDigestsDoorCarriesNoAppEvidence(t *testing.T) {
	fx := newDigestsFixture(t)
	ctx := context.Background()
	unbound := func(app, channel string) {
		t.Helper()
		legacy := release.ChannelPointer{Schema: 1, App: app, Channel: channel, Version: "v1", PromotedAt: time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)}
		payload, _ := json.MarshalIndent(legacy, "", "  ")
		b64 := base64.StdEncoding.EncodeToString(payload)
		wire, _ := json.Marshal(map[string]string{"payload": b64, "sig": base64.StdEncoding.EncodeToString(ed25519.Sign(fx.priv, []byte(b64)))})
		key := release.ChannelKey(release.OpsAccount, app, channel)
		_, etag, _ := fx.store.Get(ctx, key)
		if _, err := fx.store.Put(ctx, key, wire, etag); err != nil {
			t.Fatal(err)
		}
	}
	unbound("km", "canary/x")
	unbound("direct", "canary/y")
	now := time.Now().UTC()
	for _, b := range []status.Box{
		{Label: "runs-it", GeneratedAt: now, Metrics: &status.BoxMetrics{RouteChannelsReported: true,
			RouteChannels: []status.RouteChannel{{Account: release.OpsAccount, App: "direct", Channel: "canary/y"}}}},
		{Label: "cannot-say", GeneratedAt: now, Metrics: &status.BoxMetrics{Release: "v0.44.2"}},
	} {
		if err := status.WriteBox(ctx, fx.store, b); err != nil {
			t.Fatal(err)
		}
	}
	st, out := getRaw(t, fx.ts.URL+"/api/cli/system/pointer-digests", fx.operator)
	if st != http.StatusOK {
		t.Fatalf("report: %d %s", st, out)
	}
	var rep struct {
		NoApp []struct {
			Account, App string
			Complete     bool
			Boxes        int
			Running      []struct{ Box, Channel, At string }
			Silent       []struct{ Box, At string }
		} `json:"no_app"`
	}
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("report body %s: %v", out, err)
	}
	if len(rep.NoApp) != 1 {
		t.Fatalf("no_app = %+v, want one entry, for direct only\n%s", rep.NoApp, out)
	}
	e := rep.NoApp[0]
	if e.Account != release.OpsAccount || e.App != "direct" || !e.Complete || e.Boxes != 2 {
		t.Fatalf("no_app entry = %+v", e)
	}
	if len(e.Running) != 1 || e.Running[0].Box != "runs-it" || e.Running[0].Channel != "canary/y" || e.Running[0].At == "" {
		t.Fatalf("running = %+v", e.Running)
	}
	if len(e.Silent) != 1 || e.Silent[0].Box != "cannot-say" {
		t.Fatalf("silent = %+v", e.Silent)
	}
}
