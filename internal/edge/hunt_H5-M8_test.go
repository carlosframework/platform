package edge

// Hunt H5-M8 (verifier: opus). One valid dynamic fleet token lists every
// tenant's claimed hostname through the store door: serveClaimListing returns
// every domains/*.json key with no account or pending filter, so a foreign
// account's claims — including pending (unpublished, unproven) names and
// names a wildcard cert keeps out of CT — are disclosed to any fleet box.
//
// This asserts the secure behaviour: a foreign account's pending hostname is
// NOT listed to this fleet token. It failed before the H5-M8 fix, which
// confirmed the leak; it passes now that the listing names only this
// account's own claims. (The claim BODY is already protected — serveClaim 404s it — which
// this test also checks, so only the name enumeration is the live gap. The
// code comment on serveClaimListing calls the whole listing deliberate:
// ReconcileAliases needs it. That design note is for the report, not a
// reason the name does not leak.)

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
)

func TestHunt_H5_M8_FleetTokenEnumeratesForeignHostnames(t *testing.T) {
	d, store := newTestDoor(t)
	ctx := context.Background()
	put := func(c domains.Claim) {
		t.Helper()
		if _, _, _, err := domains.AttachClaimProven(ctx, store, c, time.Now(), func() bool { return !c.Pending }); err != nil {
			t.Fatal(err)
		}
	}
	put(domains.Claim{Host: "own.example.com", Account: testSqid, App: "web", Route: "web." + testSqid + ".oncarlos.com"})
	put(domains.Claim{Host: "secret-launch.zz99.example", Account: "zz99", App: "shop", Pending: true})

	w := doorDo(d, "GET", "/store/list?prefix=domains/", "", nil)
	if w.Code != 200 {
		t.Fatalf("listing = %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "secret-launch.zz99.example") {
		t.Fatalf("H5-M8: a fleet token for account %q was shown another account's PENDING hostname in the claim listing: %s",
			testSqid, strings.TrimSpace(w.Body.String()))
	}

	// The body stays protected: byte-identical 404 to an absent claim.
	absent := doorDo(d, "GET", "/store/o/domains/absent.example.com.json", "", nil)
	foreign := doorDo(d, "GET", "/store/o/domains/secret-launch.zz99.example.json", "", nil)
	if foreign.Code != absent.Code || foreign.Body.String() != absent.Body.String() {
		t.Errorf("foreign claim body = %d %q, want the same 404 an absent claim gets (%d %q)",
			foreign.Code, foreign.Body.String(), absent.Code, absent.Body.String())
	}
}
