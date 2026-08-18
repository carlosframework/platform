package console

import (
	"context"
	"net/url"
	"testing"
	"time"
)

// The convergence half of the no-webhook billing design (stripepass.go).
// Every test seeds f.subs with fakeSub(...) — the shared fake from
// stripe_test.go — then calls fx.srv.stripePass directly (StartStripePass
// is the goroutine wrapper; tests exercise the pass itself). fx.sqid is the
// fixture account's own sqid ("bab", OpsAccountID) and already owns one app
// ("kass") from newConsoleFixture, which is what "one app" below refers to.

// TestStripePassPromotes: a live subscription for an unassigned account
// promotes it to hosted and caches the Stripe ids. A second run — with
// Stripe now reporting the corrected quantity, as the first run's true-up
// would produce — makes no further quantity call.
func TestStripePassPromotes(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	f.subs = []map[string]any{
		fakeSub("sub_1", "active", "cus_1", fx.sqid, "si_1", 3, 100),
	}

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass: %v", err)
	}

	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "hosted" {
		t.Fatalf("tier = %q, want hosted", tiers[fx.sqid])
	}
	cust, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "cus_1" || sub != "sub_1" {
		t.Fatalf("ids = %q/%q, want cus_1/sub_1", cust, sub)
	}
	f.mu.Lock()
	forms := f.forms["/v1/subscription_items/si_1"]
	f.mu.Unlock()
	if len(forms) != 1 {
		t.Fatalf("quantity forms = %d, want 1 (one app, quantity was 3)", len(forms))
	}
	if got := forms[0].Get("quantity"); got != "1" {
		t.Fatalf("quantity form = %q, want 1", got)
	}

	// Stripe now reports the trued-up quantity. A second run must not
	// call SetSubscriptionQuantity again.
	f.subs = []map[string]any{
		fakeSub("sub_1", "active", "cus_1", fx.sqid, "si_1", 1, 100),
	}
	f.mu.Lock()
	f.forms = map[string][]url.Values{}
	f.mu.Unlock()

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass (2nd run): %v", err)
	}
	f.mu.Lock()
	forms = f.forms["/v1/subscription_items/si_1"]
	f.mu.Unlock()
	if len(forms) != 0 {
		t.Fatalf("quantity forms after 2nd run = %d, want 0 (quantity already right)", len(forms))
	}
}

// TestStripePassPastDueKeepsHosted: past_due is live (Stripe's smart
// retries chase the card) — the pass must not touch an already-hosted
// account with a past_due subscription.
func TestStripePassPastDueKeepsHosted(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	if err := fx.st.SetAccountTier(OpsAccountID, "hosted"); err != nil {
		t.Fatal(err)
	}
	f.subs = []map[string]any{
		fakeSub("sub_1", "past_due", "cus_1", fx.sqid, "si_1", 1, 100),
	}

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass: %v", err)
	}

	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "hosted" {
		t.Fatalf("tier = %q, want hosted (past_due is grace, not demotion)", tiers[fx.sqid])
	}
}

// TestStripePassDemotes: a hosted account with only lapsed (canceled)
// subscriptions and no live one is demoted back to the pool. A hand-set
// fleet tier, and an account already in the pool, are both left alone.
func TestStripePassDemotes(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	now := time.Now()

	// hosted -> demoted
	if err := fx.st.SetAccountTier(OpsAccountID, "hosted"); err != nil {
		t.Fatal(err)
	}
	// fleet -> untouched
	if err := fx.st.CreateAccount(42, "cdef", "Fleetco", "bob@keymail.dev", now); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetAccountTier(42, "fleet"); err != nil {
		t.Fatal(err)
	}
	// pool ("") -> untouched
	if err := fx.st.CreateAccount(43, "cdeg", "Poolco", "sam@keymail.dev", now); err != nil {
		t.Fatal(err)
	}

	f.subs = []map[string]any{
		fakeSub("sub_1", "canceled", "cus_1", fx.sqid, "si_1", 1, 100),
		fakeSub("sub_2", "canceled", "cus_2", "cdef", "si_2", 1, 100),
		fakeSub("sub_3", "canceled", "cus_3", "cdeg", "si_3", 1, 100),
	}

	if err := fx.srv.stripePass(context.Background(), now); err != nil {
		t.Fatalf("stripePass: %v", err)
	}

	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "" {
		t.Fatalf("hosted account tier = %q, want demoted to pool", tiers[fx.sqid])
	}
	if tiers["cdef"] != "fleet" {
		t.Fatalf("fleet account tier = %q, want untouched fleet", tiers["cdef"])
	}
	if tiers["cdeg"] != "" {
		t.Fatalf("pool account tier = %q, want untouched pool", tiers["cdeg"])
	}
}

