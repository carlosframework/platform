# Domains that need evidence: sell .ie

Status: revision 3, 2026-12-22. Paul, on revision 2 and its summary: "Let's
get the .ie domain reg live". Taken as approval of the design, and of the
recommended yes to P1 and P2 (§9). P3 and P4 are still his to answer. Branch
`design-domain-evidence`, off `main` at `d5d4a9987`. A builder check by a
fresh reader is folded in, marked **(B1)** to **(B5)**. Review budget: at
most three cross-model rounds (AGENTS.md stopping rules). None is spent; the
first waits for the registrar's answers, which may change the design.

Builds on `2026-11-01-domain-registration-design.md` (revision 5, approved;
"registration spec" below), above all its transfers in (§12), which already
take a payment, wait days for an outside party and refund on refusal. Code
references are to `d5d4a9987` and are starting points; re-check each.

Items marked **(call)** are the author's, for Paul to overrule. Items marked
**OPEN** wait on Openprovider's answer (§9). Paul emailed them on 2026-12-22.

## 1. Why

A customer searched for a .ie name and was told "This domain ending is not
offered." The registrar sells .ie, so Paul asked why we don't.

Buying today assumes the registry says yes or no within minutes. The .ie
registry checks that each registrant has a connection to Ireland, so an
order waits for a person to send evidence and for another person to read it.

Paul, 2026-12-22: "why don't we add support for .ie registration via
Carloku, and when someone registers, we show them instructions for providing
the evidence?"

## 2. Goals, non-goals, anti-goals

Goals:
1. A customer finds, pays for and receives a .ie from the same page and the
   same `carlos domains buy` as a .com.
2. Before paying, they know what evidence they need, roughly how long it
   takes, and that they get their money back if it is refused.
3. After paying, one page says what to send, where, and what is happening.
4. The next ending that needs evidence is a catalog entry and a set of
   words, not a new purchase path.

Non-goals (this revision):
- Collecting, storing or forwarding identity documents ourselves (§5).
- Transfers in for .ie. The registry restarts the term on transfer, which
  the registration spec already excludes (§12.6 there).
- Changing the registrant of a .ie. The registrar does it by email only.
- Reselling .ie through an app (`2026-11-28-domain-resale-design.md`). An
  ending that needs evidence is refused there until that spec covers it.
- Checking a customer's eligibility ourselves. We ask, and the registry
  decides.

Anti-goals (failure even if it technically works):
- A customer pays and does not learn that they still have something to do.
- Money kept for a domain that was refused.
- A refund for an order that can still go through, so the domain arrives
  unpaid.
- A passport or driving licence in our database, logs, mail or bucket.
- A .ie sold that we cannot renew.

## 3. What we know about .ie

Read on 2026-12-22 from the registrar's API (`GET /v1/tlds/ie` and the
additional-data endpoints), its public .ie page and TLD sheet, and the
registry's document page.

| Fact | Source | What it means here |
|---|---|---|
| Evidence: a company licence, or a copy of an ID card for a person | Registrar | The wait and the instructions |
| The registry accepts much more: CRO, RBN or VAT number, trademark; for a person a passport, driving licence or bank statement among others | Registry | OPEN Q4: which list applies |
| Proof of a business relationship, "for example an invoice" | Registrar | OPEN Q5 |
| The name "must be similar to the company name" | Registrar API | May be out of date; OPEN Q4 |
| Admin contact and registrant must differ | Registrar | §6.3 |
| No extra API fields listed, for the domain or the contact | Registrar API | OPEN Q1: numbers may have no field |
| Documents go by email to the registrar's support | Registrar | §5 |
| At least 3 working days; the registry itself says about 3 hours on weekdays | Both | Say "a few working days" |
| WHOIS privacy is not allowed | Registrar API and sheet | §6.2. The registry says it does not list individual owners |
| Nameservers must answer for the domain before the order is placed | Registrar API | We already create the zone first |
| `renew_available: false`, yet a renewal price is listed | Registrar API | OPEN Q8; blocks switch-on (§8) |
| Individuals must live on the island of Ireland or be citizens | Both | Said before payment |

## 4. Approaches

**A. A buy settled by the transfer engine (recommended).** Orders for these
endings go through the buy steps as far as the zone, then settle through the
transfer engine: capture when the registrar accepts the order, read its
status until it completes or fails, refund on failure. When it completes,
the purchase rejoins the buy path to attach the app.
Trade-off: the engine's names say "transfer", and part of it must be made
to serve two kinds. In return we get refunds, retries, operator alerts and
its randomised simulation, all already in production.

