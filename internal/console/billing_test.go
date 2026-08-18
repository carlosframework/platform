package console

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"
)

// TestAccountStripeIDs: the two Stripe columns round-trip; an unknown id
// reads back empty without error (the same soft not-found AccountBySqid
// uses — billing code treats "no mapping" as ordinary state, not failure).
func TestAccountStripeIDs(t *testing.T) {
	fx := newConsoleFixture(t)
	c, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil || c != "" || sub != "" {
		t.Fatalf("fresh account = %q/%q/%v, want empty/nil", c, sub, err)
	}
	if err := fx.st.SetAccountStripeIDs(OpsAccountID, "cus_1", "sub_1"); err != nil {
		t.Fatal(err)
	}
	c, sub, err = fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil || c != "cus_1" || sub != "sub_1" {
		t.Fatalf("after set = %q/%q/%v", c, sub, err)
	}
	if c, sub, err := fx.st.AccountStripeIDs(999999); err != nil || c != "" || sub != "" {
		t.Fatalf("unknown id = %q/%q/%v, want empty/nil", c, sub, err)
	}
}

// ---- the settings page's Billing section and its two doors -----------------
//
// enableBilling turns billing on for a fixture the way real config does:
// a stripe client plus the hosted price. fx.srv.stripe and fx.srv.cfg are
// directly settable because this test file is in-package.
func enableBilling(t *testing.T, fx *consoleFixture) *fakeStripe {
	f := newFakeStripe(t)
	fx.srv.stripe = newStripeClient("sk_test_123", f.srv.URL)
	fx.srv.cfg.StripePriceHosted = "price_hosted"
	return f
}

// TestBillingHiddenWhenUnconfigured: the default fixture has no stripe
// client. The settings page never mentions Billing, and both doors are
// byte-identical to an unknown route — the unconfigured gate fires before
// anything else, including the method check and the owner gate.
func TestBillingHiddenWhenUnconfigured(t *testing.T) {
	fx := newConsoleFixture(t)
	c := signInPaul(t, fx)

	status, _, body := get(t, c, fx.u("/settings"))
	if status != http.StatusOK {
		t.Fatalf("settings = %d:\n%s", status, body)
	}
	if strings.Contains(body, "Billing") {
		t.Fatalf("settings page mentions Billing with no stripe configured:\n%s", body)
	}

	ghostStatus, _, ghostBody := get(t, c, fx.u("/no-such-path"))

	for _, path := range []string{"/billing/upgrade", "/billing/portal"} {
		if status, _, body := get(t, c, fx.u(path)); status != ghostStatus || body != ghostBody {
			t.Fatalf("GET %s = %d %q, want the same 404 as an unknown route (%d %q)", path, status, body, ghostStatus, ghostBody)
		}
		if status, _, body := postForm(t, c, fx.u(path), url.Values{}); status != ghostStatus || body != ghostBody {
			t.Fatalf("POST %s = %d %q, want the same 404 as an unknown route (%d %q)", path, status, body, ghostStatus, ghostBody)
		}
	}
}

