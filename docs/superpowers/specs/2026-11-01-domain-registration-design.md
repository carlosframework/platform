# Domain registration: buy a domain and have it just work

Status: revision 5, APPROVED by Paul 2026-11-21 ("Approved"): transfers
in (§12, R13-R16), builder check T1-T7 folded in (§12.9). Revision 4, APPROVED by Paul 2026-11-03 ("go ahead"): domains
move to the account level (§11, R9-R12). Revision 3 was APPROVED by Paul 2026-11-01
("Go"); Plan 1 built on it (20c867c). Where §11 and an earlier section
disagree, §11 wins. Builder check round 1 folded in (§10); R8 added.
Branch `design-domains-account`.
Review budget: at most three cross-model rounds (AGENTS.md stopping rules);
the builder check below is round 1.

Builds on: the custom-domain attach door (#82, #151,
`2026-08-27-managed-custom-domains-design.md`), latency steering
(`2026-08-20-multi-region-ingress-design.md` Part 4, `internal/steering`),
durable DNS records (`internal/dnsrec`, tenant email spec §7) and the
provider-neutral billing seam (`internal/billing`,
`2026-10-20-plans-caps-packs-design.md` §10).

## 1. What this is for

Paul, 2026-11-01, after comparing registrars: Carloku customers should be
able to buy a domain from the console or the command line, and "the domain
should just start working for whatever app they're hooking it up to
immediately". They should only ever see the Carloku name, never a
registrar's or a DNS host's. And a customer who wants to leave should be
able to take the domain with them "easily", with DNSimple recommended as
where to take it.

Today a customer buys a domain somewhere else, points its DNS at us by
hand, and waits for `carlos domains list` to read `live`. Every step of
that is a place to get it wrong (`pending-dns`, `misdirected`).

## 2. Goals, non-goals, anti-goals

Goals:
1. One action, in the console or `carlos`, takes a domain name and an app
   and ends with the domain serving that app over HTTPS.
2. The customer pays a one-off charge at the moment they buy, separate
   from their plan.
3. Each domain has an auto-renew flag. With it on, Carloku charges the
   card on file and renews before expiry.
4. The domain's nameservers carry the Carloku name, never `awsdns`.
5. Visitors to a bought domain get the same latency steering and failover
   as every other steered Carloku host.
6. A customer can take the domain to another registrar, with its records,
   from one button or command, without contacting support.
7. A customer can add, change and remove their own records on a bought
   domain (R8), so it can receive email and pass site verification.

Non-goals (v1):
- Transfers into Carloku from another registrar. Paul: "moving would be
  fine, but it's not a priority". A later revision.
- Premium domains (registry-priced names). Refused at the check step.
- DNSSEC. Route 53 can sign zones, but it adds a KMS key and a DS record
  at the registrar to every purchase and every transfer out. Later.
- Fixed apex IPs for customers on their own DNS (Global Accelerator).
  Discussed and set aside on 2026-11-01; the setting in §5.4 leaves room.
- Reselling DNS hosting on its own, without a registration.

Anti-goals (failure even if it technically works):
- A customer who cannot get their domain out without asking us.
- Carloku paying a registry for a domain the customer has not paid for.
- A domain that renews at the registrar when the customer has not paid
  for the renewal (or the reverse: paid, but not renewed).
- A registrar or DNS host name visible anywhere the customer looks: the
  nameservers, the console, the CLI, emails.
- Platform core code that only works on AWS or only with Openprovider.

## 3. Rulings so far (Paul, 2026-10-31 and 2026-11-01)

R1. Registrar: Openprovider, on a membership plan (domains at cost).
    DNSimple stays the platform's ACME DNS-01 backend, untouched, and could
    be a second registrar adapter later.
R2. DNS: Route 53 hosted zones on one reusable delegation set, with
    white-label nameserver names, so customers only see the Carloku name.
R3. Apex routing: steering's latency records with their health checks,
    written into each bought zone. Not Global Accelerator, not DNSimple
    ALIAS.
R4. Payment: a separate one-off charge when the customer buys.
R5. Renewal: automatic, governed by a per-domain flag.
R6. Leaving: easy, self-serve; recommend DNSimple.
R7. Transfers in: allowed later, not a priority.
R8. Customer records: in v1. Customers manage their own records on names
    the platform does not manage (2026-11-01, "Seems reasonable").

## 4. What the customer sees

### 4.1 Buying

Command line (exact verbs and flags are the builder's, within the
existing `carlos domains` family):

    carlos domains check shop.example
    carlos domains buy shop.example --app shop

Console: a "Buy a domain" action beside "Add a domain" on the app's
Domains tab, with a name search, the price, and a confirm step.

Sequence:
1. **Check.** Availability and price for the name. Premium names and TLDs
   outside the operator's list (§6.2) are refused here, with the reason.
2. **Contact details.** On an account's first purchase, the registrant's
   name, postal address, email and phone. The customer is the registrant
   (§4.4). Later purchases reuse them; the customer can edit them.
3. **Confirm and pay.** The price, in the account's currency with VAT as
   the billing seam already handles it, and an explicit confirm. In the
   console this is a payment page that handles card authentication (SCA).
   From the CLI it charges the card on file, or prints a link to finish in
   the browser when the card needs authentication or there is none.