**B. Stretch the buy path.** Raise the 24-hour deadline and hold the card
for longer. Least code, and wrong: a card hold lasts about seven days, the
buy path has no refund, and a slow approval would end with the customer
owning a domain they were never charged for.

**C. By hand.** Show a form, and an operator places the order in the
registrar's panel and charges the customer. No code, but each sale costs us
time, and nothing tells the customer where things stand. It is right for
one order, which is why the pilot (§8) works this way.

## 5. Evidence never passes through Carloku

The customer sends evidence straight to whoever checks it. We show where to
send it and what to quote. We hold no document, and the page has no upload.

Which route depends on the answers, in order of preference:
1. The registrar's hosted Identity Verification page, if it covers .ie and
   accepts Irish evidence (OPEN Q2). The customer gets a secure link by
   email. Today a request is started in the registrar's panel; if there is
   no API, an operator starts each one, and the operator alert says so.
2. Email from the customer to the registrar, quoting the domain and the
   order reference (OPEN Q7: do they accept mail from our customers?).
3. If both are refused, stop and bring it back to Paul. The remaining way
   is for us to receive identity documents, and that needs its own design
   and a change to the privacy notice.

If a number alone is enough (OPEN Q1), a business types its CRO, RBN or VAT
number in the order form and sends nothing. The number is part of the
frozen registrant contact, and is treated as that contact's other details
are.

Customers will see the registrar's name in routes 1 and 2. The registration
spec's §2 lists that as an anti-goal, so it needs Paul's exception (§9, P1).

## 6. How it works

### 6.1 Sequence

1. **Check.** As today, plus the ending's evidence notice in the answer.
2. **Order form.** The buy form, plus "Who is this domain for?" (a person
   or a business) and a box to tick: "I can send this evidence". The CLI
   prints the same notice and asks the same two things; without a terminal
   it needs `--for person|business` and `--evidence-ready` (call).
3. **Pay.** Checkout authorises the card, as today.
4. **Zone.** Created before the order, as today, because the registry
   checks the nameservers.
5. **Submit.** Place the order with WHOIS privacy off and a separate admin
   contact. A definite refusal releases the hold. An unclear answer is
   never read as a refusal.
6. **Capture** when the registrar accepts the order, not when the domain is
   approved, because approval can outlast the card hold. This is the rule
   transfers use (registration spec R14).
7. **Wait.** Once the capture has succeeded, show the instructions and email
   them to the account's owners. Read the status every 30 minutes for 7
   days, then daily, as transfers do.
   - **If the capture fails (B3)** the customer is not asked for evidence,
     so the order is unlikely to complete. We ask the registrar to cancel
     it, and end the purchase as failed once that is confirmed. If it can't
     be cancelled we keep tracking it, and a domain that does complete is
     recorded unpaid, as transfers do (call).
8. **Approved.** Record the registration with the registrar's expiry, then
   rejoin the buy path: attach the app and `www`, or stay unpointed.
9. **Refused.** Refund in full, delete the zone, tell the owners why.

### 6.2 Catalog

A TLD entry gains three optional fields:

```json
"ie": {
  "register": {"eur": 0}, "renew": {"eur": 0},
  "max_cost": {"currency": "eur", "minor": 0},
  "whois_privacy": false,
  "separate_admin": true,
  "evidence": "ie"
}
```

