# Carloku Stripe Billing Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Sell the Hosted tier through Stripe Checkout with tier state converged from Stripe subscriptions — no webhook, no SDK, env-gated to the flagship console.

**Architecture:** A thin form-encoded Stripe client (`internal/console/stripe.go`) is held by `Server` (nil = billing off). The member settings page gains an owner-only Billing section with two POST doors (Checkout, customer portal). Upgrade lands instantly via sync-on-return; a 15-minute resync pass is the only downgrade path, also carrying quantity true-up, ghost cancellation and duplicate detection. Two additive columns on `accounts` cache the Stripe ids; Stripe metadata (`account_sqid`) remains the durable mapping.

**Tech Stack:** Go stdlib only (`net/http`, `net/url`, `encoding/json`); console SQLite; `httptest` fakes.

**Spec:** `docs/superpowers/specs/2026-08-18-carloku-stripe-billing-design.md` — read the section named in each task before implementing it.

## Global Constraints

- **No new module dependencies** — no `stripe-go`; the client is hand-rolled form-encoded HTTP (spec "Thin client, no SDK").
- **Env vars exactly `STRIPE_SECRET_KEY` and `STRIPE_PRICE_HOSTED`**; both set = billing on, both unset = billing off (a legal deployment; tito never sets them), exactly one set = fatal at console boot.
- **Gate order on doors is load-bearing**: unconfigured-404 → method → session/ownership (byte-identical `http.NotFound`) → CSRF (`subtle.ConstantTimeCompare`, only after the role is proven) → `requireFreshAuth` LAST. Match `handleEconomicsTierSave` (economicspass.go:1257) and the doc comment on `requireFreshAuth` (stepup.go:249).
- **Byte-identical 404**: with billing unconfigured, the billing doors must be indistinguishable from unknown paths for every method.
- **The secret key never appears in a log line or error string** — errors carry method, path, and Stripe's message only.
- **Tier writes only through `Store.SetAccountTier`** (validated set). Resync promotes to `hosted` only from `""`/`pool`/`try`; demotes to `""` only from `hosted`; never touches `fleet`/`dedicated` (log the mismatch).
- **Dollar amounts live in Stripe** (the price object), never in Go code — the only literal is the UI copy "$1 per app per month".
- **All passes degrade, never block**: a Stripe API failure logs and returns nil, like `billPass` (economicspass.go:824).
- Gate before every commit: `go build ./... && go vet ./... && go test ./... -count=1`, `gofmt -l` clean on touched files. Sandbox env: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`; disable the sandbox if the toolchain reports "read-only file system". CI also cross-compiles `GOOS=darwin` — no Linux-only assumptions.
- Branch `stripe-billing`, PR #226. Commit per task.

## File map

| File | Role |
|---|---|
| `internal/console/stripe.go` (new) | thin Stripe client: types + 6 calls |
| `internal/console/stripe_test.go` (new) | client tests + the shared `fakeStripe` server |
| `internal/console/store.go` (modify) | 2 additive columns + `SetAccountStripeIDs`/`AccountStripeIDs` |
| `internal/console/billing.go` (new) | billing view build, upgrade/portal doors, sync-on-return |
| `internal/console/billing_test.go` (new) | store accessor + door + sync-on-return tests |
| `internal/console/stripepass.go` (new) | `StartStripePass` + resync/true-up convergence |
| `internal/console/stripepass_test.go` (new) | convergence table tests |
| `internal/console/server.go` (modify) | Config fields, client construction, route registration, page field |
| `internal/console/templates/account_settings.html` (modify) | Billing section |
| `cmd/console/main.go` (modify) | env read, fatal on half-config, start pass |
| `internal/console/ownership.go` or wherever `handleDeleteAccount` lives (modify) | best-effort cancel on account deletion |

---

### Task 1: Thin Stripe client

**Files:**
- Create: `internal/console/stripe.go`
- Test: `internal/console/stripe_test.go`

**Interfaces (Produces):**

```go
func newStripeClient(key, base string) *stripeClient // base "https://api.stripe.com" in prod, fake URL in tests

type checkoutParams struct {
	Price, Quantity string // Quantity is decimal int as string
	Sqid            string // client_reference_id + subscription metadata
	Customer        string // existing cus_… ; wins over CustomerEmail when set
	CustomerEmail   string
	SuccessURL, CancelURL string
}
func (c *stripeClient) CreateCheckoutSession(ctx context.Context, p checkoutParams) (redirectURL string, err error)

type stripeCheckoutSession struct {
	ID                string `json:"id"`
	Status            string `json:"status"` // "complete" is the only state sync-on-return acts on
	ClientReferenceID string `json:"client_reference_id"`
	Customer          string `json:"customer"`
	Subscription      string `json:"subscription"`
}
func (c *stripeClient) GetCheckoutSession(ctx context.Context, id string) (stripeCheckoutSession, error)

func (c *stripeClient) CreatePortalSession(ctx context.Context, customer, returnURL string) (redirectURL string, err error)

type stripeSubscription struct {
	ID, Status, Customer string
	Created              int64  // unix seconds; duplicate tie-break = oldest wins
	AccountSqid          string // metadata["account_sqid"], "" if absent
	ItemID               string // first subscription item, "" if none (defensive)
	Quantity             int64
}
func (c *stripeClient) ListSubscriptions(ctx context.Context) ([]stripeSubscription, error) // status=all, paginated