// TestBillingSectionRenders covers both states of the Billing section: the
// free-pool owner sees the Upgrade form and no Manage button; after a
// simulated upgrade (customer id stored, tier flipped to hosted) it's the
// other way around, and Monthly reflects the app count.
func TestBillingSectionRenders(t *testing.T) {
	fx := newConsoleFixture(t)
	enableBilling(t, fx)
	c := signInPaul(t, fx)

	status, _, body := get(t, c, fx.u("/settings"))
	if status != http.StatusOK {
		t.Fatalf("settings = %d:\n%s", status, body)
	}
	if !strings.Contains(body, "<tr><td>Free pool</td><td>1</td><td>$0</td></tr>") {
		t.Fatalf("settings missing the free-pool billing row:\n%s", body)
	}
	upgradeForm := `<form class="signin" method="post" action="` + fx.path("") + `/billing/upgrade">`
	if !strings.Contains(body, upgradeForm) {
		t.Fatalf("settings missing the Upgrade form %q in:\n%s", upgradeForm, body)
	}
	if strings.Contains(body, "Manage billing") {
		t.Fatalf("settings shows Manage billing with no customer id on file:\n%s", body)
	}

	if err := fx.st.SetAccountStripeIDs(OpsAccountID, "cus_1", "sub_1"); err != nil {
		t.Fatal(err)
	}
	if err := fx.st.SetAccountTier(OpsAccountID, "hosted"); err != nil {
		t.Fatal(err)
	}
	_, _, body = get(t, c, fx.u("/settings"))
	if !strings.Contains(body, "<tr><td>Hosted</td><td>1</td><td>$1</td></tr>") {
		t.Fatalf("settings missing the hosted billing row:\n%s", body)
	}
	manageForm := `<form class="signin" method="post" action="` + fx.path("") + `/billing/portal">`
	if !strings.Contains(body, manageForm) {
		t.Fatalf("settings missing the Manage billing form %q in:\n%s", manageForm, body)
	}
	if strings.Contains(body, "Upgrade to Hosted") {
		t.Fatalf("settings still shows Upgrade to Hosted once the account is covered:\n%s", body)
	}
}

// TestBillingUpgradeDoor: the happy path — an owner posts to
// /billing/upgrade and lands, via a 303, on the fake's checkout URL. The
// recorded form carries the quantity/price/reference/tax/email/success_url
// the brief pins.
func TestBillingUpgradeDoor(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	status, loc, body := postGated(t, fx, c, fx.u("/billing/upgrade"), url.Values{"csrf": {csrf}})
	if status != http.StatusSeeOther || loc != f.srv.URL+"/pay/cs_1" {
		t.Fatalf("upgrade = %d -> %q, want 303 -> %s/pay/cs_1:\n%s", status, loc, f.srv.URL, body)
	}

	f.mu.Lock()
	forms := f.forms["/v1/checkout/sessions"]
	f.mu.Unlock()
	if len(forms) != 1 {
		t.Fatalf("recorded %d checkout forms, want 1", len(forms))
	}
	form := forms[0]
	want := map[string]string{
		"line_items[0][quantity]": "1",
		"line_items[0][price]":    "price_hosted",
		"client_reference_id":     fx.sqid,
		"automatic_tax[enabled]":  "true",
		"customer_email":          "paul@keymail.dev",
	}
	for k, v := range want {
		if got := form.Get(k); got != v {
			t.Errorf("form[%q] = %q, want %q", k, got, v)
		}
	}
	if got := form.Get("success_url"); !strings.HasSuffix(got, "/settings?session_id={CHECKOUT_SESSION_ID}") {
		t.Errorf("success_url = %q, want it to end in /settings?session_id={CHECKOUT_SESSION_ID}", got)
	}
}

// TestBillingUpgradeRefusedWhenCovered: an account already on hosted or
// fleet gets sent straight back to settings — no checkout session is ever
// created for a plan that already covers the account's apps.
func TestBillingUpgradeRefusedWhenCovered(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	for _, tier := range []string{"hosted", "fleet"} {
		if err := fx.st.SetAccountTier(OpsAccountID, tier); err != nil {
			t.Fatal(err)
		}
		status, loc, body := postGated(t, fx, c, fx.u("/billing/upgrade"), url.Values{"csrf": {csrf}})
		if status != http.StatusSeeOther || loc != fx.path("/settings") {
			t.Fatalf("tier %s: upgrade = %d -> %q, want 303 -> settings:\n%s", tier, status, loc, body)
		}
	}
	f.mu.Lock()
	n := len(f.forms["/v1/checkout/sessions"])
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("a checkout form was recorded for an already-covered account, want none")
	}
}

// TestBillingUpgradeStripeDown: a failing Stripe call lands the member back
// on settings with a flash — never a 5xx page.
func TestBillingUpgradeStripeDown(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	f.failWith = 500
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	status, loc, body := postGated(t, fx, c, fx.u("/billing/upgrade"), url.Values{"csrf": {csrf}})
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("upgrade with stripe down = %d -> %q, want 303 -> settings:\n%s", status, loc, body)
	}
	_, _, page := get(t, c, fx.ts.URL+loc)
	if !strings.Contains(page, "Stripe is unreachable") {
		t.Fatalf("settings after a failed upgrade has no flash explaining why:\n%s", page)
	}
}