4. **Register and wire up** (§5.1). The CLI waits and shows progress; the
   console shows the same steps live.
5. **Done** when the existing status reads `live`: DNS points and a
   certificate covers the name. Expected: one to five minutes. A brand-new
   domain has nothing cached anywhere, so there is no propagation wait
   beyond the registry publishing its nameservers.

`www.<domain>` is wired to the same app by default.

A purchase needs a paid plan, the same rule as attaching a custom domain
today (plans Plan 3a: custom domains are paid-only).

### 4.2 Renewal

- Every registration has an auto-renew flag, on by default (my call),
  switchable in the console and the CLI.
- With it on, Carloku charges the card on file 30 days before expiry (my
  call) and renews at the registrar only once the charge succeeds.
- The renewal price is the catalog's renewal price for that TLD and
  currency at the time of charging (§6.2). The owner is emailed the
  price at least 14 days before the charge (45 days before expiry), so a
  price change is never a surprise (my call, §10 B3). A
  failed charge retries and emails the owner; the domain is not renewed
  until it is paid.
- With it off, the owner gets reminder emails at 30, 7 and 1 days before
  expiry (my call) and can renew by hand.
- At expiry with no renewal, Carloku does nothing to the zone or the
  claim. What the domain does now is the registry's and registrar's
  lifecycle (grace, then redemption, then release). Carloku emails at
  expiry and during grace. Once the registrar reports the domain gone, the
  zone and the claim are removed.

### 4.3 Taking the domain away

One button or command:
- unlocks the domain at the registrar and shows the transfer (EPP) code,
- offers the zone as a standard zone file, and
- says, in reviewed copy, that DNSimple is a good place to take it, with a
  link and the short steps, and that it can import the zone file.

The zone file cannot carry steering: latency records, health checks and
Route 53 ALIAS records have no standard zone-file form. The export
therefore writes the managed records the way the attach door already
tells customers on their own DNS to set them up (`internal/console/view.go`
guidance): the apex as A records to the current edges, `www` as a CNAME to
the steering host, plus every non-managed record unchanged. After a move
the domain is an ordinary custom domain on Carloku, exactly as if it had
been bought elsewhere. The DNSimple copy adds that DNSimple's ALIAS record
pointed at the steering host keeps latency routing for the apex (my call,
§10 B4).

The zone keeps answering on Carloku's nameservers until the registrar
reports the transfer complete and the domain's nameservers no longer name
ours, then it is deleted. A customer leaving Carloku altogether is told to
change their records before their apps go, or the domain will point at
nothing.

The registry's 60-day lock after a registration or transfer is shown
plainly, with the date it lifts, instead of failing at the registrar.

Deleting a Carloku account that still holds registrations is refused up
front, naming the domains, until each is transferred out or released (my
call: a paid-for domain is the customer's property, and silently dropping
it is the anti-goal in §2).

### 4.4 Ownership and privacy

The registrant is the customer, with their own contact details, so the
domain is theirs in the registry's records. Public WHOIS shows the
registrar's privacy or redaction, never the customer's details.
Registrant email verification (an ICANN rule the registrar enforces) is
surfaced in the console and the CLI as an action the customer must take,
with the deadline.

## 5. How it works

### 5.1 The purchase sequence

The order is chosen so no failure leaves money, a registration and a zone
out of step in a way nobody notices:

1. Check availability and price at the registrar. Check the operator's
   prepaid registrar balance covers it; refuse up front if not, and alert
   the operator (§6.3). Check the fleet's claims for the domain and `www`:
   if another account or app holds a claim on either, refuse up front,
   before any payment, with the attach door's own neutral refusal, and
   report it to the operator (my call, §10 B2). Buying never evicts a
   claim; an operator releases a stale one by hand.
2. **Authorise** the payment, capture later (my call: authorise-then-
   capture, so a registration that fails cancels an authorisation instead
   of issuing a refund).
3. Create the hosted zone on the delegation set and write the managed
   records (§5.3).
4. Register the domain at the registrar, naming the white-label
   nameservers, the registrant handle and registrar-side auto-renew OFF
   (§5.5).