// TestStripePassResubscribeNoDemote: an account with an old canceled
// subscription AND a newer active one for the same account must not be
// demoted — the per-account bucketing rule (live beats lapsed).
func TestStripePassResubscribeNoDemote(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	if err := fx.st.SetAccountTier(OpsAccountID, "hosted"); err != nil {
		t.Fatal(err)
	}
	f.subs = []map[string]any{
		fakeSub("sub_old", "canceled", "cus_1", fx.sqid, "si_old", 1, 100),
		fakeSub("sub_new", "active", "cus_1", fx.sqid, "si_new", 1, 200),
	}

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass: %v", err)
	}

	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "hosted" {
		t.Fatalf("tier = %q, want hosted (resubscribe must not demote)", tiers[fx.sqid])
	}
}

// TestStripePassNeverStompsFleet: a fleet-tiered account that also happens
// to carry an active subscription keeps its fleet tier — fleet/dedicated
// out-rank a subscription (the mismatch is only logged).
func TestStripePassNeverStompsFleet(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	if err := fx.st.SetAccountTier(OpsAccountID, "fleet"); err != nil {
		t.Fatal(err)
	}
	f.subs = []map[string]any{
		fakeSub("sub_1", "active", "cus_1", fx.sqid, "si_1", 1, 100),
	}

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass: %v", err)
	}

	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "fleet" {
		t.Fatalf("tier = %q, want fleet untouched", tiers[fx.sqid])
	}
}

// TestStripePassGhostCancelled: a live subscription whose account_sqid
// metadata names no live account (deleted account, or never existed) is
// cancelled — unambiguous, we never charge a ghost. A live subscription
// with NO account_sqid metadata at all is a different case — it might be
// an operator's hand-created comp subscription — and is never
// auto-cancelled, only logged for operator attention. A canceled (lapsed)
// ghost with no attributable account is left alone either way —
// cancellation is only ever for LIVE statuses.
func TestStripePassGhostCancelled(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	f.subs = []map[string]any{
		fakeSub("sub_nometa", "active", "cus_1", "", "", 0, 100),
		fakeSub("sub_ghost", "active", "cus_2", "zzz", "si_2", 1, 100),
		fakeSub("sub_ghost_lapsed", "canceled", "cus_3", "zzz", "si_3", 1, 100),
	}

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass: %v", err)
	}

	f.mu.Lock()
	cancelled := append([]string(nil), f.cancelled...)
	f.mu.Unlock()
	if len(cancelled) != 1 || cancelled[0] != "sub_ghost" {
		t.Fatalf("cancelled = %v, want exactly [sub_ghost] (the attributable ghost only)", cancelled)
	}
	for _, id := range cancelled {
		if id == "sub_nometa" {
			t.Errorf("cancelled the metadata-less stray %q — it might be an operator's intentional comp subscription, must not be auto-cancelled", id)
		}
	}
}

// TestStripePassDuplicateKeepsOldest: two live subscriptions for the same
// account are never auto-cancelled; the older (by Created) is the one the
// pass caches ids from and trues up quantity against.
func TestStripePassDuplicateKeepsOldest(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	f.subs = []map[string]any{
		fakeSub("sub_new", "active", "cus_new", fx.sqid, "si_new", 1, 200),
		fakeSub("sub_old", "active", "cus_old", fx.sqid, "si_old", 5, 100),
	}

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass: %v", err)
	}

	f.mu.Lock()
	cancelled := len(f.cancelled)
	f.mu.Unlock()
	if cancelled != 0 {
		t.Fatalf("cancelled = %d, want 0 (duplicates are never auto-cancelled)", cancelled)
	}
	cust, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "cus_old" || sub != "sub_old" {
		t.Fatalf("cached ids = %q/%q, want the OLDER sub_old/cus_old", cust, sub)
	}
	f.mu.Lock()
	_, newFormed := f.forms["/v1/subscription_items/si_new"]
	oldForms := f.forms["/v1/subscription_items/si_old"]
	f.mu.Unlock()
	if newFormed {
		t.Fatalf("true-up posted against the NEWER duplicate's item")
	}
	if len(oldForms) != 1 {
		t.Fatalf("true-up forms against the older item = %d, want 1", len(oldForms))
	}
}