func (c *stripeClient) SetSubscriptionQuantity(ctx context.Context, itemID string, qty int64) error // proration_behavior=none
func (c *stripeClient) CancelSubscription(ctx context.Context, id string) error
```

Status constants + helpers later tasks use:

```go
// stripeLive: statuses that hold the hosted tier. past_due is deliberately
// live — Stripe's smart retries chase the card; the tier survives the chase
// (spec "Grace semantics").
func stripeLive(status string) bool   // active, trialing, past_due
func stripeLapsed(status string) bool // canceled, unpaid, incomplete_expired
```

- [ ] **Step 1: Write the failing tests** — `internal/console/stripe_test.go`, package `console`. Include the shared `fakeStripe` used by Tasks 3–5:

```go
// fakeStripe is a fake api.stripe.com for the thin client. It records
// every form POST and serves canned sessions/subscriptions; tests mutate
// the exported fields directly between requests.
type fakeStripe struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	forms     map[string][]url.Values          // path -> recorded POST forms
	sessions  map[string]map[string]any        // checkout session id -> JSON object
	subs      []map[string]any                 // list response, served in insertion order
	pageSize  int                              // 0 = everything in one page
	cancelled []string                         // DELETE /v1/subscriptions/{id} ids
	failWith  int                              // if non-zero, every request returns this status
}

func newFakeStripe(t *testing.T) *fakeStripe {
	f := &fakeStripe{t: t, forms: map[string][]url.Values{}, sessions: map[string]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/checkout/sessions", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if f.fail(w) { return }
		writeJSON(w, map[string]any{"id": "cs_1", "url": f.srv.URL + "/pay/cs_1"})
	})
	mux.HandleFunc("GET /v1/checkout/sessions/{id}", func(w http.ResponseWriter, r *http.Request) {
		if f.fail(w) { return }
		f.mu.Lock(); sess, ok := f.sessions[r.PathValue("id")]; f.mu.Unlock()
		if !ok { stripeError(w, 404, "No such checkout session"); return }
		writeJSON(w, sess)
	})
	mux.HandleFunc("POST /v1/billing_portal/sessions", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if f.fail(w) { return }
		writeJSON(w, map[string]any{"url": f.srv.URL + "/portal"})
	})
	mux.HandleFunc("GET /v1/subscriptions", func(w http.ResponseWriter, r *http.Request) {
		if f.fail(w) { return }
		f.mu.Lock(); defer f.mu.Unlock()
		start := 0
		if after := r.URL.Query().Get("starting_after"); after != "" {
			for i, s := range f.subs {
				if s["id"] == after { start = i + 1 }
			}
		}
		end, more := len(f.subs), false
		if f.pageSize > 0 && start+f.pageSize < end { end, more = start+f.pageSize, true }
		writeJSON(w, map[string]any{"data": f.subs[start:end], "has_more": more})
	})
	mux.HandleFunc("POST /v1/subscription_items/{id}", func(w http.ResponseWriter, r *http.Request) {
		f.record(r)
		if f.fail(w) { return }
		writeJSON(w, map[string]any{"id": r.PathValue("id")})
	})
	mux.HandleFunc("DELETE /v1/subscriptions/{id}", func(w http.ResponseWriter, r *http.Request) {
		if f.fail(w) { return }
		f.mu.Lock(); f.cancelled = append(f.cancelled, r.PathValue("id")); f.mu.Unlock()
		writeJSON(w, map[string]any{"id": r.PathValue("id"), "status": "canceled"})
	})
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeStripe) record(r *http.Request) {
	if got := r.Header.Get("Authorization"); !strings.HasPrefix(got, "Bearer sk_") {
		f.t.Errorf("stripe auth header = %q, want Bearer sk_…", got)
	}
	_ = r.ParseForm()
	f.mu.Lock(); f.forms[r.URL.Path] = append(f.forms[r.URL.Path], r.PostForm); f.mu.Unlock()
}
func (f *fakeStripe) fail(w http.ResponseWriter) bool {
	if f.failWith == 0 { return false }
	stripeError(w, f.failWith, "the machine is on fire")
	return true
}
func stripeError(w http.ResponseWriter, code int, msg string) {
	w.WriteHeader(code)
	writeJSONBody(w, map[string]any{"error": map[string]any{"message": msg}})
}
// writeJSON / writeJSONBody: json.NewEncoder(w).Encode(v), with
// writeJSON setting Content-Type first. ~5 lines.