(Prices are the operator's; the zeros stand for them and would not load.)

- `whois_privacy` defaults to true, so existing catalogs are unchanged.
  When false, the order leaves privacy off, and the form says what the
  registry publishes. This is an exception to the registration spec's §4.4
  ("never the customer's details"), for Paul to confirm (P2). The rule in
  `docs/site/domains-buying.md` that a catalog may list only endings with
  privacy changes with it.
- `separate_admin` (B4) defaults to false. When true, the order carries an
  admin contact that is not the registrant (§6.3).
- `evidence` names a profile built into the console: the notice, the
  instructions, the choices in the form and the expected wait. An unknown
  name refuses to load. The words live in code, not in the catalog, so they
  go through copy review.

A console older than any of these fields refuses the whole catalog, because
the loader rejects unknown fields. The operator uses a field only once every
console runs the release that adds it. The release notes must say so.

### 6.3 Admin contact

`Registration` gains an admin contact, used only when the catalog sets
`separate_admin`.
Who that is depends on OPEN Q5:
- If we may act as admin contact, it is one operator-configured contact for
  every such order, and the customer is asked nothing (preferred).
- If not, the form asks for a second person's name, email and phone.

### 6.4 Purchase kind and states

A third kind, `review`, beside `buy` and `transfer` (call). It uses the buy
states up to `zone_ready`, then the transfer engine's facts and decision
function, then the buy states from `captured`.

`decideTransferMoney` must not be forked. The invariant is that a purchase
the registrar did not complete ends with nothing kept, and one it completed
is never refunded. That is enforced in one function today and must stay in
one. The builder may rename it and its states, or keep the names. Stored
state values must not change, because rows exist.

The kind is fixed when the purchase is created. A later catalog edit does
not change how an order in progress settles.

The engine reads records through `TransferStatus`, whose mapping of the
registrar's `REQ`, `PEN`, `ACT`, `FAI` and `REJ` is about the domain record
and not about transfers. OPEN Q6 confirms which of these a waiting .ie
shows; the pilot (§8) witnesses it.

What the code does today that the plan must change:
- `Register` returns `ErrIndeterminate` for any status but `ACT` and drops
  the record's ID. It must be able to say "accepted, waiting" and return the
  ID. Without the ID the engine never believes a failed record
  (`unpinnedTransferRecord`), so a refused order would never be refunded.
- The order reference shown to the customer is that ID, because the
  registrar never receives ours.
- `purchaseSetupDeadline` and `failPurchase` release the hold themselves
  before `zone_ready`. That is safe only because nothing has been sent. From
  submit on, only `decideTransferMoney` moves money for a `review` order.
- `PendingTransfers`, `TransfersOwingNotices` and `resolveTransfer` match
  `transfer` only, and `CreateDomainPurchase` refuses unknown kinds. Missing
  the second would lose a refund email that failed the first time.

### 6.5 Evidence that is late, wrong or never sent

We usually can't see whether evidence has arrived, so the customer tells us
(B1). The page and the emails carry **I've sent it**, and the CLI has the
same action.

**Not marked as sent.** Reminders go to the owners on days 2, 5 and 10. On
day 14 the order is cancelled at the registrar and, **once the registrar
confirms it is gone**, refunded (call, for the days). The day 10 reminder
gives the date and says to mark it as sent if they have.

**Marked as sent.** Reminders stop, and nothing is cancelled automatically.
An operator is alerted if there is still no decision 7 days later, and
weekly after that (call).

**Wrong or incomplete evidence (B2).** The registrar probably writes to us
rather than to the customer (OPEN Q10). An operator then uses **Ask for more
evidence** on the order with a short note. The customer gets the note by
email and on the page, and the order goes back to "not marked as sent" with
a fresh 14 days. The note must not repeat anything from a document.

**If the registrar cannot cancel a waiting order** (OPEN Q9), the purchase
keeps waiting for the registry to close it, and an operator is alerted on
day 14 and weekly after. We never refund an order that can still complete.

A customer can cancel while waiting, by the same path.

### 6.6 What else changes

- `domains list` and the Domains page show the waiting order with what is
  needed next.
- Account deletion stays blocked while an order waits. `DomainObligations`
  already counts every live purchase, whatever its kind.
- The daily purchase cap counts these orders, as it does every kind.
- An operator is told about each new evidence order (call).
- `buy` in the CLI does not sit waiting for days. It prints the
  instructions and the page's address and exits 0 (call). `--json` carries
  the state and the evidence profile.

## 7. What the customer sees

Drafts, to show the shape. All of it goes through copy review before it is
written into code.

Before paying:

```
example.ie                                             €NN for one year

  .ie domains need proof of a connection to Ireland
  After you pay, you'll send one document, such as a passport, a driving
  licence with an Irish address, or your business registration number.
  Approval usually takes a few working days. If it's refused, we refund
  you in full.

  Who is this domain for?   (•) Me   ( ) A business
  [ ] I can send this evidence

  [ Continue to payment ]
```

While waiting:

```
example.ie                                     Waiting for your evidence

  ✓ Paid      ● Send your evidence      ○ Approval      ○ Live

  1. Choose one: Irish passport · driving licence with an Irish address ·
     bank statement from Ireland or Northern Ireland
  2. Send it to <address or secure link>
  3. Quote example.ie and order <reference>
  4. Tell us when it's done      [ I've sent it ]

  Send it by 5 January, or we'll cancel the order and refund you.

  Cancel this order
```

The list of documents shown is the one the registrar confirms (OPEN Q4).

Once marked as sent, the step reads "Waiting for approval", and the page
says we'll email them when there's a decision.

Emails to the owners: instructions (once paid), reminders, more evidence
needed, approved, refused, cancelled and refunded.

## 8. Order of work and switch-on

1. **Pilot, no code.** Register one .ie in the registrar's panel, and watch
   the API while it waits. It can be ours, or better, the domain of the
   customer who is waiting for one, with their agreement and their own
   evidence. It answers what the docs do
   not: the statuses, how evidence is asked for, how long it takes, and
   whether the record can be renewed. It spends real money and needs Paul's
   go.
2. **Slice 1: endings without WHOIS privacy.** The `whois_privacy` field and
   its line in the form. Useful alone: it lets an operator list endings that
   have no privacy and need no evidence. It waits for P2, and not for the
   registrar.
3. **Slice 2: evidence orders.** The other two catalog fields, the `review`
   kind, the page, the emails, the CLI, cancelling and the operator's "Ask
   for more evidence".
4. **Switch on** by adding `ie` to the catalog. That offers it to every
   account. There is no limit across accounts on orders waiting at once
   (B5, call): the daily cap is per account, and the most a refused order can
   cost us is the registrar's charge for it, if there is one (Q9). If it is
   charged, revisit this before switching on.

Conditions for switching on:
- The pilot domain was approved.
- OPEN Q8 shows how a .ie is renewed, even if an operator has to do it by
  hand. Automatic renewal does not have to be live first: .com is sold
  without it today, a name bought now has a year to run, and the operator is
  alerted 60 days before any registration expires (registration spec R16).
  Revision 2 asked for more than that by mistake.
- The evidence route in §5 is settled.

Building slice 2 does not start until the registrar or the pilot has settled
Q2, Q5, Q6, Q7, Q9 and Q10. Each changes what gets built, and it would
otherwise sit dormant on `main` against guesses.

Witness: we don't expect the registrar's sandbox to imitate a registry
review (the pilot's step can check). The engine is proven against the fake:
approve, refuse, never answer, cancel, approve after we asked to cancel,
more evidence needed, and capture failure (§6.1 step 7).
`TestDecideTransferSimulation` is extended to the new kind. The
first real order is the live witness.

## 9. Open questions

For the registrar. Q1 to Q6 are in the email Paul sent. Q7 and Q8 are
drafted as a follow-up. Q9 and Q10 are new.

| | Question | If the answer is no |
|---|---|---|
| Q1 | Can a CRO, RBN or VAT number go through the API instead of a document? | Everyone sends evidence |
| Q2 | Does Identity Verification cover .ie, and can the API start it? | Route 2 (§5) |
| Q3 | Can `attached_files` carry .ie documents? | Nothing: §5 avoids it anyway |
| Q4 | Is every document on the registry's list accepted? | Show the shorter list |
| Q5 | Can we be the admin contact, and what proof of the relationship is needed? | Ask for a second person |
| Q6 | Which status does a waiting order show, and how is a refusal reported? | The pilot tells us |
| Q7 | May our customers send evidence directly, quoting the domain? | Route 1, or stop (§5) |
| Q8 | How is a .ie renewed, given `renew_available: false`? | Don't sell .ie |
| Q9 | Can a waiting order be cancelled through the API, and are refused or cancelled orders free? | §6.5's fallback; price in the loss |
| Q10 | If the evidence isn't good enough, who is told, and how long is there to send more? | An operator relays it (§6.5) |

For Paul:
- **P1.** Is it all right for a .ie customer to see the registrar's name
  when they send evidence?
- **P2.** Is it all right to sell an ending with no WHOIS privacy, if the
  form says so before payment?
- **P3.** The .ie price, once Q9 says what a refusal costs us.
- **P4.** Go for the pilot, and which name to register.

## 10. Left to the builder

- The storage shape for the new kind, within §6.4.
- Whether the transfer engine is renamed, and how the shared part is split.
- Page layout, from the mockup kit, with a UX pass before copy review.
- Names of the CLI flags in §6.1.