// TestStripePassTruesUpQuantity: quantity converges to max(1, app count)
// only when it differs, with proration disabled. Runs twice: the second
// run's f.subs already reports the corrected quantity, so no further POST.
func TestStripePassTruesUpQuantity(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	if err := fx.st.SetAccountTier(OpsAccountID, "hosted"); err != nil {
		t.Fatal(err)
	}
	f.subs = []map[string]any{
		fakeSub("sub_1", "active", "cus_1", fx.sqid, "si_1", 3, 100),
	}

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass: %v", err)
	}
	f.mu.Lock()
	forms := f.forms["/v1/subscription_items/si_1"]
	f.mu.Unlock()
	if len(forms) != 1 {
		t.Fatalf("quantity forms = %d, want 1", len(forms))
	}
	if got := forms[0].Get("quantity"); got != "1" {
		t.Errorf("quantity = %q, want 1", got)
	}
	if got := forms[0].Get("proration_behavior"); got != "none" {
		t.Errorf("proration_behavior = %q, want none", got)
	}

	f.subs = []map[string]any{
		fakeSub("sub_1", "active", "cus_1", fx.sqid, "si_1", 1, 100),
	}
	f.mu.Lock()
	f.forms = map[string][]url.Values{}
	f.mu.Unlock()

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass (2nd run): %v", err)
	}
	f.mu.Lock()
	forms = f.forms["/v1/subscription_items/si_1"]
	f.mu.Unlock()
	if len(forms) != 0 {
		t.Fatalf("quantity forms after 2nd run = %d, want 0", len(forms))
	}
}

// TestStripePassSkipsUnconfigured: a fixture with no stripe client returns
// nil and does not panic.
func TestStripePassSkipsUnconfigured(t *testing.T) {
	fx := newConsoleFixture(t)
	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass with no stripe client = %v, want nil", err)
	}
}

// TestStripePassStripeDown: when Stripe answers with a server error, the
// pass degrades — returns nil and changes nothing locally.
func TestStripePassStripeDown(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	if err := fx.st.SetAccountTier(OpsAccountID, "hosted"); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetAccountStripeIDs(OpsAccountID, "cus_keep", "sub_keep"); err != nil {
		t.Fatal(err)
	}
	f.failWith = 500

	if err := fx.srv.stripePass(context.Background(), time.Now()); err != nil {
		t.Fatalf("stripePass: %v, want nil (degrade)", err)
	}

	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "hosted" {
		t.Fatalf("tier changed to %q after a Stripe outage, want unchanged hosted", tiers[fx.sqid])
	}
	cust, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "cus_keep" || sub != "sub_keep" {
		t.Fatalf("ids changed to %q/%q after a Stripe outage, want unchanged", cust, sub)
	}
}

// TestDeleteAccountCancelsSubscription: deleting an account with a cached
// subscription id best-effort cancels it in Stripe. Modeled on
// deletion_test.go's TestDeletedAccountDoesNotComeBack happy path.
func TestDeleteAccountCancelsSubscription(t *testing.T) {
	fx, c, csrf, sqid := deletableFixture(t)
	f := enableBilling(t, fx)

	acct, err := fx.st.AccountBySqid(sqid)
	if err != nil || acct == nil {
		t.Fatalf("AccountBySqid(%q) = %v, %v", sqid, acct, err)
	}
	if err := fx.st.SetAccountStripeIDs(acct.ID, "cus_del", "sub_del"); err != nil {
		t.Fatal(err)
	}

	status, _, body := postGated(t, fx, c, fx.ts.URL+"/a/"+sqid+"/delete",
		url.Values{"csrf": {csrf}, "confirm": {"Testco"}})
	if status != 303 {
		t.Fatalf("delete = %d:\n%s", status, body)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.cancelled) != 1 || f.cancelled[0] != "sub_del" {
		t.Fatalf("cancelled = %v, want [sub_del]", f.cancelled)
	}
}
