package console

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/domains"
)

// Security hunt H5-M1, review round 1: first claim wins between a parent's
// catch-all and another account's child one label below it.
func catchallChildWorld(t *testing.T, code, childAccount string) (*consoleFixture, string) {
	t.Helper()
	const zone = "acme.oncarlos.com"
	fx, owner := domainOwnerFixture(t, code)
	fx.srv.delegationZone = zone
	fx.srv.lookupCNAME = func(_ context.Context, name string) (string, error) {
		return name + "." + zone + ".", nil
	}
	ctx := context.Background()
	if _, _, err := domains.AttachClaim(ctx, fx.rel, domains.Claim{Host: "victim.example", Account: "bab", App: "titogo",
		Route: "go.tito.io", CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := domains.AttachClaim(ctx, fx.rel, domains.Claim{Host: "shop.victim.example", Account: childAccount, App: "widgets",
		Route: "w.attacker.example", CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	return fx, owner
}

// TestCatchallRefusedOverForeignChild: turning on wildcard and catch-all
// over a parent is a 409 while another account holds a verified child, and
// nothing changes. The refusal says why and names the way through (review
// round 2, Fable N4): the parent's domain challenge. Once the owner's DNS
// carries it, the catch-all turns on; the child keeps its exact claim.
func TestCatchallRefusedOverForeignChild(t *testing.T) {
	fx, owner := catchallChildWorld(t, "code-h5-child-foreign", "cdef")
	noCatchallProof(fx)
	body := `{"host":"victim.example","route":"go.tito.io","wildcard":true,"catchall":true}`
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), owner, body)
	proof := fx.srv.domainChallenge("victim.example", "bab")
	msg := cutoverErrorOf(out)
	if code != http.StatusConflict || !strings.Contains(msg, proof.Name) || !strings.Contains(msg, proof.Value) {
		t.Fatalf("catch-all over a foreign child = %d %s, want 409 naming TXT %s = %s", code, out, proof.Name, proof.Value)
	}
	if strings.Contains(msg, "shop.victim.example") || strings.Contains(msg, "cdef") {
		t.Fatalf("the refusal %q names the child or its holder", msg)
	}
	if c := claimOf(t, fx, "victim.example"); c.Wildcard || c.Catchall {
		t.Fatalf("parent after the refusal = %+v, want unchanged", *c)
	}
	fx.srv.lookupTXT = func(_ context.Context, name string) ([]string, error) {
		if name == proof.Name {
			return []string{proof.Value}, nil
		}
		return nil, errors.New("no such record")
	}
	if code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), owner, body); code != http.StatusOK {
		t.Fatalf("catch-all with the parent's challenge published = %d %s, want 200", code, out)
	}
	if c := claimOf(t, fx, "victim.example"); !c.Wildcard || !c.Catchall {
		t.Fatalf("parent = %+v, want wildcard and catch-all on", *c)
	}
	if c := claimOf(t, fx, "shop.victim.example"); c.Account != "cdef" || c.Pending {
		t.Fatalf("child = %+v, want cdef's verified claim kept", *c)
	}
}

// TestCatchallOverOwnChildAllowed: the same account's child is no bar.
func TestCatchallOverOwnChildAllowed(t *testing.T) {
	fx, owner := catchallChildWorld(t, "code-h5-child-own", "bab")
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), owner,
		`{"host":"victim.example","route":"go.tito.io","wildcard":true,"catchall":true}`)
	if code != http.StatusOK {
		t.Fatalf("catch-all over the account's own child = %d %s, want 200", code, out)
	}
	if c := claimOf(t, fx, "victim.example"); !c.Wildcard || !c.Catchall {
		t.Fatalf("parent = %+v, want wildcard and catch-all on", *c)
	}
}

// TestChildPredatingCatchallReattaches: a child claim held before the
// parent's catch-all keeps its name: its holder's re-attach passes the
// attach door's catch-all check.
func TestChildPredatingCatchallReattaches(t *testing.T) {
	fx, _ := catchallChildWorld(t, "code-h5-child-old", "cdef")
	if _, err := domains.SetClaimCapabilities(context.Background(), fx.rel, "victim.example", "bab", "titogo", true, true); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(42, "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	bob := cliToken(t, fx, "bob@keymail.dev", "code-h5-child-old-bob")
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "cdef", "widgets"), bob,
		attachBody("shop.victim.example", "w.attacker.example"))
	if code != http.StatusOK {
		t.Fatalf("the earlier child's re-attach = %d %s, want 200", code, out)
	}
}

