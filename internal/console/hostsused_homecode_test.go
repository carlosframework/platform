package console

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/carlosframework/platform/internal/provision"
)

// TestHomeCodeCreatesOnceActive (#441): on a deployment that names its home
// (CONSOLE_HOME_REGION=ie), the home's boxes publish placement "" and
// activation examines region "" and region uk. A create that names the
// home by its code is a create at the home: through the real doors, lifetimes
// off and on, a sidecar and an instance with -region ie are admitted and
// stored with region "", which is the region the home's boxes serve. Neither
// app has an allow-list, as on dev. With one, the sidecar door reads it as the
// instance door does: the normalized code is checked, so a list that leaves
// out "" refuses the home, named by its name.
func TestHomeCodeCreatesOnceActive(t *testing.T) {
	lifetimesFor(t, func(t *testing.T, on func(*testing.T, markCase)) {
		fx := leftoverFixture(t, "code-home-code")
		im := titoManifest()
		im.Pool, im.Regions = "", nil
		enableInstances(t, fx.consoleFixture, "titogo", im)
		sm := titoSidecarManifest()
		sm.Pool, sm.Regions = "", nil
		enableSidecars(t, fx.consoleFixture, "titogo", sm)
		fx.srv.cfg.HomeRegion = "ie"
		fx.srv.cfg.Region = "" // the console's box is a home box
		putHostsEdges(t, fx.rel, "b1", "", "data-test")
		putHostsEdges(t, fx.rel, "b2", "uk", "data-uk")
		ctx := context.Background()
		a := HostsActivation{DB: fx.st, Releases: fx.rel, Registry: fx.srv.cfg.Registry, Floor: testFloor}
		roster, err := a.Roster(ctx)
		if err != nil {
			t.Fatal(err)
		}
		listings := []provision.TargetListing{
			{Target: "b1", Kind: "box", OK: true},
			{Target: "b2", Kind: "box", OK: true},
			{Target: "data-test", Kind: "bucket", Prefix: "instances", OK: true},
			{Target: "data-uk", Kind: "bucket", Prefix: "instances", OK: true},
		}
		if _, err := a.Activate(ctx, roster, listings, nil); err != nil {
			t.Fatalf("activate: %v", err)
		}
		fx.srv.hosts.reset()
		fx.srv.LoadHostsMode(ctx)
		st, _, err := provision.ReadHostsState(ctx, fx.rel)
		if err != nil || st.Mode != provision.HostsModeActive || !slices.Equal(st.Examined, []string{"region:", "region:uk"}) {
			t.Fatalf("state = %+v %v, want active with the home and uk examined", st, err)
		}
		on(t, markCase{fx: fx.consoleFixture})

		for _, c := range []struct{ door, body string }{
			{"sidecar", `{"name":"bot","region":"ie"}`},
			{"sidecar", `{"name":"bot2"}`},
			{"instance", `{"host":"acme.go.tito.io","region":"ie"}`},
			{"instance", `{"host":"plain.go.tito.io"}`},
		} {
			u := instancesURL(fx.consoleFixture, "bab", "titogo")
			if c.door == "sidecar" {
				u = sidecarsURL(fx.consoleFixture, "bab", "titogo")
			}
			if code, _, out := rawReq(t, http.MethodPost, u, fx.token, c.body); code != http.StatusCreated {
				t.Fatalf("%s create %s = %d %s, want 201", c.door, c.body, code, out)
			}
		}
		for _, name := range []string{"bot", "bot2"} {
			sc, err := provision.GetSidecarRecord(ctx, fx.rel, "bab", "titogo", name)
			if err != nil || sc.Region != "" {
				t.Fatalf("sidecar %s = %+v %v, want region \"\"", name, sc, err)
			}
		}
		for _, host := range []string{"acme.go.tito.io", "plain.go.tito.io"} {
			rec, err := provision.GetRecord(ctx, fx.rel, "bab", "titogo", host)
			if err != nil || rec.Region != "" {
				t.Fatalf("instance %s = %+v %v, want region \"\"", host, rec, err)
			}
		}

		sm.Regions = []string{"uk"}
		enableSidecars(t, fx.consoleFixture, "titogo", sm)
		code, _, out := rawReq(t, http.MethodPost, sidecarsURL(fx.consoleFixture, "bab", "titogo"), fx.token, `{"name":"bot3","region":"ie"}`)
		if want := "region ie is not one this app's sidecars run in — allowed: uk"; code != http.StatusBadRequest || ltErr(out) != want {
			t.Fatalf("sidecar create at the home off the allow-list = %d %s, want 400 %q", code, out, want)
		}
	})
}
