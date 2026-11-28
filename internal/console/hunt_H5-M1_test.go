package console

// Hunt H5-M1 (verifier: opus). A parent claim carrying Wildcard+Catchall
// derives "*.<parent>" -> the holder's route on every box. The attach door's
// last collision check (heldElsewhere) covers real routes and INSTANCE
// catch-alls only, and with DomainProof at its default (off) every attach is
// proven by definition (domainPolicy.domainProver). So another account can
// attach an unclaimed child of somebody else's catch-all and get a VERIFIED
// exact claim, which every box then turns into an exact alias that beats the
// star (edge lookupIn).
//
// The test asserts the SECURE answer (the foreign child is refused, or at
// least written pending) through the real CLI door with two real accounts.

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
)

func TestHunt_H5_M1_ForeignChildOfOrdinaryCatchall(t *testing.T) {
	fx, _ := instanceFixture(t, "code-h5m1")
	noCatchallProof(fx)
	ctx := context.Background()

	// The victim: account bab (ops account), app titogo, holds the parent
	// with both capabilities, routed at its own route. Written through the
	// production writers (AttachClaim then SetClaimCapabilities) — the
	// victim's own setup is not the gate under test.
	if _, _, err := domains.AttachClaim(ctx, fx.rel, domains.Claim{
		Host: "victim.example", Account: "bab", App: "titogo", Route: "go.tito.io",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := domains.SetClaimCapabilities(ctx, fx.rel, "victim.example", "bab", "titogo", true, true); err != nil {
		t.Fatal(err)
	}
	parent, err := domains.GetClaim(ctx, fx.rel, "victim.example")
	if err != nil || !parent.Wildcard || !parent.Catchall || parent.Pending {
		t.Fatalf("test bug: parent claim = %+v err=%v, want verified wildcard+catchall", parent, err)
	}

	// The attacker: a different account with its own app and CLI token.
	now := time.Now()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(42, "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-h5m1-bob")

	if fx.srv.cfg.DomainProof {
		t.Fatal("test bug: the fixture must run with DomainProof at its default (off)")
	}
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "cdef", "widgets"), bob,
		attachBody("shop.victim.example", "w.attacker.example"))
	c, gerr := domains.GetClaim(ctx, fx.rel, "shop.victim.example")
	if gerr == nil && c.Account == "cdef" && !c.Pending {
		t.Fatalf("H5-M1: a foreign account attached shop.victim.example under bab's wildcard+catchall parent: "+
			"door answered %d %s and stored a VERIFIED claim %s/%s -> %s (want the neutral 409 or at least a pending claim)",
			code, strings.TrimSpace(out), c.Account, c.App, c.Route)
	}
	if gerr != nil && !errors.Is(gerr, os.ErrNotExist) {
		t.Fatalf("read claim: %v", gerr)
	}
}

// Negative control: the same attach with DomainProof on and no TXT proof
// is written PENDING, so no box derives an alias from it.
func TestHunt_H5_M1_ControlDomainProofOn(t *testing.T) {
	fx, _ := instanceFixture(t, "code-h5m1c")
	noCatchallProof(fx)
	fx.srv.cfg.DomainProof = true
	ctx := context.Background()
	if _, _, err := domains.AttachClaim(ctx, fx.rel, domains.Claim{
		Host: "victim.example", Account: "bab", App: "titogo", Route: "go.tito.io",
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := domains.SetClaimCapabilities(ctx, fx.rel, "victim.example", "bab", "titogo", true, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(42, "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-h5m1c-bob")
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "cdef", "widgets"), bob,
		attachBody("shop.victim.example", "w.attacker.example"))
	c, err := domains.GetClaim(ctx, fx.rel, "shop.victim.example")
	if err == nil && !c.Pending {
		t.Fatalf("control: with DomainProof on and no TXT proof the claim is verified (%d %s): %+v", code, out, c)
	}
}