5. On success: capture the payment, record the registration, and call the
   existing attach (`internal/console/domainattach.go`) for the domain and
   `www`, naming the app. From here the existing path does the rest: the
   claim reaches the boxes, the status moves through `issuing-cert` to
   `live`, and the certificate warm (#386) orders the certificate as soon
   as DNS points.
6. On registrar failure: cancel the authorisation and delete the zone.
   On an ambiguous registrar answer (timeout), do NOT cancel: record the
   purchase as pending and reconcile it against the registrar before
   either capturing or cancelling (the builder decides the mechanism; the
   rule is that an ambiguous answer is never read as a failure). The
   reconcile must settle well inside the card authorisation's lifetime
   (days for cards); the plan states the bound.

   Implementation note (Plan 1): `registering` has a 24 h deadline from
   the first Register attempt. Before it, retry with backoff and Lookup
   first each time; alert the operator once at 1 h unresolved. At the
   deadline, if Lookup still does not find the domain in our account,
   cancel the authorisation, delete the zone, mark the purchase `failed`
   with reason `unconfirmed`, and alert the operator. A registration that
   appears after 24 h is ours unpaid; the loss is bounded by one
   registration fee, the operator is alerted, and Plan 2's daily
   reconcile catches it.
7. If the registration succeeded but the capture then fails (an expired
   or revoked authorisation), Carloku keeps the registration, marks it
   unpaid, turns auto-renew off, emails the owner a payment link and
   alerts the operator. The domain is not withheld from the customer; the
   loss is bounded by one registration fee (my call, §10 B1).

Renewal is a different shape, because the domain already exists: charge
in full (no separate authorisation), then renew, then record. A definite
registrar failure refunds the charge; an ambiguous renew is reconciled,
never retried blind (my call, §10 B1).

### 5.2 Branded nameservers (operator setup, once per deployment)

AWS's documented white-label procedure, done once by the operator:
- a reusable delegation set,
- four names under a nameserver domain the operator chooses, each with A
  and AAAA records to the delegation set's servers,
- glue records for those names at the nameserver domain's registrar.

The nameserver domain should be separate from the console and apps
domains, so a mistake in one does not take out the other (my call; the
operator picks it). The setup is a runbook plus a `carlos` check that
verifies the glue, the A/AAAA answers and the delegation set, not
automation: it happens once.

AWS also suggests telling the large public resolvers about white-label
names when using location-based routing, so they keep sending the
client-subnet hint latency routing uses. That is an operator step in the
runbook.

### 5.3 What each bought zone holds

Created on the delegation set, so it answers from the branded servers:
- SOA and NS rewritten to the branded names (Route 53 creates them with
  `awsdns` names; AWS's procedure rewrites both).
- The apex: steering's latency A records, one per armed edge, each bound
  to that edge's existing health check (§5.4).
- `www`: an ALIAS to the apex (same zone, so Route 53 allows it).
- Any records the attach status asks for that are not covered above (for
  example a wildcard's `_acme-challenge` CNAME).
- Tenant email (#147/#148): `dnsrec` already finds the zone by parent
  suffix, so a sender identity on a bought domain gets its DKIM, MAIL FROM
  and SPF/DMARC records written automatically.

Everything above is "managed": Carloku writes it and owns it.

### 5.3a Customer records (R8)

Customers add, change and remove their own records through
`carlos domains records` and a records table on the domain's console
page. v1 types: A, AAAA, CNAME, MX, TXT, CAA (SRV if cheap). Rules:
- A customer record can never sit on a managed name and type (the apex
  A/AAAA set, `www`, NS, SOA, `_acme-challenge` names, records the tenant
  email path wrote). The door refuses those up front, naming the reason.
- A customer CNAME at the apex is refused (DNS forbids it).
- Customer records are simple routing only, with a TTL floor and ceiling
  the builder picks, and a per-zone record count cap (an operator
  setting).
- They travel unchanged in the transfer-out zone file (§4.3).
- Writes go through the zone host adapter, so they follow the same
  provider boundary as managed records.

### 5.4 Keeping the apex steered

The apex record set is a copy of the steered set for the deployment's
steering host (`edge.<apps-domain>`): same edges, same regions, same health
check IDs. Route 53 health checks are account-wide, so a new zone adds no
new checks, and failover is the health checks' job on every query; no
record is rewritten when an edge fails.

Records change only when an edge is armed or disarmed. Then every bought
zone's apex must follow. Route 53's change API allows about five requests
per second per account; the converger batches one change per zone and
paces itself, and states the time to converge N zones in its log.

Which component converges, and when (the builder decides, within these
rules):
- One writer for bought zones. Today the console writes `dnsrec` records
  and the box-side steering converger owns the steering zone and the
  health checks. Pick one owner for bought-zone apex sets and say why.
- Converge on an edge-set change, plus a slow backstop that compares and
  repairs drift. No new per-box or per-pass bucket polling: ride what is
  already read, or the #336 change index (§7.2).
- A deployment with no steering (no `CARLOS_STEERING_ZONE_ID`) writes
  plain A records to its edge IPs instead, the same alternative the attach
  guidance offers today.

Leave room for one more source of apex addresses: a deployment setting
naming fixed apex IPs (for example a Global Accelerator) that, when set,
replaces the latency set. Not built in v1; the code should not make it
hard.

### 5.5 The registrar never acts alone

Registrar-side auto-renew is OFF on every registration Carloku makes.
Carloku's own renewal (§4.2) is the only thing that renews, and only after
payment. A daily reconcile compares Carloku's record of each registration
(expiry, nameservers, lock, status) with the registrar's, and reports any
difference to the operator rather than silently "fixing" it either way.

## 6. Money and operations

### 6.1 Charging

The billing seam today models subscriptions and Checkout. Domains need
one-off charges: an authorise-and-capture for purchases and renewals, with
off-session charges against a saved card for renewals, and a browser link
when the card needs authentication. That is new surface on
`billing.Provider`, with the Stripe adapter implementing it. The console
imports only `internal/billing`.

### 6.2 Prices

An operator catalog lists the TLDs offered and the price per TLD in each
supported currency (my call: fixed catalog prices, like the plan catalog,
rather than live conversion). At the check step the registrar's current
cost must stay below the catalog price by an operator-set margin;
otherwise the TLD is refused with "not available right now" and the
operator is alerted. That protects against a registry price rise (the
.com fee rose on 2026-11-01) silently selling at a loss.

Implementation note (Plan 1): the margin guard is a per-TLD `max_cost`
in the registrar's currency, so no exchange rate is needed. A purchase
quote is refused when the registrar's cost exceeds that ceiling or its
currency differs from the ceiling's currency. The customer pays the
catalog's fixed registration price in their selected currency.

Renewals are never blocked by the margin rule. If the registrar's renewal
cost has risen above the catalog price, the renewal still goes through at
the price the owner was told, Carloku absorbs the difference, and the
operator is alerted to update the catalog. A customer's domain must not
lapse because of our pricing (my call, §10 B3).

### 6.3 Registrar balance

Openprovider debits a prepaid balance. The operator gets an alert through
the existing fleet alert path when the balance falls below a threshold,
and purchases are refused up front (§5.1 step 1) when it cannot cover one.

### 6.4 Abuse

Registration is an abuse and fraud vector (phishing names, stolen cards).
v1 limits: paid plan required, a per-account cap on purchases per day (an
operator setting), and the registrar's abuse reports routed to the
operator. Takedown policy is the operator's, outside this spec.

## 7. Constraints

### 7.1 Provider boundary

- Core: the purchase sequence, the registration record, renewal,
  transfer-out, the reconcile, the catalog, the doors. No AWS SDK, no
  Openprovider types.
- `Registrar` interface, Openprovider the first adapter (REST,
  `api.openprovider.eu/v1`, bearer token; the `/v1beta` paths retire on
  2027-06-30, so build on `/v1`). Openprovider has a sandbox; tests and the
  dev deployment use it.
- `ZoneHost` interface (create/delete zone on the branded delegation set,
  write managed records, export a zone file), Route 53 the first adapter,
  loaded through `internal/rootaws` like every other AWS client.
- Payment through `internal/billing`.
- A deployment without a registrar adapter, a zone host adapter or a
  billing provider has no buy door, and the capability block in the
  domains list answer (managed custom domains spec §2c) says so. Nothing
  else changes for it. A self-hoster without AWS can still add a zone host
  adapter for their own DNS later.

### 7.2 Request budget

- S3: zero new steady-state requests per box per day. Bought domains reach
  boxes as ordinary claims, through the existing path. Any new bucket
  object a reader polls maps to a change-index scope.
- Route 53 API: a purchase is a handful of calls; edge-set changes cost
  one change per bought zone, paced under the account rate limit; the
  backstop compare costs one read per zone per run. State the figures in
  the plan.
- Registrar API: one reconcile read per registration per day, plus the
  calls a purchase, renewal or transfer makes.

### 7.3 Copy

Every customer-facing string (console, CLI, emails, the DNSimple
recommendation) goes through copy review before it ships. No registrar or
DNS host name appears in any of it.

### 7.4 Secrets

Openprovider credentials and the zone host's write access live only where
the component that uses them runs, never in a log line (the
`billingstripe` redaction pattern).

## 8. Left to the builder

- Exact CLI verbs and flags, console layout, and table shapes.
- Which component owns bought-zone apex convergence (§5.4), with the
  reason.
- The pending-purchase reconcile mechanism (§5.1 step 6).
- How the registrant handle maps to Openprovider customers and which
  TLD-specific extra fields v1's TLD list needs.
- Plan ordering, with something Paul can see first (stopping rule 6):
  for example, buying a domain on dev against the Openprovider sandbox.

## 9. Switch-on

Who is asking: Paul, for Carloku. Switch-on: the first plan merges with
the buy door on dev (Openprovider sandbox), and flagship switches on once
the operator has the Openprovider membership, a funded balance, the
nameserver domain and the delegation set (the §5.2 runbook). Nothing
merges dormant without that date being set in the plan.

## 10. Builder check (Astra, round 1) and what it changed

Astra (gpt-6-astra) read revision 1 as the builder, findings in
`docs/superpowers/reviews/BUILDER-CHECK-FINDINGS-domain-registration.md`.
Four questions, all settled as my calls without changing what gets built:

- B1. Registration succeeds, capture fails; renewal order. Settled in
  §5.1 step 7 and the renewal paragraph after it: keep the domain, mark
  it unpaid, bounded loss; renewals charge in full first.
- B2. A name already claimed by another account. Settled in §5.1 step 1:
  refuse before payment, never evict.
- B3. Renewal price and the margin rule. Settled in §4.2 and §6.2: the
  current catalog price with notice; renewals are never blocked on
  margin.
- B4. Transfer out cannot carry steering. Settled in §4.3: the export
  uses the existing own-DNS guidance shape; the domain becomes an
  ordinary custom domain.

## 11. Revision 4: domains belong to the account (2026-11-03)

### 11.1 Why

Paul, 2026-11-03, before the first real flagship purchase: "Wouldn't
domains be better at the account level?" A bought domain is billed to the
account, renewed every year, registered to a person and transferred out by
an owner. Apps come and go; a domain should outlive one and move between
them. Plan 1 keeps each purchase record in its app's own database
(`internal/console/domainbuy.go`, `withAutoAppSQL`), so renewals (Plan 3),
the daily reconcile and transfer out would each have to sweep every app,
and a domain cannot be bought before an app exists or left parked.

Mockups Paul approved in the UX pass, wording placeholder:
`docs/superpowers/mockups/domains-account/` (`overview.html` option A,
`buy-steps.html`, `domain-page.html`). They are layout, not copy.

### 11.2 Rulings (Paul, 2026-11-03)

R9.  Domains live at the account level. A new account nav item,
     **Domains**, between Apps and Fleet.
R10. The Domains page is an overview of every domain the account uses:
     ones bought here and ones registered elsewhere and attached to its
     apps. One card per domain, its addresses inside (mockup option A).
R11. Buying is three short steps, one at a time: Name, App, Details and
     pay. Not one long page.
R12. "Registered to" is a searchable list of the account's saved contacts,
     ending with "Add a new contact". Editing a saved contact changes
     future purchases only, never a domain already registered.

### 11.3 The Domains page (R9, R10)

- **One card per registrable domain** (the public-suffix rule the code
  already uses, `golang.org/x/net/publicsuffix`). Card header: the name and
  where it is registered, "Bought here" or "Registered elsewhere".
- **Bought here:** the card also shows the renewal date, the renewal price
  and the auto-renew switch.
- **Inside each card:** every address under that domain attached to any of
  the account's apps (apex, `www`, `docs.` and so on), the app it points at,
  and the existing attach status (live, waiting for DNS, and so on). A
  bought domain with no addresses says so and offers "Point at an app".
- **Registered elsewhere** cards are derived from the apps' existing attach
  records, grouped by registrable domain. Nothing new is stored for them.
  Platform-domain addresses (the app's own `*.<apps-domain>` names) are not
  listed here.
- **Page actions:** "Buy a domain" (§11.4) and "Add a domain you own",
  which asks which app and then runs the existing attach.
- **Clicking a card** opens the domain's own page (§11.6).
- **The app's Settings → Domains** keeps its current attach and detach,
  lists only that app's addresses, links to the account's Domains page, and
  keeps "Buy a domain", which starts §11.4 with that app chosen.

### 11.4 Buying (R11, R12)

Step 1, **Name**: type a name; the catalog's TLDs come back with
availability and the yearly price. Pick one. Refusals (taken, premium,
TLD not offered, claimed elsewhere) show here, as Plan 1 already words them.

Step 2, **App**: the account's apps, plus "Not yet". Coming from an app's
settings, that app is already chosen and can still be changed (my call).

Step 3, **Details and pay**: "Registered to" (§11.5), then a summary
(domain, price, app or "not pointed at an app yet", auto-renew on), then
Pay. Currency is unchanged from Plan 1: the account's billing currency
once it has one; the contact's country only sets it on the account's
first charge (my call, builder check C1). Pay goes to the existing
payment page and then the purchase card (0c2ab2e).

"Not yet" changes §5.1 step 5: the purchase captures and records the
registration but attaches nothing. The zone holds SOA, NS and any customer
records, with no apex or `www` records until the domain is pointed at an
app (my call: no parked page in v1). Pointing it later runs the same attach
as step 5, for the apex and `www`.

The paid-plan rule (§4.1) and the daily cap (§6.4) apply to the account,
whether or not an app is chosen.

### 11.5 Saved contacts (R12)

- Contacts belong to the account. The list shows the ones used before and
  any added by hand; "Add a new contact" opens the contact fields in place
  and saves the contact for next time.
- Only owners see and use the list, since it is personal data and only
  owners buy (my call).
- **Editing a saved contact never changes a registration.** Each
  registration keeps the registrant it was bought with. At the registrar,
  an edit therefore makes a new registrant handle; it never modifies a
  handle a registration already uses (my call: the simplest way to make R12
  hold).
- Removing a saved contact removes it from the list only.
- Plan 1's "reuse the last contact" behaviour becomes "the most recently
  used saved contact is preselected" (my call).
- A management view (list, edit, remove) lives on the Domains page (my
  call; the builder places it).

### 11.6 A domain's own page

For a domain bought here, cards in this order (mockup `domain-page.html`):
1. **Addresses:** each address, its app and status; "Add address" points
   another name under the domain (for example `docs.`) at an app.
2. **Renewal:** date, price, auto-renew switch, the card it will be
   charged to and "Change card" (the billing page's existing Add a card).
3. **Registered to:** the registrant, and "Change owner". Changing the
   owner is a change of registrant at the registry: the owner confirms by
   email and transfers lock for 60 days. The page says so before the
   change. **Change owner ships with transfer out (Plan 4)**, not before;
   until then the card shows the registrant only (my call).
4. **DNS records:** the customer records of §5.3a (R8). Managed records are
   not listed; a line says the app's addresses are managed.
5. **Moving it elsewhere:** transfer out (§4.3).

For a domain registered elsewhere: Addresses, plus the DNS records to set
at the other registrar (the attach guidance already shown today). No
Renewal, Registered to or Transfer out.

### 11.7 What changes underneath

- **Registration records move to the account.** The purchase record and
  the registration it becomes are stored per account, not in an app's
  database, so renewals, the reconcile and transfer out read one list. The
  storage mechanism is the builder's.
- **Storage as built (builder's note, Plan 2a):** purchases and
  registrations already live in console.db keyed by account
  (`domain_purchases`, `domain_registrations`), so the move is a no-op:
  existing purchase rows keep their ID, state and URL. A "Not yet"
  purchase stores app `''`; under the HostClaim gate `domain_purchases`
  is `FreeWhenNoApp`, like user CLI tokens. Saved contacts live in
  `domain_saved_contacts`, keyed by account. A purchase is bound to one
  frozen contact (R12): at start it copies the saved contact's Contact,
  Version and Handle into its details, and later steps read only the
  frozen copy. A saved contact's handle is never passed to the
  registrar's ensure-contact call again. An edit bumps Version and clears
  the handle; a minted handle is written back only when Version still
  matches and the handle is still empty. Each registration stores its
  registrant (the purchase's frozen contact), which no contact edit
  changes. One-time backfills: Plan 1's single contact per account
  becomes a saved contact with the same handle (once, recorded in
  `domain_meta`, so a contact removed later never returns), and each
  registration without a registrant takes the contact of the newest
  purchase for the same account and domain. Existing purchases are not
  rewritten: one with no saved-contact ID keeps using its own frozen
  contact and handle.
- **Migration:** every existing purchase record (dev witnesses, and any
  flagship purchase made before this ships) moves to the account store
  once, idempotently, keeping its ID and state. The purchase card URLs keep
  working (a redirect is enough).
- **Deleting an app** never deletes a bought domain. Its addresses follow
  the existing Trash rules: while the app is in Trash they stay with it
  (the card shows the app as in Trash) and restoring the app keeps them;
  when the app is purged they detach and the domain shows as not pointed
  at an app (my call, builder check C2). Deleting the account is still
  refused while it holds registrations (§4.3).
- **Purge as built (Paul's ruling, 2026-11-19):** a purge leaves the
  app's addresses claimed. They stay claimed until the owner points the
  domain again: pointing a bought domain at an app first releases each
  apex or www claim of this account whose app no longer exists (not live,
  not in Trash), then attaches. A claim of an app that still exists, or of
  another account, is left to the attach refusal.
- **The chosen app goes away mid-purchase:** payment and registration are
  never held up by an app's lifecycle. The purchase finishes as a "Not
  yet" purchase: captured and recorded, nothing attached, and the purchase
  card says the domain is ready to point at an app (my call, builder check
  C3).
- **Purchases in flight** keep their app if one was chosen; the state
  machine (Plan 1) is unchanged apart from the "Not yet" case above.
- **CLI** (verbs and flags the builder's, within `carlos domains`): buy
  with `--app` optional and a saved contact or a contact file; an
  account-wide list grouped by domain; point a bought domain at an app;
  list, add, edit and remove saved contacts.
- **Permissions:** everyone on the account sees the Domains page;
  buying, auto-renew, contacts, change owner and transfer out are owners
  only, as buying is today.

### 11.8 Plan order

Revision 4 is folded into Plan 2, ahead of Plan 2's reconcile and apex
reconverge, because both read the account-level list. Plan 3 (renewals)
and Plan 4 (customer records, change owner, transfer out) build on it.
Copy for every new string goes through copy review before it ships (§7.3);
the mockups' wording is not approved copy.

### 11.9 Left to the builder

- The account-level storage and the migration mechanism.
- How "Registered elsewhere" cards are assembled from attach records, and
  how they behave when one domain's addresses sit on several apps.
- Where the saved-contacts management view sits on the Domains page.
- Exact CLI verbs and flags.

### 11.10 Builder check (Astra, revision 4)

Astra read §11 as the builder. Three questions, all settled as my calls
without changing what Paul approved:
- C1. Currency: Plan 1 keeps the account's established currency; §11.4
  now says so (the first draft wrongly said the contact's country decides).
- C2. App Trash and purge: addresses follow the app until purge (§11.7).
- C3. App deleted mid-purchase: the purchase finishes unpointed (§11.7).

## 12. Revision 5: transfers in (2026-11-21)

### 12.1 Why

Paul, 2026-11-21, after Plan 2a reached dev: "bring transfers forward so
that I can get it in to Carloku. I'd prefer that!" The first domain is his
own rushedsunlight.com, registered at eNom and expiring 2026-12-02. R7 said
transfers in come later; this revision brings them ahead of Plans 2b
(reconcile, apex reconverge, alerts) and 3 (renewals).

What rushedsunlight.com uses today (public DNS, 2026-11-21): nameservers at
DNSimple, Google Workspace mail (MX and SPF), no website. Its DNS does not
live at the registrar, so moving the registration changes nothing anyone
sees. That shapes the first slice.

### 12.2 Rulings (Paul, 2026-11-21)

R13. **Registration only.** A transfer moves the registration to Carloku and
     keeps the domain's nameservers exactly as they are. Moving a domain's
     DNS into a Carloku zone waits for customer records (Plan 4, §5.3a),
     because doing it without them would drop the customer's mail and other
     records.
R14. **Pay at submit, refund on failure.** The customer pays the transfer
     price (one year, which the registry adds to the expiry) when they
     submit. A transfer that fails or is refused is refunded in full,
     automatically. As built (§12.4, my call, builder check T2): the card is
     authorised at submit and captured when the registrar accepts the
     request; a refusal cancels the authorisation, so the customer is never
     out of pocket for a transfer that does not happen.
R15. **Entry points:** "Move to Carloku" on a domain's page and on its
     "Registered elsewhere" card (§11.3, §11.6), and
     `carlos domains transfer <name> --auth-code <code>`.
R16. **Order:** transfers in ship before Plans 2b and 3. Renewals (Plan 3)
     must ship before the first transferred domain needs renewing (a year
     after its transfer completes); until then the operator is alerted 60
     days before any registration expires (my call, §12.6).

Non-goals (this revision): moving DNS during a transfer; bulk transfers;
TLDs not in the operator's catalog; registry-specific transfer schemes that
need no auth code (for example .uk's tag change); DNSSEC-signed domains
(refused before payment, §12.3, because keeping their signatures means
carrying the DNSKEY in the transfer and §2 defers DNSSEC); TLDs whose
transfer does not add a year to the expiry (§12.6).

Anti-goals:
- A transfer that changes or breaks the domain's DNS or mail.
- Money taken for a transfer that never completes and is never refunded.
- An auth code in a log line, an error, a URL or a stored record after its
  transfer was submitted.
- A transferred domain that renews at the registrar on its own (§5.5 still
  holds: registrar-side auto-renew OFF).

### 12.3 What the customer sees

On a domain's page (registered elsewhere), owners see **Move to Carloku**.
Starting it from the CLI needs no attached address: any registrable domain
the customer controls can be transferred by name.

One short form, then a transfer card:
1. **Before you start**, in the form: unlock the domain at its current
   registrar and get its transfer code (auth code); the page says both in a
   line each, without naming registrars.
2. **The form:** the auth code, "Registered to" (the saved contacts of
   §11.5, as buying), and the summary: price for the transfer (one year
   added to the expiry), "Your DNS and email don't change", and the
   nameservers the domain uses today, read at submit, so the customer sees
   what will be kept.
3. **Pay:** the existing payment page.
4. **The transfer card**, like the purchase card (§11.4): Paid → Sent →
   Waiting for the current registrar (up to five days; it can be approved
   sooner at the current registrar, and the card says so) → Done (the
   domain's card now reads "Bought here" with its new expiry) or Failed
   (with the reason in plain words, and "Refunded").

After it completes the domain is a bought domain in every way §11 describes,
except that its DNS is hosted elsewhere: its page shows Addresses, Renewal
and Registered to, plus the records to set at its DNS host (the registered
elsewhere guidance), and a line saying its DNS is hosted elsewhere. Point at
an app (§11.7 as built) is not offered for it; its addresses are attached
through the ordinary attach door (my call: Point writes a Carloku zone, and
this domain has none).

Refusals, all before any payment, each with plain copy:
- the name is not a registrable domain, its TLD is not in the catalog, or
  it is premium;
- the domain is already registered with Carloku (this or another account:
  the neutral refusal);
- another ACCOUNT holds a claim on the domain or `www` (neutral refusal).
  Claims held by this account's own apps (live, in Trash or purged) are
  expected, since a registered-elsewhere domain is usually attached, and
  the transfer leaves them untouched (builder check T4). This differs from
  buying, which refuses every existing claim (`admitDomainBuy`);
- the domain is DNSSEC-signed (a DS record at the parent), with plain copy
  saying it isn't supported yet (builder check T1);
- the registrar's transfer check says it cannot be transferred now (locked,
  within 60 days of a registration or transfer, or expired past the point
  the registry allows), named plainly where the registrar says why;
- the same entitlement as buying, as built: the custom-domain entitlement,
  including sponsored accounts without a subscription
  (`TestPurchaseWithoutSubscription`), and the daily cap (§11.4) (builder
  check T7).

These checks are best effort (builder check T5): the registrar's transfer
check, where `/v1` offers one, plus public DNS. A wrong or stale auth code,
or a lock the check cannot see, is usually only found by the registrar
after submit; that ends as Failed, with the authorisation cancelled (or the
capture refunded if it was already accepted).

### 12.4 How it works

The transfer is a second kind of purchase in the account-level purchase
store (§11.7), with its own states, reusing Plan 1's machinery where it fits:
quote, Checkout, the purchase pass, the CAS state moves, the frozen saved
contact (R12, Plan 2a), the operator alerts.

Sequence:
1. **Check.** Normalise the name (§5.1); registrar transfer check and price;
   catalog transfer price and cost ceiling (§6.2; a TLD's transfer price
   defaults to its renewal price, my call); the refusals above. Read the
   domain's current nameservers from public DNS and show them.
2. **Pay** (R14). Checkout as for buying. The charge is captured when the
   registrar accepts the transfer request (step 3), not when the transfer
   completes, because completion can take longer than a card authorisation
   lasts (my call: Plan 1's authorise-then-capture otherwise).
3. **Submit.** Send the transfer to the registrar with the auth code, the
   frozen registrant handle, the nameservers read at step 1 (registration
   only, R13), WHOIS privacy where the TLD allows it, and registrar-side
   auto-renew OFF (§5.5). A definite refusal: cancel the authorisation,
   Failed. An ambiguous answer is never read as a failure (§5.1 step 6):
   reconcile with the transfer status read before capturing or cancelling.
   Accepted: capture. The auth code is deleted from the purchase record in
   the same move that records the submit.
   - **Capture fails after acceptance** (builder check T2): the transfer is
     still tracked to its end. If it completes, the domain is recorded
     unpaid as in §5.1 step 7 (bounded loss of one transfer fee, operator
     alerted, owner emailed a payment link); if it fails, nothing was taken
     and nothing is refunded. Plan 1's terminal `unpaid` state therefore
     cannot be reused as-is for an accepted, unfinished transfer.
   - **Acceptance never confirmed** (builder check T6): while the outcome is
     unknown the authorisation is neither captured nor cancelled. The
     operator is alerted at 24 hours unknown and again a day before the
     authorisation would lapse (card authorisations last about seven days).
     If it lapses with the transfer still unknown, the purchase stays
     tracked; a transfer that later completes is recorded unpaid as above.
     The loss is bounded by one transfer fee, the same trade §5.1 step 6
     made for registrations. The adapter's status read must tell "pending
     transfer" apart from "not ours" and "failed", rather than reading every
     non-active domain as indeterminate as Lookup does today.
4. **Wait.** The purchase pass asks the registrar for the transfer's status
   at a slow cadence (my call: every 30 minutes while waiting, one call per
   pending transfer; the request budget of §7.2 allows it).
5. **Done.** Record the registration (§11.7 store) with the registrar's
   expiry, no zone, and the frozen registrant. The domain's card becomes
   "Bought here".
6. **Failed** after acceptance (the losing registrar refused, the code was
   wrong, the registry timed it out): refund the capture in full, record the
   reason. A refund that fails is retried and alerts the operator; the money
   rule is that every failed transfer ends refunded.

A transferred domain has no hosted zone. Nothing in Plans 1-2a may assume a
bought domain has one: Point refuses it (as above), the zone reconverge of
Plan 2b skips it, and transfer out (Plan 4) exports no zone file for it,
only the auth code and the unlock.

### 12.5 Provider boundary

- `Registrar` gains a transfer request and a transfer status read (names and
  shapes the builder's), both provider-neutral; the Openprovider adapter
  implements them on its `/v1` transfer endpoints (the documented examples
  are `/v1beta/domains/transfer`; confirm the `/v1` path, §7.1), and the
  fake gains them with scripted outcomes.
- Error mapping follows Plan 1: transport errors and 5xx after send are
  indeterminate; a documented refusal is definite.
- The auth code is a secret (§7.4): redacted in every `String`/`GoString`,
  never logged, never in a URL, held in the purchase record only until the
  submit records.

### 12.6 Money, renewals and operations

- Price: the catalog's transfer price for the TLD in the account's currency
  (§6.2), one year. Cost ceiling as for buying.
- Eligibility (builder check T3): a TLD is transferable only when the
  operator's catalog marks it so, and the operator marks only TLDs whose
  transfer adds one year to the existing expiry (the generic TLDs such as
  .com and .net do; some country codes keep or restart the expiry). The
  recorded expiry is always the registrar's, read when the transfer
  completes, never computed.
- Until Plan 3 ships, nothing renews any domain. The operator is alerted 60
  days before any registration's expiry, bought or transferred (my call), so
  a domain cannot lapse unnoticed.
- The registrar balance check and alert (§6.3) cover transfers as purchases.
- Abuse: the daily cap counts transfers with purchases (my call).

### 12.7 Switch-on and the first transfer

Transfers ride the buy door's switch (`domainBuyReady`; off while
`CARLOS_HOST_CLAIM` is on). The Openprovider sandbox cannot exercise a real
transfer, so the witness is the first real one on flagship: rushedsunlight.com,
Paul's own domain, after the release with his GO. The plan says what is
witnessed on dev first (the flow up to the registrar call, against the
fake or the sandbox's transfer check).

### 12.8 Left to the builder

- Storage shape for the transfer kind and its states.
- The exact registrar calls and field names, after reading the `/v1`
  reference.
- The CLI's flags beyond `--auth-code`, and how it waits (as `buy` does).
- Layout of the form and card, from the mockup kit, with a UX pass
  (AGENTS.md) before copy review.

### 12.9 Builder check (Astra, revision 5)

Astra read §12 as the builder (findings beside this spec). Seven
questions, all settled as my calls without changing what Paul approved:
- T1. DNSSEC-signed domains are refused before payment (§12.2, §12.3).
  rushedsunlight.com has no DS record.
- T2. Payment: authorise at submit, capture on registrar acceptance; a
  capture failure keeps tracking the transfer to its end (§12.2 R14, §12.4).
- T3. Only catalog TLDs marked transferable, and the operator marks only
  those whose transfer adds a year (§12.6).
- T4. This account's own claims are expected and left alone; only another
  account's claim refuses (§12.3).
- T5. Pre-submit checks are best effort; a later refusal ends Failed with
  nothing taken (§12.3).
- T6. An unconfirmed submit is never settled blind; operator alerts at 24 h
  and before the authorisation lapses; a late completion is unpaid, bounded
  by one fee (§12.4).
- T7. Same entitlement as buying as built, sponsored accounts included
  (§12.3).