// fakeSub builds a list entry in Stripe's wire shape.
func fakeSub(id, status, customer, sqid, itemID string, qty, created int64) map[string]any {
	m := map[string]any{
		"id": id, "status": status, "created": created, "customer": customer,
		"metadata": map[string]any{},
		"items":    map[string]any{"data": []any{}},
	}
	if sqid != "" { m["metadata"] = map[string]any{"account_sqid": sqid} }
	if itemID != "" {
		m["items"] = map[string]any{"data": []any{map[string]any{"id": itemID, "quantity": qty}}}
	}
	return m
}
```

Tests (each constructs `c := newStripeClient("sk_test_123", f.srv.URL)`):

```go
func TestStripeCheckoutSessionForm(t *testing.T) // CreateCheckoutSession with all params set returns the fake's url and posted exactly: mode=subscription, line_items[0][price], line_items[0][quantity], client_reference_id, subscription_data[metadata][account_sqid], automatic_tax[enabled]=true, success_url, cancel_url, customer (and NO customer_email when Customer set); a second call with Customer:"" posts customer_email and no customer
func TestStripeGetCheckoutSession(t *testing.T)  // seed f.sessions["cs_9"]; fields decode; unknown id returns error containing "No such checkout session"
func TestStripePortalSessionForm(t *testing.T)   // posts customer + return_url; returns url
func TestStripeListSubscriptionsPaginates(t *testing.T) // 3 subs, f.pageSize=2 → one slice of 3 in order; metadata sqid, item id, quantity, created all decoded; a sub with no items yields ItemID "" and no panic; requests carried status=all
func TestStripeSetQuantityForm(t *testing.T)     // posts quantity=4 and proration_behavior=none to /v1/subscription_items/si_1
func TestStripeCancel(t *testing.T)              // DELETE recorded in f.cancelled
func TestStripeErrorSurfacesMessageNotKey(t *testing.T) // f.failWith=402: error contains "the machine is on fire" and NOT "sk_test_123"
func TestStripeLiveLapsed(t *testing.T)          // stripeLive true for active/trialing/past_due only; stripeLapsed true for canceled/unpaid/incomplete_expired only; both false for "incomplete", "paused", ""
```

- [ ] **Step 2: Run to verify failure** — `go test ./internal/console/ -run TestStripe -count=1` fails: undefined `newStripeClient`.
- [ ] **Step 3: Implement `internal/console/stripe.go`:**

```go
// stripe.go: the console's thin Stripe client. Six calls, form-encoded,
// stdlib only — the spec rules out stripe-go. The key never reaches a log:
// errors carry method, path and Stripe's own message.
type stripeClient struct {
	base  string
	key   string
	httpc *http.Client
}

func newStripeClient(key, base string) *stripeClient {
	return &stripeClient{base: base, key: key, httpc: &http.Client{Timeout: 15 * time.Second}}
}