// TestBillingPortalDoor: refused with nothing recorded when the account has
// no cached customer id, then the happy path once one is stored.
func TestBillingPortalDoor(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)
	csrf := sessionToken(t, fx, c)

	status, loc, body := postGated(t, fx, c, fx.u("/billing/portal"), url.Values{"csrf": {csrf}})
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("portal with no customer on file = %d -> %q, want 303 -> settings:\n%s", status, loc, body)
	}
	f.mu.Lock()
	n := len(f.forms["/v1/billing_portal/sessions"])
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("a portal form was recorded with no customer id on file, want none")
	}

	if err := fx.st.SetAccountStripeIDs(OpsAccountID, "cus_1", "sub_1"); err != nil {
		t.Fatal(err)
	}
	status, loc, body = postGated(t, fx, c, fx.u("/billing/portal"), url.Values{"csrf": {csrf}})
	if status != http.StatusSeeOther || loc != f.srv.URL+"/portal" {
		t.Fatalf("portal = %d -> %q, want 303 -> %s/portal:\n%s", status, loc, f.srv.URL, body)
	}
	f.mu.Lock()
	forms := f.forms["/v1/billing_portal/sessions"]
	f.mu.Unlock()
	if len(forms) != 1 {
		t.Fatalf("recorded %d portal forms, want 1", len(forms))
	}
	if got := forms[0].Get("customer"); got != "cus_1" {
		t.Errorf("form[customer] = %q, want cus_1", got)
	}
	if got := forms[0].Get("return_url"); got != fx.u("/settings") {
		t.Errorf("form[return_url] = %q, want %q", got, fx.u("/settings"))
	}
}

// TestBillingDoorsCSRF: a signed-in owner with the wrong csrf token is
// refused on both doors, before either ever reaches Stripe.
func TestBillingDoorsCSRF(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)

	for _, path := range []string{"/billing/upgrade", "/billing/portal"} {
		status, _, body := postForm(t, c, fx.u(path), url.Values{"csrf": {"wrong"}})
		if status != http.StatusForbidden {
			t.Fatalf("%s with a bad csrf = %d, want 403:\n%s", path, status, body)
		}
	}
	f.mu.Lock()
	n := len(f.forms["/v1/checkout/sessions"]) + len(f.forms["/v1/billing_portal/sessions"])
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("a stripe form was recorded despite a bad csrf")
	}
}

// TestBillingDoorsInvisibleToNonOwners: with billing CONFIGURED, the doors
// are still nothing at all to anyone but an owner. A signed-in member of the
// account and a signed-in stranger each get a 404 byte-identical to an
// unknown path, by either verb — GET stops at the method check, POST at the
// owner gate, and neither answer distinguishes "no such door" from "not
// yours". Same byte comparison TestBillingHiddenWhenUnconfigured makes for
// the unconfigured case.
func TestBillingDoorsInvisibleToNonOwners(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	signInPaul(t, fx) // the ops account is real and owned by somebody else

	if err := fx.st.AddMember(OpsAccountID, "kim@keymail.dev", RoleMember, time.Now()); err != nil {
		t.Fatal(err)
	}
	member := newBrowser(t)
	fx.setUser("kim@keymail.dev")
	signUp(t, fx, member, "code-kim-billing")
	stranger := newBrowser(t)
	fx.setUser("stranger@keymail.dev")
	signUp(t, fx, stranger, "code-stranger-billing")

	for _, actor := range []struct {
		who string
		c   *http.Client
	}{{"a non-owner member", member}, {"a non-member", stranger}} {
		csrf := sessionToken(t, fx, actor.c)
		ghostStatus, _, ghostBody := get(t, actor.c, fx.u("/no-such-path"))
		for _, path := range []string{"/billing/upgrade", "/billing/portal"} {
			if status, _, body := get(t, actor.c, fx.u(path)); status != ghostStatus || body != ghostBody {
				t.Fatalf("GET %s as %s = %d %q, want the same 404 as an unknown route (%d %q)",
					path, actor.who, status, body, ghostStatus, ghostBody)
			}
			if status, _, body := postForm(t, actor.c, fx.u(path), url.Values{"csrf": {csrf}}); status != ghostStatus || body != ghostBody {
				t.Fatalf("POST %s as %s = %d %q, want the same 404 as an unknown route (%d %q)",
					path, actor.who, status, body, ghostStatus, ghostBody)
			}
		}
	}
	f.mu.Lock()
	n := len(f.forms["/v1/checkout/sessions"]) + len(f.forms["/v1/billing_portal/sessions"])
	f.mu.Unlock()
	if n != 0 {
		t.Fatalf("%d stripe calls made by requests that never passed the owner gate, want 0", n)
	}
}

