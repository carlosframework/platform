package console

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/release"
	"github.com/carlosframework/platform/internal/startwords"
	"github.com/carlosframework/platform/internal/status"
)

func listedRefusal(t *testing.T, fx *consoleFixture, token, host string) *startRefusalView {
	t.Helper()
	code, _, raw := rawReq(t, http.MethodGet, fx.ts.URL+"/api/cli/apps/"+fx.sqid+"/shop/instances", token, "")
	if code != http.StatusOK {
		t.Fatalf("list = %d %s", code, raw)
	}
	var out struct {
		Instances []struct {
			Host         string            `json:"host"`
			StartRefusal *startRefusalView `json:"start_refusal"`
		} `json:"instances"`
	}
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatal(err)
	}
	for _, i := range out.Instances {
		if i.Host == host {
			return i.StartRefusal
		}
	}
	t.Fatalf("%s is not listed: %s", host, raw)
	return nil
}

// A refused start shows on the instance it is about, and only while every
// word of it still is: same box, tie, instance, account and app, in a report
// that is about now.
func TestListShowsARefusedStart(t *testing.T) {
	fx, token, _, tied, untied := savedWorld(t, "code-sr-list")
	ctx := context.Background()
	if err := release.Ship(ctx, fx.rel, fx.sqid, release.Manifest{Schema: 1, Kind: "binary", App: "shop", Version: "v12",
		Artifacts: map[string]release.Artifact{"linux-amd64": {File: "app"}}}, map[string][]byte{"linux-amd64": []byte("app")}); err != nil {
		t.Fatal(err)
	}
	if err := release.Promote(ctx, fx.rel, fx.priv, fx.sqid, "shop", "edge", "v12"); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	since := now.Add(-time.Hour).UTC().Truncate(time.Second)
	for _, tc := range []struct {
		name string
		box  string
		mut  func(*status.Box, *status.StartRefusal)
		want string
	}{
		{name: "refused", want: startwords.NoSavedCopy},
		{name: "another box's word", box: "pi-2"},
		{name: "an earlier tie", mut: func(_ *status.Box, r *status.StartRefusal) { r.Assignment = "2020-01-01T00:00:00Z" }},
		{name: "an earlier instance of the name", mut: func(_ *status.Box, r *status.StartRefusal) { r.CreatedAt = r.CreatedAt.Add(-time.Hour) }},
		{name: "another account", mut: func(_ *status.Box, r *status.StartRefusal) { r.Account = "cdef" }},
		{name: "another app", mut: func(_ *status.Box, r *status.StartRefusal) { r.App = "blog" }},
		{name: "a stale report", mut: func(b *status.Box, _ *status.StartRefusal) { b.GeneratedAt = now.Add(-30 * time.Minute) }},
		{name: "a report from the future", mut: func(b *status.Box, _ *status.StartRefusal) { b.GeneratedAt = now.Add(time.Hour) }},
		{name: "more than the box lists", want: startwords.NotListed, mut: func(b *status.Box, r *status.StartRefusal) {
			r.Host, b.Metrics.StartRefusalsTotal = "other.example.com", 2
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			box := tc.box
			if box == "" {
				box = "pi-1"
			}
			for _, b := range []string{"pi-1", "pi-2"} {
				storeBeat(t, fx, b, "store", nil, nil)
			}
			storeBeat(t, fx, box, "store", nil, func(b *status.Box) {
				r := status.StartRefusal{Host: tied.Host, Account: fx.sqid, App: "shop", CreatedAt: tied.CreatedAt,
					Assignment: tied.FleetBoxAt, Reason: startwords.NoSavedCopy, Since: since, Last: now}
				b.Metrics.StartRefusalsTotal = 1
				if tc.mut != nil {
					tc.mut(b, &r)
				}
				b.Metrics.StartRefusals = []status.StartRefusal{r}
			})
			v := listedRefusal(t, fx, token, tied.Host)
			if tc.want == "" {
				if v != nil {
					t.Fatalf("refusal = %+v, want none", v)
				}
				return
			}
			if v == nil || v.Reason != tc.want {
				t.Fatalf("refusal = %+v, want %s", v, tc.want)
			}
			if u := listedRefusal(t, fx, token, untied.Host); u != nil {
				t.Fatalf("the untied instance shows %+v", u)
			}
			f := v.Facts
			if f.App != "shop" || f.Host != tied.Host || f.Channel != "edge" || f.Version != "v12" || f.Stateless || f.Held || f.Pin != "" ||
				len(f.Path) != 1 || len(f.Untied) != 1 || f.Untied[0] != untied.Host {
				t.Fatalf("facts = %+v", f)
			}
			if tc.want == startwords.NoSavedCopy && !v.Since.Equal(since) {
				t.Fatalf("since = %s, want %s", v.Since, since)
			}
		})
	}
}

// The instance page says why and what to do, and nothing at all for an
// instance that is not refused.
func TestInstancePageShowsARefusedStart(t *testing.T) {
	fx, _, _, tied, untied := savedWorld(t, "code-sr-page")
	storeBeat(t, fx, "pi-1", "store", nil, func(b *status.Box) {
		b.Metrics.StartRefusals = []status.StartRefusal{{Host: tied.Host, Account: fx.sqid, App: "shop", CreatedAt: tied.CreatedAt,
			Assignment: tied.FleetBoxAt, Reason: startwords.SetAside, Since: time.Now(), Last: time.Now()}}
		b.Metrics.StartRefusalsTotal = 1
	})
	for _, r := range []*provision.Record{tied, untied} {
		a := fx.srv.startAdvice(context.Background(), &Account{Sqid: fx.sqid}, "shop", r.Host, r.Host)
		if (a != nil) != (r == tied) {
			t.Fatalf("advice for %s = %+v", r.Host, a)
		}
	}
	hubRow(t, fx, openTestReg(t, fx), tied.Host, "pi-1")
	c := newBrowser(t)
	signUp(t, fx, c, "code-sr-page-browser")
	st, _, body := get(t, c, fx.u("/apps/shop/instances/"+tied.Host))
	if st != http.StatusOK || !strings.Contains(body, "This instance won&#39;t start") && !strings.Contains(body, "This instance won't start") ||
		!strings.Contains(body, "set aside on its box") || !strings.Contains(body, "contact support") {
		t.Fatalf("page = %d\n%s", st, body)
	}
}