func (c *stripeClient) do(ctx context.Context, method, path string, form url.Values, out any) error {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	resp, err := c.httpc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		var e struct {
			Error struct {
				Message string `json:"message"`
			} `json:"error"`
		}
		_ = json.Unmarshal(b, &e)
		msg := e.Error.Message
		if msg == "" {
			msg = resp.Status
		}
		return fmt.Errorf("stripe: %s %s: %s", method, path, msg)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(b, out)
}
```

`CreateCheckoutSession` builds `url.Values`: `mode=subscription`, `line_items[0][price]`, `line_items[0][quantity]`, `client_reference_id`, `subscription_data[metadata][account_sqid]`, `automatic_tax[enabled]=true`, `success_url`, `cancel_url`, then `customer` **or** (only when Customer is empty) `customer_email`; decodes `{"url":…}`. `GetCheckoutSession`: `GET /v1/checkout/sessions/`+`url.PathEscape(id)`, nil form. `CreatePortalSession`: `customer`, `return_url` → `{"url":…}`. `SetSubscriptionQuantity`: `quantity=strconv.FormatInt(qty,10)`, `proration_behavior=none`. `CancelSubscription`: `DELETE`, nil form, nil out. `ListSubscriptions` loops:

```go
func (c *stripeClient) ListSubscriptions(ctx context.Context) ([]stripeSubscription, error) {
	var out []stripeSubscription
	after := ""
	for {
		q := url.Values{"status": {"all"}, "limit": {"100"}}
		if after != "" {
			q.Set("starting_after", after)
		}
		var page struct {
			Data []struct {
				ID       string            `json:"id"`
				Status   string            `json:"status"`
				Created  int64             `json:"created"`
				Customer string            `json:"customer"`
				Metadata map[string]string `json:"metadata"`
				Items    struct {
					Data []struct {
						ID       string `json:"id"`
						Quantity int64  `json:"quantity"`
					} `json:"data"`
				} `json:"items"`
			} `json:"data"`
			HasMore bool `json:"has_more"`
		}
		if err := c.do(ctx, http.MethodGet, "/v1/subscriptions?"+q.Encode(), nil, &page); err != nil {
			return nil, err
		}
		for _, d := range page.Data {
			sub := stripeSubscription{ID: d.ID, Status: d.Status, Customer: d.Customer,
				Created: d.Created, AccountSqid: d.Metadata["account_sqid"]}
			if len(d.Items.Data) > 0 {
				sub.ItemID, sub.Quantity = d.Items.Data[0].ID, d.Items.Data[0].Quantity
			}
			out = append(out, sub)
			after = d.ID
		}
		if !page.HasMore || len(page.Data) == 0 {
			return out, nil
		}
	}
}
```

(`do` appends path to base verbatim, so pass the query inside the path string as shown.) `stripeLive`/`stripeLapsed` are switch statements over the exact status strings above.

- [ ] **Step 4: Run to verify pass** — `go test ./internal/console/ -run TestStripe -count=1`, then full gate.
- [ ] **Step 5: Commit** — `git add internal/console/stripe.go internal/console/stripe_test.go && git commit -m "billing: thin form-encoded Stripe client, no SDK"`

---

### Task 2: Store columns + accessors

**Files:**
- Modify: `internal/console/store.go` (ALTER list ends ~line 226; accessors near `SetAccountTier` line 808)
- Test: `internal/console/billing_test.go` (create)

**Interfaces:**
- Consumes: migration idiom at store.go:190-227 (additive `ALTER`, "duplicate column" tolerated), `SetAccountTier` style.
- Produces: `func (s *Store) SetAccountStripeIDs(accountID int64, customerID, subscriptionID string) error` and `func (s *Store) AccountStripeIDs(accountID int64) (customerID, subscriptionID string, err error)` (unknown id → `"", "", nil`, mirroring `AccountBySqid`'s soft not-found).

- [ ] **Step 1: Failing test** in new `internal/console/billing_test.go` (package `console`):

```go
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
```

- [ ] **Step 2: Run to verify failure** — undefined `SetAccountStripeIDs`.
- [ ] **Step 3: Implement.** Two lines appended to the ALTER list (after the `tier` entry, same comment style):

```go
// Stripe billing (2026-08-18 spec): cached ids of the account's Stripe
// customer and subscription. Stripe metadata (account_sqid) is the
// durable mapping — these columns are a cache the resync pass rebuilds,
// so "" simply means "no Stripe contact yet or cache not yet rebuilt".
`ALTER TABLE accounts ADD COLUMN stripe_customer_id TEXT NOT NULL DEFAULT '';`,
`ALTER TABLE accounts ADD COLUMN stripe_subscription_id TEXT NOT NULL DEFAULT '';`,
```

Accessors next to `SetAccountTier`: `UPDATE accounts SET stripe_customer_id = ?, stripe_subscription_id = ? WHERE id = ?` (unmatched id = silent no-op, like `SetAccountTier`); the reader is a single-row `QueryRow` treating `sql.ErrNoRows` as `"", "", nil`.

- [ ] **Step 4: Run to verify pass**, then full gate.
- [ ] **Step 5: Commit** — `git commit -m "billing: accounts carry cached stripe customer/subscription ids"`

---

### Task 3: Env gating, billing section, upgrade + portal doors

**Files:**
- Modify: `internal/console/server.go` (Config ~line 426-521; `NewServer`; registrations near line 718; `page` struct)
- Create: `internal/console/billing.go`
- Modify: `internal/console/templates/account_settings.html`
- Modify: `cmd/console/main.go` (`serve()` line 208+, Config literal, goroutine starts ~line 273)
- Test: `internal/console/billing_test.go`

**Interfaces:**
- Consumes: `newStripeClient` (Task 1), `AccountStripeIDs` (Task 2), `s.owner(w, r) (addr, raw string, acct *Account, ok bool)` (server.go:1307), `s.account(...)` (server.go:1267), `requireFreshAuth(w, r, addr, raw) bool` (stepup.go:249, call LAST), `s.store.AccountTiers() (map[string]string, error)`, `s.store.AppsIn(acctID) ([]string, error)`, `s.setFlash(w, kind, msg)`, `s.accountPage(...)`, `page.IsOwner()` (method, server.go:1035), `RoleOwner`.
- Produces: `Config.StripeKey`, `Config.StripePriceHosted`; `Server.stripe *stripeClient` (nil = off); `func (s *Server) billingInfo(acct *Account) (*billingView, error)`; page field `Billing *billingView`; handlers `handleBillingUpgrade`, `handleBillingPortal`; template block `Billing` section inside `account_settings`. Task 5 relies on `s.stripe` and Config fields.

`billingView`:

```go
// billingView is the settings page's owner-only Billing section. It is
// built from local state only — rendering never calls Stripe (spec:
// "no non-billing page ever waits on Stripe", and this page only waits
// on it inside its POST doors).
type billingView struct {
	TierWord    string // "Free pool", "Try", "Hosted", "Fleet", "Dedicated"
	Apps        int    // len(AppsIn), the count quantity true-up uses
	Monthly     string // "$3" for hosted (max(1,apps)×1), "$0" otherwise
	CanUpgrade  bool   // tier ∈ {"", "pool", "try"}
	HasCustomer bool   // stripe_customer_id != "" → Manage billing button
}
```

- [ ] **Step 1: Failing tests** in `billing_test.go`. Model the door mechanics on `deletion_test.go` (same owner + CSRF + fresh-auth gauntlet) and use `signInPaul(t, fx)` (server_test.go:426) for sessions. Enable billing in a test with:

```go
func enableBilling(t *testing.T, fx *consoleFixture) *fakeStripe {
	f := newFakeStripe(t)
	fx.srv.stripe = newStripeClient("sk_test_123", f.srv.URL)
	fx.srv.cfg.StripePriceHosted = "price_hosted"
	return f
}
```

```go
func TestBillingHiddenWhenUnconfigured(t *testing.T)
// stripe nil (default fixture): settings HTML contains no "Billing";
// GET+POST /a/{sqid}/billing/upgrade and /billing/portal return 404 with
// bodies byte-identical to GET /a/{sqid}/no-such-path (compare bytes).

func TestBillingSectionRenders(t *testing.T)
// enableBilling; owner GET settings: shows "Billing", app count 1 (kass),
// "$0", an Upgrade form posting to {{.Base}}/billing/upgrade, no Manage
// (no customer id). After SetAccountStripeIDs(...,"cus_1","sub_1") +
// SetAccountTier(hosted): "$1", Manage form present, Upgrade absent.

func TestBillingUpgradeDoor(t *testing.T)
// enableBilling; owner POSTs upgrade with csrf → 303 whose Location is the
// fake's /pay/cs_1 URL; the recorded form has quantity=1, price=
// price_hosted, client_reference_id=fixture sqid, automatic_tax[enabled]=
// true, customer_email=paul@keymail.dev, success_url ending
// "/settings?session_id={CHECKOUT_SESSION_ID}".

func TestBillingUpgradeRefusedWhenCovered(t *testing.T)
// tier hosted → POST upgrade → 303 back to settings, no checkout form
// recorded; same for fleet.

func TestBillingUpgradeStripeDown(t *testing.T)
// f.failWith = 500 → 303 back to settings (flash, not a 5xx page).

