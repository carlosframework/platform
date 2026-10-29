package edge

import (
	"context"
	"slices"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/release"
)

// TestRegionalWildcardCertSurvivesAnUnreadableClaim (#447, T4+T5 R1 P2-1):
// betty, the uk box, serves the regional catch-all from its bound target,
// and the claim's wildcard parent comes from her own wildcard_domains row;
// annie's edges file carries no parent for it (annie has no bound target).
// The claim then becomes unreadable. Through the real derivation, the real
// wildcard manager built from the environment and a refreshed home map, the
// parent stays while the kept row still serves here, so the loaded wildcard
// certificate keeps answering names under the claim; once the target stops
// qualifying, the row denies and the parent goes with it.
func TestRegionalWildcardCertSurvivesAnUnreadableClaim(t *testing.T) {
	reg := openReg(t)
	if err := reg.Upsert(rgInstance(rgTuk, "/run/carlos/"+rgTuk+".sock", rgApp, "uk")); err != nil {
		t.Fatal(err)
	}
	store := release.NewDirStore(t.TempDir())
	rgWriteClaim(t, store, rgClaim())
	unreadable := rgUnreadableStore{store, domains.ClaimKey(rgApex)}
	putJSON(t, store, "control/edges/annie.json",
		`{"v":1,"box":"annie","eip":"127.0.0.1","hosts":{"site.example.net":{"role":"home","platform":true,"account":"abc","app":"site"}}}`)

	if rep := rgPass(t, store, reg, "uk"); !rep.Complete {
		t.Fatal("setup pass incomplete")
	}
	e, err := New(reg, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(e.probers.Stop)
	e.staticStore = store
	WithBoxLabel("betty")(e)
	homes := e.newHomeMap()
	refreshHomeMap(t, homes)
	e.homes.Store(homes)

	t.Setenv("CARLOS_WILDCARD_DOMAINS", "")
	t.Setenv("PLATFORM_APPS_DOMAIN", "apps.test")
	t.Setenv("CARLOS_DNS_PROVIDER", "route53")
	t.Setenv("CARLOS_ACME_DELEGATION_ZONE", "acme.apps.test")
	cache := autocert.DirCache(t.TempDir())
	cert, key := selfSignedWildcard(t, rgApex, time.Now().Add(60*24*time.Hour))
	pem, err := encodeWildcardPEM(cert, key)
	if err != nil {
		t.Fatal(err)
	}
	if err := cache.Put(context.Background(), wildcardPEMKey(rgApex), pem); err != nil {
		t.Fatal(err)
	}
	w := newWildcardFromEnv(e, cache)
	if w == nil {
		t.Fatal("want a manager")
	}
	w.refresh()
	if !w.loadCached(context.Background(), rgApex) {
		t.Fatal("the cached wildcard did not load")
	}

	// refreshed is the production refresh order after a pass: the edge
	// reloads its map, the home map re-reads every box's edges file, and the
	// manager recomputes its parents from both.
	refreshed := func(stage string, wantParent bool) {
		t.Helper()
		if err := e.Reload(); err != nil {
			t.Fatal(err)
		}
		refreshHomeMap(t, homes)
		w.refresh()
		if got := slices.Contains(w.currentParents(), rgApex); got != wantParent {
			t.Errorf("%s: %s in the parent set = %v, want %v (parents %v)", stage, rgApex, got, wantParent, w.currentParents())
		}
		if got := w.certFor(rgUnder) != nil; got != wantParent {
			t.Errorf("%s: certFor(%s) presented the wildcard = %v, want %v", stage, rgUnder, got, wantParent)
		}
		mode := regionalDeny
		if wantParent {
			mode = regionalServe
		}
		if got := e.current()[rgStar].regional; got != mode {
			t.Errorf("%s: the star entry is %v, want %v", stage, got, mode)
		}
	}
	refreshed("readable", true)

	for i := 0; i < 2; i++ {
		if rep := rgPass(t, unreadable, reg, "uk"); rep.Complete {
			t.Error("a pass that could not read the claim reported complete")
		}
		refreshed("unreadable", true)
	}

	if err := reg.SetStatus(rgTuk, "starting"); err != nil {
		t.Fatal(err)
	}
	rgPass(t, unreadable, reg, "uk")
	refreshed("unreadable, target not ready", false)
}