// ---- sync-on-return: the instant half of the no-webhook design -------------

// TestBillingSyncReturn: the owner returns from Checkout with ?session_id=…
// on the settings URL. The console asks Stripe about that one session,
// converges (stripe ids stored, tier promoted to hosted) and always redirects
// to the bare settings URL with session_id stripped — a replayed GET of the
// same URL is a no-op that still redirects cleanly (idempotent).
func TestBillingSyncReturn(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)

	f.sessions["cs_ok"] = fakeSession("cs_ok", fx.sqid, "cus_9", "sub_9", "active")

	status, loc, _ := get(t, c, fx.u("/settings?session_id=cs_ok"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("sync-on-return = %d -> %q, want 303 -> settings with session_id stripped", status, loc)
	}
	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "hosted" {
		t.Fatalf("tier after sync-on-return = %q, want hosted", tiers[fx.sqid])
	}
	cust, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "cus_9" || sub != "sub_9" {
		t.Fatalf("stripe ids after sync-on-return = %q/%q, want cus_9/sub_9", cust, sub)
	}
	_, _, body := get(t, c, fx.ts.URL+loc)
	if !strings.Contains(body, "Welcome to Hosted") {
		t.Fatalf("settings after sync-on-return has no flash saying Welcome to Hosted:\n%s", body)
	}

	// Replay: same URL again is idempotent — still a clean 303, state
	// unchanged, and (the replay guard) NO flash fires this time: the
	// subscription id it would store already matches what's on file.
	status, loc2, _ := get(t, c, fx.u("/settings?session_id=cs_ok"))
	if status != http.StatusSeeOther || loc2 != fx.path("/settings") {
		t.Fatalf("replayed sync-on-return = %d -> %q, want 303 -> settings", status, loc2)
	}
	tiers, err = fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "hosted" {
		t.Fatalf("tier after replay = %q, want still hosted", tiers[fx.sqid])
	}
	cust, sub, err = fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "cus_9" || sub != "sub_9" {
		t.Fatalf("stripe ids after replay = %q/%q, want unchanged", cust, sub)
	}
	_, _, body = get(t, c, fx.ts.URL+loc2)
	if strings.Contains(body, "Welcome to Hosted") {
		t.Fatalf("settings after a replayed sync-on-return re-fired the welcome flash:\n%s", body)
	}
}