// bobWidgets makes account cdef with app widgets and returns bob's token.
func bobWidgets(t *testing.T, fx *consoleFixture, code string) string {
	t.Helper()
	now := time.Now()
	if err := fx.st.CreateAccount(42, "cdef", "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if _, err := fx.st.CreateAppIn(42, "widgets", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	return cliToken(t, fx, "bob@keymail.dev", code)
}

// TestPendingChildUnderForeignCatchallStaysPending (review round 2, Astra
// finding 3): a child reservation that is only pending does not bar the
// parent's catch-all, so it gets no holder's allowance under it either:
// once the catch-all is on, publishing the child's proof and re-attaching
// is the neutral 409, and the reservation stays pending.
func TestPendingChildUnderForeignCatchallStaysPending(t *testing.T) {
	const zone = "acme.oncarlos.com"
	fx, owner := domainOwnerFixture(t, "code-h5-pending-child")
	fx.srv.delegationZone = zone
	fx.srv.lookupCNAME = func(_ context.Context, name string) (string, error) {
		return name + "." + zone + ".", nil
	}
	noCatchallProof(fx)
	fx.srv.cfg.DomainProof = true
	ctx := context.Background()
	if _, _, err := domains.AttachClaim(ctx, fx.rel, domains.Claim{Host: "victim.example", Account: "bab", App: "titogo",
		Route: "go.tito.io", CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	bob := bobWidgets(t, fx, "code-h5-pending-child-bob")
	child := attachBody("shop.victim.example", "w.attacker.example")
	if code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "cdef", "widgets"), bob, child); code != http.StatusOK {
		t.Fatalf("the child's reservation = %d %s", code, out)
	}
	if c := claimOf(t, fx, "shop.victim.example"); !c.Pending {
		t.Fatalf("test bug: the child = %+v, want pending", *c)
	}
	if code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), owner,
		`{"host":"victim.example","route":"go.tito.io","wildcard":true,"catchall":true}`); code != http.StatusOK {
		t.Fatalf("catch-all over a pending child = %d %s, want 200", code, out)
	}
	proof := fx.srv.domainChallenge("shop.victim.example", "cdef")
	fx.srv.lookupTXT = func(_ context.Context, name string) ([]string, error) {
		if name == proof.Name {
			return []string{proof.Value}, nil
		}
		return nil, errors.New("no such record")
	}
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "cdef", "widgets"), bob, child)
	if code != http.StatusConflict || cutoverErrorOf(out) != hostUnavailableMsg {
		t.Fatalf("the pending child's proven re-attach = %d %s, want the neutral 409", code, out)
	}
	if c := claimOf(t, fx, "shop.victim.example"); !c.Pending {
		t.Fatalf("the child under the foreign catch-all = %+v, want still pending", *c)
	}
}

// TestChildWriteRechecksTheCatchallUnderTheMutex (review round 2, Astra
// finding 2): the attach doors' catch-all check (heldElsewhere) runs
// before regionalMu, so a parent's catch-all can come on between it and
// the write. attachDomainClaim, the write both attach doors share, judges
// the parent again under the mutex: a child that reaches it after another
// account's catch-all came on writes nothing.
func TestChildWriteRechecksTheCatchallUnderTheMutex(t *testing.T) {
	fx, _ := catchallChildWorld(t, "code-h5-child-race", "bab")
	ctx := context.Background()
	if _, err := domains.SetClaimCapabilities(ctx, fx.rel, "victim.example", "bab", "titogo", true, true); err != nil {
		t.Fatal(err)
	}
	bobWidgets(t, fx, "code-h5-child-race-bob")
	acct, err := fx.st.AccountBySqid("cdef")
	if err != nil || acct == nil {
		t.Fatalf("account cdef: %+v %v", acct, err)
	}
	_, _, _, err = fx.srv.attachDomainClaim(ctx, acct, "widgets", domains.Claim{Host: "late.victim.example", Account: "cdef",
		App: "widgets", Route: "w.attacker.example", CreatedAt: time.Now().UTC().Format(time.RFC3339)}, time.Now(), nil)
	if !errors.Is(err, domains.ErrHostUnavailable) {
		t.Fatalf("a child write under another account's live catch-all = %v, want ErrHostUnavailable", err)
	}
	claimAbsent(t, fx, "late.victim.example")
}

// TestVerifyingAPendingCatchallScansItsChildren (review round 2, Astra
// finding 3): a pending parent may carry wildcard and catch-all, and the
// re-attach that verifies it turns the catch-all on without the capability
// door. That re-attach meets the same foreign-child refusal: here a pending
// parent left from when domain proof was on, verified by a bare re-attach
// once it is off, while another account holds a verified child.
func TestVerifyingAPendingCatchallScansItsChildren(t *testing.T) {
	fx, owner := domainOwnerFixture(t, "code-h5-pending-parent")
	noCatchallProof(fx)
	ctx := context.Background()
	if _, _, _, err := domains.AttachClaimProven(ctx, fx.rel, domains.Claim{Host: "victim.example", Account: "bab", App: "titogo",
		Route: "go.tito.io", CreatedAt: time.Now().UTC().Format(time.RFC3339)}, time.Now(), func() bool { return false }); err != nil {
		t.Fatal(err)
	}
	if _, err := domains.SetClaimCapabilities(ctx, fx.rel, "victim.example", "bab", "titogo", true, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := domains.AttachClaim(ctx, fx.rel, domains.Claim{Host: "shop.victim.example", Account: "cdef", App: "widgets",
		Route: "w.attacker.example", CreatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatal(err)
	}
	if c := claimOf(t, fx, "victim.example"); !c.Pending || !c.Wildcard || !c.Catchall {
		t.Fatalf("test bug: parent = %+v, want pending with both capabilities", *c)
	}
	code, _, out := rawReq(t, http.MethodPost, domainsURL(fx, "bab", "titogo"), owner, attachBody("victim.example", "go.tito.io"))
	proof := fx.srv.domainChallenge("victim.example", "bab")
	if code != http.StatusConflict || !strings.Contains(cutoverErrorOf(out), proof.Name) {
		t.Fatalf("verifying a pending catch-all over a foreign child = %d %s, want 409 naming %s", code, out, proof.Name)
	}
	if c := claimOf(t, fx, "victim.example"); !c.Pending {
		t.Fatalf("parent after the refusal = %+v, want still pending", *c)
	}
}