func TestBillingPortalDoor(t *testing.T)
// with cus_1 stored: POST portal → 303 to the fake's /portal URL and the
// recorded form has customer=cus_1 and return_url = settings URL.
// Without a customer id: 303 back to settings, nothing recorded.

func TestBillingDoorsCSRF(t *testing.T)
// signed-in owner, wrong csrf → 403, nothing recorded.
```

- [ ] **Step 2: Run to verify failure.**
- [ ] **Step 3: Implement.**

`server.go` Config additions (with doc comments naming the env vars):

```go
// StripeKey and StripePriceHosted switch billing on together —
// STRIPE_SECRET_KEY / STRIPE_PRICE_HOSTED. Both empty is a legal
// deployment (tito, self-hosted): no billing UI, no passes, billing
// doors 404 byte-identically.
StripeKey         string
StripePriceHosted string
```

In `NewServer`, after the existing field wiring: `if cfg.StripeKey != "" && cfg.StripePriceHosted != "" { s.stripe = newStripeClient(cfg.StripeKey, "https://api.stripe.com") }` — plus the `stripe *stripeClient` field on `Server`.

Registrations next to line 718 (bare, method-first — same reasoning comment as `/fleet/economics/tier` at server.go:696):

```go
s.mux.HandleFunc("/a/{sqid}/billing/upgrade", s.handleBillingUpgrade)
s.mux.HandleFunc("/a/{sqid}/billing/portal", s.handleBillingPortal)
```

`billing.go` — the doors. Shared preamble, in this exact order:

```go
func (s *Server) handleBillingUpgrade(w http.ResponseWriter, r *http.Request) {
	if s.stripe == nil { // before anything: unconfigured is indistinguishable from unknown
		http.NotFound(w, r)
		return
	}
	if r.Method != http.MethodPost {
		http.NotFound(w, r)
		return
	}
	addr, raw, acct, ok := s.owner(w, r)
	if !ok {
		return
	}
	if subtle.ConstantTimeCompare([]byte(r.FormValue("csrf")), []byte(raw)) != 1 {
		s.renderMessage(w, r, http.StatusForbidden, "Refused", "Cross-site request blocked.")
		return
	}
	if !s.requireFreshAuth(w, r, addr, raw) {
		return
	}
	settings := "/a/" + url.PathEscape(acct.Sqid) + "/settings"
	back := func(kind, msg string) {
		if msg != "" {
			s.setFlash(w, kind, msg)
		}
		http.Redirect(w, r, settings, http.StatusSeeOther)
	}
	tiers, err := s.store.AccountTiers()
	if err != nil {
		back("err", "Could not read the account. Please try again.")
		return
	}
	switch tiers[acct.Sqid] {
	case "", "pool", "try": // upgradeable
	default:
		back("err", "This account's plan already covers its apps.")
		return
	}
	apps, err := s.store.AppsIn(acct.ID)
	if err != nil {
		back("err", "Could not read your apps. Please try again.")
		return
	}
	custID, _, err := s.store.AccountStripeIDs(acct.ID)
	if err != nil {
		back("err", "Could not read the account. Please try again.")
		return
	}
	p := checkoutParams{
		Price:      s.cfg.StripePriceHosted,
		Quantity:   strconv.Itoa(max(1, len(apps))),
		Sqid:       acct.Sqid,
		Customer:   custID,
		SuccessURL: s.cfg.Origin + settings + "?session_id={CHECKOUT_SESSION_ID}",
		CancelURL:  s.cfg.Origin + settings,
	}
	if custID == "" {
		p.CustomerEmail = addr
	}
	dest, err := s.stripe.CreateCheckoutSession(r.Context(), p)
	if err != nil {
		log.Printf("console: billing upgrade %s: %v", acct.Sqid, err)
		back("err", "Stripe is unreachable right now. Please try again shortly.")
		return
	}
	http.Redirect(w, r, dest, http.StatusSeeOther)
}
```

`handleBillingPortal`: identical preamble; requires `custID != ""` (else `back("err", "No billing on file for this account yet.")`); `s.stripe.CreatePortalSession(r.Context(), custID, s.cfg.Origin+settings)` → 303 to the returned URL, same unreachable fallback.

`billingInfo` builder (also `billing.go`): reads `AccountTiers()`, `AppsIn`, `AccountStripeIDs`; tier words: `""`/`"pool"`→"Free pool", `"try"`→"Try", `"hosted"`→"Hosted", `"fleet"`→"Fleet", `"dedicated"`→"Dedicated"; `Monthly` = `fmt.Sprintf("$%d", max(1, apps))` when hosted else `"$0"`.

`handleAccountSettings` (server.go:1934): after the existing `HasApps` logic, `if s.stripe != nil { p.Billing, err = s.billingInfo(acct); … }` (error → the same "Could not read" message path). Add `Billing *billingView` to the `page` struct.

Template — insert between Identity and the delete section:

```html
{{if and .IsOwner .Billing}}
<h2>Billing</h2>
<div class="tablewrap">
<table>
  <tr><th>Plan</th><th>Apps</th><th>Monthly</th></tr>
  <tr><td>{{.Billing.TierWord}}</td><td>{{.Billing.Apps}}</td><td>{{.Billing.Monthly}}</td></tr>
</table>
</div>
<p class="small">Hosted is $1 per app per month, billed monthly in advance.
  The $0.004 per instance-hour part of the price is not charged yet.</p>
{{if .Billing.CanUpgrade}}
<form class="signin" method="post" action="{{.Base}}/billing/upgrade">
  <input type="hidden" name="csrf" value="{{.CSRF}}">
  <button type="submit">Upgrade to Hosted</button>