// TestBillingSyncReturnReplayAfterDemotion: the sharp edge the replay guard
// exists for. A Checkout session stays "complete" in Stripe forever, so an
// owner reopening an old success_url from browser history — after a portal
// cancellation demoted the account back to "" (resync pass, not modeled
// here; simulated directly) — must not re-store the dead subscription id or
// re-promote the account. The stored subscription id already matches the
// session's, so the replay guard fires before any write.
func TestBillingSyncReturnReplayAfterDemotion(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)

	f.sessions["cs_ok"] = fakeSession("cs_ok", fx.sqid, "cus_9", "sub_9", "active")
	status, loc, _ := get(t, c, fx.u("/settings?session_id=cs_ok"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("sync-on-return = %d -> %q, want 303 -> settings", status, loc)
	}
	if tiers, err := fx.st.AccountTiers(); err != nil || tiers[fx.sqid] != "hosted" {
		t.Fatalf("tier after sync-on-return = %v/%q, want hosted", err, tiers[fx.sqid])
	}
	// Consume the first success's flash so the later assertion can't be
	// satisfied by a stale cookie instead of proving no new flash fired.
	get(t, c, fx.ts.URL+loc)

	// Simulate the resync pass demoting a cancelled subscription: tier back
	// to "", ids left on file (as the resync pass does — see its own tests).
	if err := fx.st.SetAccountTier(OpsAccountID, ""); err != nil {
		t.Fatal(err)
	}

	// The owner revisits the old success_url from history.
	status, loc, _ = get(t, c, fx.u("/settings?session_id=cs_ok"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("replayed sync-on-return after demotion = %d -> %q, want 303 -> settings", status, loc)
	}
	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if got := tiers[fx.sqid]; got != "" {
		t.Fatalf("tier after replaying an old session post-demotion = %q, want still \"\" (no re-promotion)", got)
	}
	_, _, body := get(t, c, fx.ts.URL+loc)
	if strings.Contains(body, "Welcome to Hosted") {
		t.Fatalf("settings after a post-demotion replay re-fired the welcome flash:\n%s", body)
	}
}

// TestBillingSyncReturnRefusesDeadSubscription is the flip-flop the identity
// guard alone cannot stop. An owner who has subscribed twice over the life of
// an account holds TWO historical success_urls, each naming a different
// subscription — so replaying the older one always looks "new" to the
// stored-id check. Both sessions stay "complete" in Stripe forever, so the
// only thing that can refuse the replay is the subscription's own status:
// alternating the two URLs must not let an owner re-promote themselves
// indefinitely between resync demotions (and must not flash a welcome).
func TestBillingSyncReturnRefusesDeadSubscription(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)

	// cs_old is last year's checkout; its subscription was cancelled long
	// ago. cs_new is the current one.
	f.sessions["cs_old"] = fakeSession("cs_old", fx.sqid, "cus_9", "sub_old", "canceled")
	f.sessions["cs_new"] = fakeSession("cs_new", fx.sqid, "cus_9", "sub_new", "active")

	status, loc, _ := get(t, c, fx.u("/settings?session_id=cs_new"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("sync-on-return (live session) = %d -> %q, want 303 -> settings", status, loc)
	}
	if tiers, err := fx.st.AccountTiers(); err != nil || tiers[fx.sqid] != "hosted" {
		t.Fatalf("tier after a live sync-on-return = %v/%q, want hosted", err, tiers[fx.sqid])
	}
	get(t, c, fx.ts.URL+loc) // consume the welcome flash

	// The resync pass demotes (cancellation through the portal), leaving the
	// ids on file, exactly as TestBillingSyncReturnReplayAfterDemotion does.
	if err := fx.st.SetAccountTier(OpsAccountID, ""); err != nil {
		t.Fatal(err)
	}

	// Now the flip-flop: the OLD success_url. Its subscription id (sub_old)
	// differs from the stored one (sub_new), so the identity guard sees a
	// brand-new session — only liveness can refuse it.
	status, loc, _ = get(t, c, fx.u("/settings?session_id=cs_old"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("replayed dead session = %d -> %q, want 303 -> settings", status, loc)
	}
	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if got := tiers[fx.sqid]; got != "" {
		t.Fatalf("tier after replaying a CANCELLED session = %q, want still \"\" (no re-promotion)", got)
	}
	cust, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "cus_9" || sub != "sub_new" {
		t.Fatalf("stripe ids after replaying a cancelled session = %q/%q, want cus_9/sub_new (untouched)", cust, sub)
	}
	_, _, body := get(t, c, fx.ts.URL+loc)
	if strings.Contains(body, "Welcome to Hosted") {
		t.Fatalf("a dead-session replay flashed a welcome:\n%s", body)
	}

	// And the live one still behaves as the other tests pin it: already
	// applied, so the identity guard refuses it too — no oscillation from
	// either URL.
	status, loc, _ = get(t, c, fx.u("/settings?session_id=cs_new"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("replayed live session = %d -> %q, want 303 -> settings", status, loc)
	}
	if tiers, err := fx.st.AccountTiers(); err != nil || tiers[fx.sqid] != "" {
		t.Fatalf("tier after replaying the applied session = %v/%q, want still \"\"", err, tiers[fx.sqid])
	}
}

// TestBillingSyncReturnWrongAccount: a session whose client_reference_id
// names a different account never converges this one — sync-on-return
// redirects cleanly but leaves tier and stripe ids untouched.
func TestBillingSyncReturnWrongAccount(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)

	f.sessions["cs_wrong"] = fakeSession("cs_wrong", "zzz", "cus_9", "sub_9", "active")

	status, loc, _ := get(t, c, fx.u("/settings?session_id=cs_wrong"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("sync-on-return (wrong account) = %d -> %q, want 303 -> settings", status, loc)
	}
	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if got := tiers[fx.sqid]; got != "" {
		t.Fatalf("tier after mismatched client_reference_id = %q, want unchanged (empty)", got)
	}
	cust, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "" || sub != "" {
		t.Fatalf("stripe ids after mismatched client_reference_id = %q/%q, want unchanged (empty)", cust, sub)
	}
}

// TestBillingSyncReturnIncomplete: a session that is not yet "complete", and
// a session id the fake has never heard of (Stripe 404), both leave state
// untouched and both still redirect cleanly — every failure here is a log
// line, never a rendered error.
func TestBillingSyncReturnIncomplete(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)

	f.sessions["cs_open"] = fakeSession("cs_open", fx.sqid, "cus_9", "sub_9", "active")
	f.sessions["cs_open"]["status"] = "open" // paid nothing yet, whatever the subscription says
	status, loc, _ := get(t, c, fx.u("/settings?session_id=cs_open"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("sync-on-return (open) = %d -> %q, want 303 -> settings", status, loc)
	}

	status, loc, _ = get(t, c, fx.u("/settings?session_id=cs_missing"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("sync-on-return (unknown session) = %d -> %q, want 303 -> settings", status, loc)
	}

	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if got := tiers[fx.sqid]; got != "" {
		t.Fatalf("tier after incomplete/unknown sessions = %q, want unchanged (empty)", got)
	}
	cust, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "" || sub != "" {
		t.Fatalf("stripe ids after incomplete/unknown sessions = %q/%q, want unchanged (empty)", cust, sub)
	}
}

// TestBillingSyncReturnKeepsManualTier: a hand-set tier (fleet/dedicated)
// out-ranks a completed Checkout session — sync-on-return still stores the
// stripe ids (so the resync pass and the Manage-billing door work), but
// promoteHosted's rule refuses to move a tier that isn't ""/pool/try.
func TestBillingSyncReturnKeepsManualTier(t *testing.T) {
	fx := newConsoleFixture(t)
	f := enableBilling(t, fx)
	c := signInPaul(t, fx)

	if err := fx.st.SetAccountTier(OpsAccountID, "fleet"); err != nil {
		t.Fatal(err)
	}
	f.sessions["cs_fleet"] = fakeSession("cs_fleet", fx.sqid, "cus_9", "sub_9", "active")

	status, loc, _ := get(t, c, fx.u("/settings?session_id=cs_fleet"))
	if status != http.StatusSeeOther || loc != fx.path("/settings") {
		t.Fatalf("sync-on-return (manual tier) = %d -> %q, want 303 -> settings", status, loc)
	}
	tiers, err := fx.st.AccountTiers()
	if err != nil {
		t.Fatal(err)
	}
	if tiers[fx.sqid] != "fleet" {
		t.Fatalf("tier after sync-on-return over a manual tier = %q, want still fleet", tiers[fx.sqid])
	}
	cust, sub, err := fx.st.AccountStripeIDs(OpsAccountID)
	if err != nil {
		t.Fatal(err)
	}
	if cust != "cus_9" || sub != "sub_9" {
		t.Fatalf("stripe ids after sync-on-return over a manual tier = %q/%q, want cus_9/sub_9 (still stored)", cust, sub)
	}
}
