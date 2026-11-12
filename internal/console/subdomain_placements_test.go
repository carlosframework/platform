package console

// Account subdomains, final review fix (Astra P2-2): the owner's own
// namespace claim does not block its regional placements under the name.
// Neutral names: bab (the ops account), bdq, the name harbour, the apps
// domain oncarlos.com.

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
	"github.com/carlosframework/platform/internal/edgesfile"
)

// TestPlacementsUnderOwnName: bab holds harbour. It creates a regional
// shop.harbour.<apps>, and updates a regional claim under harbour that it
// made before the name was assigned (a legacy claim); the namespace claim
// at *.harbour.<apps> is not an overlapping catch-all for its own holder.
func TestPlacementsUnderOwnName(t *testing.T) {
	w := newRegionalWorld(t, "code-ns-placements-own")
	w.fx.srv.cfg.AppsDomain = nsApps
	legacy := "old.harbour." + nsApps
	nsPutClaim(t, w.fx, domains.Claim{Schema: 2, Host: legacy, Account: w.fx.sqid, App: "shop", Route: rdIE,
		Placements: []domains.Placement{{Region: "", Host: rdIE}}, CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	nsHold(t, w.fx, "harbour", w.fx.sqid)

	host := "shop.harbour." + nsApps
	w.mustPut(t, host, rdBoth())
	if c := w.claim(t, host); !c.Regional() || len(c.Placements) != 2 || c.Account != w.fx.sqid {
		t.Errorf("created claim = %+v, want bab's, both regions", c)
	}
	w.mustPut(t, legacy, rdBoth())
	if c := w.claim(t, legacy); len(c.Placements) != 2 {
		t.Errorf("updated legacy claim = %+v, want both regions", c)
	}
}

// TestPlacementsOverlapNamespaceClaim: regionalOverlapRefusal's *.P read
// passes only the asking account's own namespace claim in force; it still
// refuses another account's, a retired one, one that does not parse and
// one that does not read.
func TestPlacementsOverlapNamespaceClaim(t *testing.T) {
	w := newRegionalWorld(t, "code-ns-placements-overlap")
	w.fx.srv.cfg.AppsDomain = nsApps
	nsAccount(t, w.fx, 82, "bdq")
	ctx := context.Background()
	host := "shop.harbour." + nsApps
	key := domains.ClaimKey(nsHarbourHost)
	overlap := func() *doorRefusal {
		return w.fx.srv.regionalOverlapRefusal(ctx, host, w.fx.sqid, edgesfile.Snapshot{}, nil, time.Now())
	}
	if ref := overlap(); ref != nil {
		t.Fatalf("no claim at *.harbour: %+v, want none", ref)
	}
	nsHold(t, w.fx, "harbour", w.fx.sqid)
	if ref := overlap(); ref != nil {
		t.Errorf("bab's own namespace claim: %+v, want none", ref)
	}
	_, etag, err := domains.GetClaimETag(ctx, w.fx.rel, nsHarbourHost)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok, err := domains.RetireAccountNamespace(ctx, w.fx.rel, "harbour", nsApps, w.fx.sqid, etag, time.Now()); err != nil || !ok {
		t.Fatalf("retire = %v, %v", ok, err)
	}
	if ref := overlap(); ref == nil || ref.Status != http.StatusConflict {
		t.Errorf("bab's retired namespace claim: %+v, want 409", ref)
	}
	nsPutClaim(t, w.fx, domains.Claim{Schema: 1, Host: nsHarbourHost, Account: "bdq", AccountNamespace: true, CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	if ref := overlap(); ref == nil || ref.Status != http.StatusConflict {
		t.Errorf("bdq's namespace claim: %+v, want 409", ref)
	}
	nsPutClaim(t, w.fx, domains.Claim{Schema: 1, Host: nsHarbourHost, Account: w.fx.sqid, AccountNamespace: true, Pending: true, CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	if ref := overlap(); ref == nil || ref.Status != http.StatusConflict {
		t.Errorf("bab's pending (untrusted) namespace claim: %+v, want 409", ref)
	}
	putFixtureObject(t, w.fx.rel, key, []byte("not json"))
	if ref := overlap(); ref == nil || ref.Status != http.StatusConflict {
		t.Errorf("a namespace key that does not parse: %+v, want 409", ref)
	}
	nsPutClaim(t, w.fx, domains.Claim{Schema: 1, Host: nsHarbourHost, Account: w.fx.sqid, AccountNamespace: true, CreatedAt: time.Now().UTC().Format(time.RFC3339)})
	st := w.wrap()
	st.failGet[key] = true
	if ref := overlap(); ref == nil || ref.Status != http.StatusServiceUnavailable {
		t.Errorf("a namespace key that does not read: %+v, want 503", ref)
	}
}