</form>
{{end}}
{{if .Billing.HasCustomer}}
<form class="signin" method="post" action="{{.Base}}/billing/portal">
  <input type="hidden" name="csrf" value="{{.CSRF}}">
  <button type="submit">Manage billing</button>
</form>
{{end}}
{{end}}
```

`cmd/console/main.go` in `serve()`, before the Config literal:

```go
stripeKey, stripePrice := os.Getenv("STRIPE_SECRET_KEY"), os.Getenv("STRIPE_PRICE_HOSTED")
if (stripeKey == "") != (stripePrice == "") {
	log.Fatal("console: STRIPE_SECRET_KEY and STRIPE_PRICE_HOSTED must be set together")
}
if stripeKey == "" {
	log.Print("console: STRIPE_SECRET_KEY unset — billing disabled")
}
```

then `StripeKey: stripeKey, StripePriceHosted: stripePrice,` in the literal. (The pass goroutine start belongs to Task 5.)

- [ ] **Step 4: Run to verify pass**, full gate.
- [ ] **Step 5: Commit** — `git commit -m "billing: env-gated billing section with Checkout and portal doors"`

---

### Task 4: Sync-on-return

**Files:**
- Modify: `internal/console/billing.go`, `internal/console/server.go` (`handleAccountSettings`)
- Test: `internal/console/billing_test.go`

**Interfaces:**
- Consumes: `GetCheckoutSession` (Task 1), `SetAccountStripeIDs` (Task 2), `SetAccountTier`, `RoleOwner`.
- Produces: `func (s *Server) billingSyncReturn(w http.ResponseWriter, r *http.Request, acct *Account, sessionID string)` and the shared promote rule `func (s *Server) promoteHosted(acctID int64, sqid string, tiers map[string]string) error` (no-op unless tier ∈ {"", "pool", "try"}) — Task 5's pass reuses `promoteHosted`.

- [ ] **Step 1: Failing tests:**

```go
func TestBillingSyncReturn(t *testing.T)
// enableBilling; seed f.sessions["cs_ok"] = map[string]any{"id":"cs_ok",
// "status":"complete","client_reference_id":fx.sqid,"customer":"cus_9",
// "subscription":"sub_9"}. Owner GETs settings?session_id=cs_ok → 303 to
// bare settings (session_id stripped); tier now "hosted"; stored ids
// cus_9/sub_9; following the redirect shows a flash mentioning Hosted.
// GET the same URL again → 303 again, state unchanged (idempotent).

func TestBillingSyncReturnWrongAccount(t *testing.T)
// session's client_reference_id = "zzz" ≠ fx.sqid → 303, tier unchanged,
// ids unchanged.

func TestBillingSyncReturnIncomplete(t *testing.T)
// status "open" → no state change. Session id unknown to the fake
// (Stripe 404) → no state change, still a clean 303 (errors are logged,
// never rendered).

func TestBillingSyncReturnKeepsManualTier(t *testing.T)
// tier pre-set to "fleet" → complete session stores ids but tier stays
// "fleet" (promoteHosted's rule).
```

- [ ] **Step 2: Run to verify failure.**
- [ ] **Step 3: Implement.** In `handleAccountSettings`, immediately after the `s.account` gate:

```go
if sid := r.URL.Query().Get("session_id"); sid != "" {
	if s.stripe != nil && role == RoleOwner {
		s.billingSyncReturn(w, r, acct, sid)
	}
	// Always strip the parameter: the bare URL is the bookmarkable page,
	// and a replayed link re-verifies rather than re-renders stale state.
	http.Redirect(w, r, "/a/"+url.PathEscape(acct.Sqid)+"/settings", http.StatusSeeOther)
	return
}
```

```go
// billingSyncReturn is the instant half of the no-webhook design: the
// member just came back from Checkout, so ask Stripe about that one
// session and converge. Every failure is a log line and a no-op — the
// resync pass will catch anything missed here.
func (s *Server) billingSyncReturn(w http.ResponseWriter, r *http.Request, acct *Account, sessionID string) {
	sess, err := s.stripe.GetCheckoutSession(r.Context(), sessionID)
	if err != nil {
		log.Printf("console: billing return %s: %v", acct.Sqid, err)
		return
	}
	if sess.ClientReferenceID != acct.Sqid || sess.Status != "complete" || sess.Subscription == "" {
		return
	}
	if err := s.store.SetAccountStripeIDs(acct.ID, sess.Customer, sess.Subscription); err != nil {
		log.Printf("console: billing return %s: store ids: %v", acct.Sqid, err)
		return
	}
	tiers, err := s.store.AccountTiers()
	if err != nil {
		log.Printf("console: billing return %s: tiers: %v", acct.Sqid, err)
		return
	}
	if err := s.promoteHosted(acct.ID, acct.Sqid, tiers); err != nil {
		log.Printf("console: billing return %s: promote: %v", acct.Sqid, err)
		return
	}
	s.setFlash(w, "ok", "Welcome to Hosted — this account's apps are now on the paid plan.")
}

// promoteHosted applies the one promotion rule both the return path and
// the resync pass share: hosted is only ever set over ""/pool/try. A
// hand-set fleet or dedicated tier out-ranks a subscription and is never
// overwritten here (the resync pass logs that mismatch).
func (s *Server) promoteHosted(acctID int64, sqid string, tiers map[string]string) error {
	switch tiers[sqid] {
	case "", "pool", "try":
		return s.store.SetAccountTier(acctID, "hosted")
	}
	return nil
}
```

- [ ] **Step 4: Run to verify pass**, full gate.
- [ ] **Step 5: Commit** — `git commit -m "billing: checkout sync-on-return promotes instantly, idempotently"`

---

### Task 5: Resync + true-up pass, deletion cancel, spec truth-up

*[Superseded during implementation: metadata-less live subscriptions are
LOGGED, never auto-cancelled — see the spec's Metadata-less strays rule and
commit bc3bd8a. The code below predates that ruling.]*

**Files:**
- Create: `internal/console/stripepass.go`
- Test: `internal/console/stripepass_test.go`
- Modify: `cmd/console/main.go` (start the pass), the `handleDeleteAccount` handler (registered at server.go:766 — follow it to its definition), `docs/superpowers/specs/2026-08-18-carloku-stripe-billing-design.md` (true-up wording)

**Interfaces:**
- Consumes: `ListSubscriptions`/`SetSubscriptionQuantity`/`CancelSubscription`/`stripeLive`/`stripeLapsed` (Task 1), `SetAccountStripeIDs`/`AccountStripeIDs` (Task 2), `promoteHosted` (Task 4), `AccountBySqid` (nil,nil = no account), `AccountTiers`, `AppsIn`, `SetAccountTier`.
- Produces: `func (s *Server) StartStripePass(ctx context.Context)` (called from `cmd/console/main.go` `serve()` beside `StartEconomicsPass`, main.go:273) and `func (s *Server) stripePass(ctx context.Context, now time.Time) error` (tests call this directly).

**Correctness note that must survive implementation:** converge per *account*, not per subscription. Build the per-account live/lapsed buckets first; an account with any live subscription is hosted-shaped even if old canceled subscriptions are also in the listing (the resubscribe case) — demote **only** when an account has lapsed subscriptions, no live ones, and current tier `hosted`.

- [ ] **Step 1: Failing tests** — each seeds `f.subs` with `fakeSub(...)`, arranges tiers, then `fx.srv.stripePass(context.Background(), time.Now())`:

```go
func TestStripePassPromotes(t *testing.T)       // live sub (active, sqid=fixture) + tier "" → hosted; ids cached; a second run makes no further writes (assert by clearing f.forms and checking no quantity call when quantity already right)
func TestStripePassPastDueKeepsHosted(t *testing.T) // status past_due, tier hosted → stays hosted (grace)
func TestStripePassDemotes(t *testing.T)        // only canceled sub, tier hosted → tier "" ; tier fleet → untouched; tier "" → untouched
func TestStripePassResubscribeNoDemote(t *testing.T) // canceled sub + newer active sub, tier hosted → stays hosted
func TestStripePassNeverStompsFleet(t *testing.T)    // active sub, tier fleet → tier still fleet (mismatch logged, not asserted)
func TestStripePassGhostCancelled(t *testing.T) // active sub with sqid "zzz" (no account) and active sub with no metadata → both ids in f.cancelled; canceled strays NOT re-cancelled
func TestStripePassDuplicateKeepsOldest(t *testing.T) // two active subs same sqid, Created 100 and 200 → neither cancelled, ids cached from the older, quantity true-up only against the older
func TestStripePassTruesUpQuantity(t *testing.T) // active sub quantity 3, one app → one POST to /v1/subscription_items/si_1 with quantity=1&proration_behavior=none; run again with quantity already 1 in f.subs → no further quantity POST
func TestStripePassSkipsUnconfigured(t *testing.T) // fx without enableBilling: stripePass returns nil, no panic
func TestStripePassStripeDown(t *testing.T)     // f.failWith=500 → returns nil (degrades), no state change
func TestDeleteAccountCancelsSubscription(t *testing.T) // model on deletion_test.go's happy path; store ids first; after the delete POST, f.cancelled contains sub id
```

- [ ] **Step 2: Run to verify failure.**
- [ ] **Step 3: Implement `stripepass.go`:**

```go
// stripepass.go: the convergence half of the no-webhook billing design.
// Stripe is the truth for the hosted tier; this pass makes the console
// agree with it — promotion, demotion (the ONLY demotion path), id-cache
// rebuild after a DB restore, quantity true-up, ghost cancellation. Like
// the economics pass, it degrades by logging: Stripe being down changes
// nothing locally.
const stripePassInterval = 15 * time.Minute

func (s *Server) StartStripePass(ctx context.Context) {
	if s.stripe == nil {
		return
	}
	// Mirrors StartEconomicsPass (economicspass.go:38): run once
	// immediately, then on the ticker; started from main, never NewServer.
	t := time.NewTicker(stripePassInterval)
	defer t.Stop()
	if err := s.stripePass(ctx, time.Now()); err != nil {
		log.Printf("console: stripe pass: %v", err)
	}
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-t.C:
			if err := s.stripePass(ctx, now); err != nil {
				log.Printf("console: stripe pass: %v", err)
			}
		}
	}
}

func (s *Server) stripePass(ctx context.Context, now time.Time) error {
	if s.stripe == nil {
		return nil
	}
	subs, err := s.stripe.ListSubscriptions(ctx)
	if err != nil {
		log.Printf("console: stripe pass: list: %v", err)
		return nil
	}
	tiers, err := s.store.AccountTiers()
	if err != nil {
		log.Printf("console: stripe pass: tiers: %v", err)
		return nil
	}
	type buckets struct{ live, lapsed []stripeSubscription }
	byAcct := map[string]*buckets{}
	for _, sub := range subs {
		if !stripeLive(sub.Status) && !stripeLapsed(sub.Status) {
			continue // incomplete (abandoned checkout), paused, unknown: not ours to act on
		}
		if sub.AccountSqid == "" {
			if stripeLive(sub.Status) {
				// A live subscription we cannot attribute is money taken
				// for nothing we can deliver — cancel it, loudly.
				log.Printf("console: stripe pass: cancelling stray subscription %s (no account_sqid)", sub.ID)
				if err := s.stripe.CancelSubscription(ctx, sub.ID); err != nil {
					log.Printf("console: stripe pass: cancel stray %s: %v", sub.ID, err)
				}
			}
			continue
		}
		b := byAcct[sub.AccountSqid]
		if b == nil {
			b = &buckets{}
			byAcct[sub.AccountSqid] = b
		}
		if stripeLive(sub.Status) {
			b.live = append(b.live, sub)
		} else {
			b.lapsed = append(b.lapsed, sub)
		}
	}
	for sqid, b := range byAcct {
		acct, err := s.store.AccountBySqid(sqid)
		if err != nil {
			log.Printf("console: stripe pass: account %s: %v", sqid, err)
			continue
		}
		if acct == nil {
			for _, sub := range b.live { // ghost: deleted account still paying
				log.Printf("console: stripe pass: cancelling subscription %s for missing account %s", sub.ID, sqid)
				if err := s.stripe.CancelSubscription(ctx, sub.ID); err != nil {
					log.Printf("console: stripe pass: cancel ghost %s: %v", sub.ID, err)
				}
			}
			continue
		}
		if len(b.live) == 0 {
			// Lapsed only. Demote hosted back to the pool; a hand-set
			// tier or an already-pooled account is left alone. Demotion
			// deletes nothing — apps keep running under pool rules.
			if len(b.lapsed) > 0 && tiers[sqid] == "hosted" {
				log.Printf("console: stripe pass: %s subscription lapsed, back to pool", sqid)
				if err := s.store.SetAccountTier(acct.ID, ""); err != nil {
					log.Printf("console: stripe pass: demote %s: %v", sqid, err)
				}
			}
			continue
		}
		sort.Slice(b.live, func(i, j int) bool { return b.live[i].Created < b.live[j].Created })
		keep := b.live[0]
		for _, dup := range b.live[1:] {
			// Never auto-cancel a paid subscription that might be intent.
			log.Printf("console: stripe pass: %s has duplicate live subscription %s (keeping %s) — operator attention", sqid, dup.ID, keep.ID)
		}
		switch tiers[sqid] {
		case "fleet", "dedicated":
			log.Printf("console: stripe pass: %s pays a subscription but is tiered %s — operator attention", sqid, tiers[sqid])
		default:
			if err := s.promoteHosted(acct.ID, sqid, tiers); err != nil {
				log.Printf("console: stripe pass: promote %s: %v", sqid, err)
			}
		}
		if c0, s0, err := s.store.AccountStripeIDs(acct.ID); err == nil && (c0 != keep.Customer || s0 != keep.ID) {
			if err := s.store.SetAccountStripeIDs(acct.ID, keep.Customer, keep.ID); err != nil {
				log.Printf("console: stripe pass: cache ids %s: %v", sqid, err)
			}
		}
		if keep.ItemID != "" {
			apps, err := s.store.AppsIn(acct.ID)
			if err != nil {
				log.Printf("console: stripe pass: apps %s: %v", sqid, err)
				continue
			}
			if q := int64(max(1, len(apps))); q != keep.Quantity {
				log.Printf("console: stripe pass: %s quantity %d -> %d", sqid, keep.Quantity, q)
				if err := s.stripe.SetSubscriptionQuantity(ctx, keep.ItemID, q); err != nil {
					log.Printf("console: stripe pass: true-up %s: %v", sqid, err)
				}
			}
		}
	}
	return nil
}
```

`cmd/console/main.go` `serve()`, beside `go srv.StartEconomicsPass(...)` (line 273): `go srv.StartStripePass(context.Background())`.

Deletion hook — in `handleDeleteAccount`, just before the reap succeeds/after validation (read the handler first; place the cancel where the deletion is already certain):

```go
if s.stripe != nil {
	if _, subID, err := s.store.AccountStripeIDs(acct.ID); err == nil && subID != "" {
		// Best effort: the resync pass's ghost rule is the backstop.
		if err := s.stripe.CancelSubscription(r.Context(), subID); err != nil {
			log.Printf("console: account delete %s: cancel subscription %s: %v", acct.Sqid, subID, err)
		}
	}
}
```

Spec truth-up (same commit): in the spec's "True-up pass (daily)" section, retitle to "True-up (rides the resync pass)" and state that quantity converges every resync tick, written only when it differs — strictly tighter than daily, no extra API calls (the resync listing already carries item ids and quantities).

- [ ] **Step 4: Run to verify pass**, full gate (`go build ./... && go vet ./... && go test ./... -count=1`, gofmt).
- [ ] **Step 5: Commit** — `git commit -m "billing: resync pass converges tiers from Stripe, carries true-up"`

---

## Deploy notes (for the session, not a task)

Flagship console only: Paul's dashboard checklist is in the spec ("Rollout checklist"). Test-mode keys first — **ask Paul for `STRIPE_SECRET_KEY` (restricted) and `STRIPE_PRICE_HOSTED` when the branch is merged**; land them via the established console env mechanism, roll the console with `roll-console.sh <pristine-checkout>`, run the spec's manual test-mode pass, then swap to live keys. Tito: nothing to do.
