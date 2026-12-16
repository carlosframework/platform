# Sign-in gate: an app served only to members who sign in (#852, first provider)

**Date:** 2026-12-07 · **Status:** rev 8.1 (rev 8 + §22 clarifications; R13: approved for planning after
round 7's fixes). Plan:
`docs/superpowers/plans/2026-12-07-signin-gate-plan.md`. ·
**Requested by:** Paul, 2026-12-07 (in session): "What if we did oauth
instead? Where instead of a password gate, there was a 'Sign in' gate, which
required the user to click to authenticate, and did an exchange with the
platform?" **Discussion:** carlos/platform #852 (identity gate; the console
is its first provider). Supersedes the design of #1750 (team gate), parked
after five review rounds; its findings shaped this spec (§13).

**Review history.**
- Round 1 (rev 1): Astra NOT READY (7 P1, 4 P2, 1 P3,
  `docs/superpowers/reviews/ASTRA-FINDINGS-signin-gate-spec-R1.md`); Fable
  READY AFTER FIXES (7 P2, 11 P3,
  `docs/superpowers/reviews/FABLE-FINDINGS-signin-gate-spec-R1.md`). Rev 2
  answered every P1 and P2 (mapped in §14).
- Round 2 (rev 2): Astra NOT READY (7 P1, 5 P2, 1 P3,
  `docs/superpowers/reviews/ASTRA-FINDINGS-signin-gate-spec-R2.md`); Fable
  READY AFTER FIXES (no P1, 4 P2, 12 P3,
  `docs/superpowers/reviews/FABLE-FINDINGS-signin-gate-spec-R2.md`).
  Stopping rule 2 triggered on browser binding, revocation freshness and
  the version floor, and Paul ruled the cut (R10, §0). Rev 3 implements R10
  exactly; every round-2 P1 and P2 is mapped in §16. Main changes:
  - the sign-in shape is checked by the one record-write primitive,
    `provision.WriteRecord`, for every writer, console or box; the
    `putAppRecord` helper is gone; the shape lock is taken once at
    operation entry (§4.1, §4.3);
  - `begin` writes nothing: the attempt is a console-signed cookie, the
    edge vouches for the key it generated, and authorize records single use
    only after authentication (§3.3 to §3.5);
  - a renewal is refused while any removal is unstamped; lists last 10
    minutes and are re-signed every 3; the revision lives in SQL (§6);
  - the floor covers every router channel pointer and the boxes serving the
    record (§8);
  - the password-gate precondition is 65 minutes, kept in the record by
    the write primitive, and is a set-time check only (§4.2, §5.2);
  - activation latency is stated as one full pass (§5.2); sign-in cookies
    never leave for a customer fleet, tunnel, link or share (§9).
- Round 3 (rev 3): Astra NOT READY (6 P1, 3 P2, 1 P3,
  `docs/superpowers/reviews/ASTRA-FINDINGS-signin-gate-spec-R3.md`); Fable
  NOT READY (1 P1, 2 P2, 9 P3,
  `docs/superpowers/reviews/FABLE-FINDINGS-signin-gate-spec-R3.md`). Paul
  ruled one final round (R11, §0). Rev 4 keeps R10's pass format,
  stateless attempt, record-based `gate_since` and renewal schedule, and
  answers every round-3 P1 and P2 (mapped in §17). Main changes:
  - only the two sign-in cookies are stripped before a tunnel,
    customer-fleet, link or share dispatch; `carlos_gate` keeps today's
    forwarding rule (§9);
  - the floor and a new 32-account cap are judged over every box that can
    serve the record, by the platform's own `BoxServesRecord`; set refuses
    when that set cannot be determined (§4, §8);
  - `gate_since` is taken only after a confirmed change-index bump, and
    completion confirms the bump before the serial (§4.2, §5.2);
  - set is refused outside the lifetimes record-lifecycle mode and on any
    app with an expiry; the expiry worker skips protected apps (§4.4);
  - the edge subtracts 5 minutes of clock skew when it admits on a list, so
    removal to refusal is at most 10 minutes for any edge within that skew
    (§6.3);
  - key loss also publishes an account-wide cutoff before issuance resumes
    (§5.2);
  - the list revision is reserved in SQL before the bucket write (§6.1);
  - the exclusive side of the shape lock never queues: `TryLock` with a
    bounded retry, then 503 (§4.3).
- Round 4 (rev 4): Astra NOT READY (4 P1, 3 P2, 1 P3,
  `docs/superpowers/reviews/ASTRA-FINDINGS-signin-gate-spec-R4.md`); Fable
  READY AFTER FIXES (no P1, 2 P2, 8 P3,
  `docs/superpowers/reviews/FABLE-FINDINGS-signin-gate-spec-R4.md`). Paul
  ruled up to three more rounds (R12, §0). Rev 5 keeps everything R10 and
  R11 fixed and answers every round-4 P1 and P2 (mapped in §18), refusing
  up front where it can. Main changes:
  - the serving set is built from each edges file's placement
    (`CARLOS_REGION`), the value the reconciler scopes by; an empty set
    refuses; the record's ETag must not change between the floor reads and
    the commit (§4, §8);
  - the touch and completion raise the app's change-index generation to at
    least the console clock in nanoseconds, so a recreated index can
    neither hide the gated record from a box nor pass set unseen (§4.2,
    §5.2);
  - set requires that no other record of the app was retired, and that the
    console ran the lifetimes mode, throughout the wait since the touch
    (§4.2);
  - sign-in is offered and passes are accepted only on the sqid-form record
    host; the account-name form stays closed (§3, §4, §9);
  - renewal retries every 15 s, publishes at console start and schedules
    from the last success (§6.1);
  - set's exclusive hold has one 8-second deadline, and its floor reads one
    20-second deadline (§4);
  - the revocation worker reads the serial itself whenever 2 s pass with no
    observation, whatever the agent is doing (§6.3);
  - authorize and the watch door check the lifecycle mode too (§3.5, §7).
- Round 5 (rev 5): Astra NOT READY (4 P1, 4 P2, 2 P3,
  `docs/superpowers/reviews/ASTRA-FINDINGS-signin-gate-spec-R5.md`); Fable
  READY AFTER FIXES (no P1, 2 P2, 9 P3,
  `docs/superpowers/reviews/FABLE-FINDINGS-signin-gate-spec-R5.md`). Under
  R12 (the second of up to three more rounds), rev 6 keeps every ruled
  mechanism and answers every round-5 P1 and P2 (mapped in §19), refusing
  up front where it can. Main changes:
  - the touch first resets the record's evidence, then bumps, then writes
    the new evidence, so an interrupted touch leaves nothing to certify
    (§4.2);
  - the floor also judges every box whose edges file still advertises any
    name of the app, not only the boxes that serve the record (§8);
  - the one-record rule takes the console's deletion note, which every
    console record delete of either family makes, and the touch lists
    both families live (§4.2);
  - set, the finisher and issuance require a store with cross-process
    atomic conditional writes (`release.HasAtomicConditionalPut`) (§4,
    §5.2);
  - set's claim re-check uses a claim cache of its own, so the exclusive
    hold waits on nothing another door holds (§4);
  - one renewal attempt, from its wait for a slot to its PUT, has one
    10-second deadline, and the test follows the signed window (§6.1, §10);
  - the heartbeat join refuses duplicate labels and future-dated reports,
    as the lifetime floor does (§8);
  - a repeated `PUT on` for a gate already on returns its state and
    touches nothing (§4, §5.3);
  - a console still starting answers 503 at issuance and its finisher
    sets no `cause`; a passing finisher clears `cause` (§3.5, §5.2, §7);
  - the worker's own serial read runs only on a box with a sign-in target,
    after 4 s without an observation (§6.3).
- Round 6 (rev 6): Astra NOT READY (3 P1, 2 P2, 1 P3,
  `docs/superpowers/reviews/ASTRA-FINDINGS-signin-gate-spec-R6.md`); Fable
  READY AFTER FIXES (no P1, 2 P2, 6 P3,
  `docs/superpowers/reviews/FABLE-FINDINGS-signin-gate-spec-R6.md`). Under
  R12 (rev 7 is for the last of its three rounds), rev 7 keeps every ruled
  mechanism and answers every round-6 P1 and P2 (mapped in §20). Main
  changes:
  - **the floor judges every platform box of the deployment**: every
    edges file's box must have exactly one fresh, not future-dated
    heartbeat whose release parses at or above `SigninGateFloor`, as
    `lifetimesBoxFloor` judges every file. The advertising-box key matching
    and the counting of `served_pools: []` as serving are gone. The
    32-account cap stays on the boxes that serve the record by placement;
    an empty serving set is still refused (R12.1 kept: an app no box
    serves has nothing to gate, and refusing is the conservative answer)
    (§4, §8);
  - every sign-in store writer (the finisher, the converge, the publish
    behind the drain, the renewal and gate-on, the start-up serial bump,
    the touch) checks `release.HasAtomicConditionalPut` first, and the
    finisher checks the lifecycle mode for `on` first; on a failing check
    nothing is written to the store, and the finisher sets `cause` (§5.2,
    §6.1);
  - the SQL reads inside set's exclusive hold take its deadline's context:
    one app-scoped `EXISTS` with `QueryRowContext` on a connection taken
    under the deadline; the bound is restated (§4);
  - the renewal arithmetic counts the edge's backstop read with the account
    last in a coalesced round, and the test asserts expiry against the
    account's actual GET completion (§6.1, §6.3, §10);
  - the touch stamps nothing when a deletion note, another host's
    `settled_at` or `onAt` is at or after `t - 31 s`, and set answers a
    short retry with `Retry-After` instead of a new 65-minute wait (§4,
    §4.2).
- Round 7 (rev 7): Astra NOT READY (4 P1, 2 P2, 1 P3,
  `docs/superpowers/reviews/ASTRA-FINDINGS-signin-gate-spec-R7.md`); Fable
  READY AFTER FIXES (no P1, 2 P2, 5 P3,
  `docs/superpowers/reviews/FABLE-FINDINGS-signin-gate-spec-R7.md`). R12's
  rounds are spent. Paul ruled R13 (§0): apply round 7's fixes without
  another spec round, then plan. Rev 8 applies them (mapped in §21):
  - the all-box floor also requires, per box, that no automatic rollback
    can put it below the floor: `prev_release` is `"none"` or at the floor,
    or `apply_finished` is true, the predicate the replica and fleet-size
    floors already use (§4 item 8, §8);
  - the serving set has two halves: the cap counts every box that may
    serve the record, and set needs at least one box that positively
    serves it by the reconciler's own predicates, `accepts_inbound` and
    placement included; otherwise set is refused (R12.1) (§4 item 12, §8);
  - the hold's SQL is one `s.db.BeginTx(holdCtx, nil)` transaction under
    the hold's deadline, reads and the conditional write alike, in one
    function that takes the `*sql.Tx` and no `*Store`; a deadline that
    passes rolls it back (§4);
  - the renewal arithmetic is restated from what the worker can do: the
    first GET of a new list completes by `E + 38 s` at N = 32, so the slack
    is 62, 37 and 12 s; the renewal deadline covers recording
    `published_at` (§6.1, §10);
  - a console restarted into another lifecycle mode stops renewing (only
    the removal drain still publishes), so existing passes lapse and the
    apps close: fail closed (§5.2, §6.1);
  - §20's empty-set row now matches R12.1 (refused, 409).

## 0. Rulings, fixed

From #1750, carried over by Paul on 2026-12-07:

- **(R1)** a sign-in lasts 12 hours;
- **(R2)** any console session passes, with no passkey step-up;
- **(R3)** every member of the app's account passes;
- **(R4)** the scope is the app;
- **(R5)** removing a member cuts off access **within seconds** (re-ruled
  2026-12-07 for this design: a signed revocation list on the serial poll);
- **(R6)** the box floor is a preflight check plus the channel judge.
  Rolling a console below the floor is an operator rule. Deploy-watch
  passes go to people only.
- **(R8a)** v1's shape is exactly one instance record, at the app's own
  minted platform address.

Ruled by Paul on 2026-12-07 for rev 2 (in session):

- **(R9)** activation uses the same standard as revocation. `on` means the
  console's desired state is published; healthy boxes enforce it on their
  next full pass, and a box that fails is retried and logged. There is no
  box-to-console confirmation path. v1 requires the app to have been
  password-gated for long enough before the switch that no public
  far-cache authority survives it (§4.2, §9).

Ruled by Paul on 2026-12-07 after round 2 (in session, recorded on #852),
when stopping rule 2 triggered:

- **(R10)** the cut for rev 3, implemented exactly:
  1. the one-record shape in one place, the validation every record write
     passes through; the shape lock once at operation entry, exclusive for
     set, clear and completion; deletion paths refused at the door while
     protected; a guard test that the one write primitive validates (§4.1,
     §4.3);
  2. an edge-vouched key and a stateless attempt: `begin` writes no row;
     the attempt is a console-signed token in a `__Host-` cookie; the edge
     MACs the key it generated under the mesh key; authorize records single
     use only after authentication; `next` has one owner (§3.3 to §3.6);
  3. revocation renewal refused while any removal is unstamped or not yet
     included; `valid_until` = `signed_at` + 10 minutes, re-signed every 3
     minutes; the revision never goes backwards; key loss detected before a
     new key is made; the refresh worker's bound stated (§5.2, §6);
  4. the floor across every router channel pointer and the box serving the
     record; the channel judge refuses moving any pointer below (§8);
  5. the password-gated rule is 65 minutes (§4.2);
  6. completion does not re-check the password evidence; activation latency
     stated honestly as one full pass; sign-in cookies go only to platform
     edges (§5.2, §9);
  7. one-sentence P3s taken, the rest in §15.

Ruled by Paul on 2026-12-07 after round 3 (in session, on #852):

- **(R11)** rev 4 and one final review round; if it is not READY the work
  is parked. R10's pass format, stateless attempt, record-based
  `gate_since` and renewal schedule stay unchanged. Fix, preferring
  refusal up front where it applies:
  1. strip only `__Host-carlos_signin` and `__Host-carlos_signin_tx`
     before tunnel, customer-fleet, link and share dispatch; `carlos_gate`
     keeps today's forwarding rule (§9);
  2. the floor preflight checks every box that can serve the record, by
     the platform's own scope logic; refuse if that set cannot be
     determined; enforce the 32-account cap at set against the same set
     (§4, §8);
  3. cached reads under the change index: the conservative choice, with
     the window arithmetic stated (§4.2, §5.2);
  4. set only in the lifetimes record-lifecycle mode and never with an
     expiry; no expiry on a protected app; the expiry worker skips
     protected apps (§4.4);
  5. list admission bounded including clock skew, stated plainly (§6.3);
  6. key loss publishes an account-wide cutoff for every gated account,
     with the ordering stated (§5.2);
  7. the list revision reserved in SQL before the bucket CAS (§6.1);
  8. the exclusive side of the shape lock never queues behind readers;
     the import upload never holds it across the body read (§4.3);
  9. the begin and copied-token tests narrowed to what they can show
     (§10);
  10. one-sentence P3s taken, the rest in §15.

Ruled by Paul on 2026-12-07 after round 4 (in session, on #852):

- **(R12)** "another few rounds since it's so close": up to three more
  review rounds (5 to 7). Everything R10 and R11 fixed stays. Rev 5 fixes,
  preferring refusal up front:
  1. the serving set from the placement the reconciler scopes by, not the
     cloud region; an empty set refused; a home-boxed floor test (§8);
  2. set refused unless the change index is continuous since the touch,
     with continuity defined from the code (§4.2);
  3. set refused unless the app had exactly one record throughout the
     wait, from the console's own retirement evidence (§4.2);
  4. sign-in only on the sqid-form record host; the account-name form
     closed and never given a pass cookie (§3, §4, §9);
  5. renewal retried every 15 s on failure, published at console start,
     scheduled from the last success; arithmetic restated (§6.1);
  6. one stated bound on the whole exclusive hold (§4);
  7. the serial-poll interval corrected, and the worker's own poll
     independent of the agent's legs (§6.3);
  8. issuance checks the lifecycle mode at authorize too (§3.5, §7);
  9. one-sentence P3s taken, the rest in §15.

Ruled by Paul on 2026-12-07 after round 7 (in session):

- **(R13)** rev 8 is approved for planning once round 7's fixes are
  applied, with no further spec round:
  1. the all-box floor also requires, per box, `prev_release` `"none"` or
     at the floor, or `apply_finished` true, mirroring
     `internal/console/fleetbox.go:135` and `fleetsize.go:52-60` (§8);
  2. absent placement or unknown pools count as serving only where the
     reconciler would admit the box for this record; with no box that can
     actually serve it, set is refused (R12.1) (§8);
  3. the hold's final reads and conditional write in one
     `s.db.BeginTx(holdCtx, nil)` transaction, within the SQL census rules
     (§4);
  4. the renewal test asserts a bound the mechanism can meet, with the
     slack restated (§6.1, §10);
  5. the renewal deadline covers recording `published_at`; a wrong-mode
     restart fails closed (renewal stops, lists expire, apps close); §20's
     empty-set row matches R12.1 (§5.2, §6.1, §20);
  6. §21 maps each round-7 item to its fix. Round-7 P3s are taken where
     they are one sentence; the rest go on the plan's follow-up list.

## 1. What it is for

An owner marks an app "sign-in only". The edge then serves it only to people
who sign in through the console and are members of the app's account. A
visitor without a session sees a page with a **Sign in** button. Clicking it
goes to the console, which authenticates the person, checks membership and
hands the edge a signed pass. A non-member gets a refusal. Removing a member
ends their access within seconds.

First user: an operator's internal handbook, a static app on its platform
hostname, today behind the password gate.

## 2. Why this shape (what #1750 taught)

The parked design derived the credential from a hash stored in the app's
record. Every reader and writer of records became part of the security
argument: fleets, older boxes, moves, repairs, rotation. Here:

- **No record, bucket object or registry column can produce a pass.** A
  pass is signed with the deployment root key under its own domain
  separator; boxes hold only the public half. The console is the only
  *service* that mints passes. Holders of the root private key (operators,
  release tooling such as `carlos accounts migrate`, `accounts.go:679`) can
  sign passes too, as they can sign every release pointer and door key.
  Exclusive console issuance is not claimed (§3.1).
- **The browser never carries a usable bearer in a URL.** The console seals
  the pass to a key a platform edge generated and vouched for, for an
  attempt the same browser began at the console (§3.3 to §3.5). Only that
  browser holds the private half, in an HttpOnly host-only cookie on the
  app's host. The limit of that claim: script running on the app's own
  origin (a service worker the app registered, or an XSS in it) sees the
  sign-in navigations on that origin, and can already read the gated pages
  through the visitor's browser; it is out of scope.
- **Revocation is one signed object per account**, not a rotation across
  records, and it expires unless the console keeps renewing it (§6).

## 3. The flow

```
visitor ──GET /x──▶ edge: no pass ──▶ 401 "Sign in" page
visitor ──click──▶ GET https://<h>/.carlos/signin/start?next=/x
edge ──303──▶ <console>/signin/begin?h=<h>&next=/x
console: session? (else console sign-in, then back here)
         A random; T = MAC(k_a, {A, h, next, exp}); no SQL write
         Set-Cookie __Host-carlos_signin_attempt=T
      ──303──▶ https://<h>/.carlos/signin/key?attempt=A
edge: P-256 (sk, pk), state; V = HMAC(k_m, voucher label, A, h, pk, state)
      Set-Cookie __Host-carlos_signin_tx={sk, state, h, A, exp}
      ──303──▶ <console>/signin/authorize?attempt=A&h=<h>&pk=<pk>&state=<state>&v=<V>
console: session; T verifies, same A and h, unexpired; V verifies;
         h is <app>.<sqid>.<apps-domain>; member, issuable, lifetimes mode;
         INSERT single use of A; iat; final membership check;
         mint P; seal {P, next from T} to pk
      ──303──▶ https://<h>/.carlos/signin/callback?s=<sealed>&state=<state>
edge: tx cookie for this host and state; open with sk; verify P;
      Set-Cookie __Host-carlos_signin=P; clear tx cookie ──303──▶ SafeNext(next)
```

`<h>` is always the app's **record host**, `<app>.<sqid>.<apps-domain>`.
A **sign-in target** is a route row whose `signin` column is set, reached
by a request whose normalised host equals the row's `Host`. The same row
reached by any other name that resolves to it is a **closed name**; the
one v1 leaves is the namespace-derived name (`<app>.<name>.<apps-domain>`,
an alias entry whose `Host` is the record host,
`namespacealiases.go:164-166`). On a closed name every request gets the
Sign-in page with no link (401), naming the record host as plain text so a
person with an old bookmark knows where to go; the `/.carlos/signin/`
paths there get a plain 404; and no sign-in cookie is ever set or read
there (R12.4). This narrows R8a's
served names for v1: the gated app is reachable only at its sqid-form
host. The reason: a namespace name can pass to another account after its
hour's cooldown (`NamespaceCooldown`, `internal/domains/namespace.go:226-231`),
while a sqid is an account id spent once (`internal/domains/mint.go:69-76`),
so a pass cookie on the sqid-form host can never be presented to another
tenant's app under the same name.

Every response on these legs (start, begin, key, authorize, callback, and
every failure page they produce) carries `Cache-Control: no-store` and
`Referrer-Policy: no-referrer`. The edge never logs the query of
`/.carlos/signin/callback` or `/.carlos/signin/key`; its access log records
the path only.

### 3.1 The pass

```
P = base64url(payload) "." base64url(Ed25519(sk_root, "carlos signin-pass v1\n" || base64url(payload)))
payload = {"v":1,"a":<sqid>,"p":<app>,"h":<record host>,"sub":<subject>,
           "sid":<16 random bytes, hex>,"gid":<gate id, 32 hex>,
           "iat":<unix>,"exp":<iat + 12 h>}
subject = hex(HMAC-SHA256(signin_subject_key, sqid || "\n" || address))
```

- **Signer.** The console's root key (`s.cfg.Key`, CARLOS_RELEASE_KEY)
  under its own domain separator, the way door keys are signed
  (`internal/doorkey/doorkey.go:46`, `:155`). Edges verify with
  CARLOS_RELEASE_PUBKEY (`edge.go:6070`). The separator keeps a pass from
  colliding with any other root signature. It does not make the console the
  only possible signer: anyone holding the root private key can mint a pass,
  as they can already sign everything else on the deployment (§2). A
  dedicated issuance key is a follow-up (§15).
- **Subject.** An HMAC under `signin_subject_key`, a 32-byte secret the
  console generates and stores in its database (§5.2), never published to
  the deployment bucket and never sent to a box. (The console database
  itself is replicated to object storage, as all of it is.) The input
  `address` is the address exactly as the `memberships` row stores it, at
  mint and at removal alike, so the two cannot differ by normalisation. The
  pass, the revocation list and the edge's logs carry no email address, and
  a reader of the list cannot test candidate addresses offline. The edge
  only compares subjects; it never computes one.
- **Gate id.** `gid` is a random 16-byte value minted for every generation
  of the app's gate (§5.2), stored in `signin_gates` and in the record.
  Turning the gate off or on voids every pass, and a purged and recreated
  app can never repeat an old `gid`.
- **`sid`** identifies one sign-in. It appears in the console's audit line
  and in the edge's refusal log, so an operator can match a pass to its
  sign-in. Nothing keys on it.
- **Lifetime.** An edge refuses a pass with `exp - iat` over 12 hours, as
  door keys bound their lifetime (`doorkey.go:138-140`).
- **Clock.** `iat` (authorize, §3.5 step 9) and the revocation stamp `at`
  (§6.2) are both read from the console host's wall clock, which is assumed
  not to step backwards; `cmd/console member` runs on the same host.

### 3.2 Start (edge)

`GET /.carlos/signin/start` on a sign-in target (anything else, a closed
name included: plain 404, §9). The edge answers 303 to
`<Console>/signin/begin?h=<request host>&next=<SafeNext(next)>`, where
`<Console>` is the origin in the route's `signin` column (§5.2), never from
the request, and `<request host>` is normalised (lower case, no port, no
trailing dot) before it is used. It sets no cookie.

### 3.3 Begin (console)

`GET /signin/begin`, outside `/a/{sqid}/...`. It reads no tenant data and
**writes nothing**.

1. **Session.** None → the console's sign-in with `next` = this path and
   query, then back here. So the attempt below starts only once the person
   is signed in, and `key` and `authorize` follow it within two redirects.
2. `h` must pass the **syntactic check** of §3.5 step 4(a) (normalized DNS
   host, `<app>.<label>.<apps-domain>`, exactly one app label, the label a
   valid sqid). Otherwise 400, with no link.
3. `next` is run through `gate.SafeNext` (`internal/gate/gate.go:238`); a
   path under `/.carlos/` becomes `/`. At most 2 KB.
4. `A` = 16 random bytes, base64url (22 characters). The attempt token is
   ```
   T = base64url(t) "." base64url(HMAC-SHA256(k_a, "carlos-signin-attempt v1\n" || base64url(t)))
   t = {"a":A,"h":h,"next":next,"exp":now + 10 min}
   ```
   `k_a` is `signin_secret.attempt_key` (§5.2): console-held, never
   published, never sent to a box.
5. Set `__Host-carlos_signin_attempt=T` (`HttpOnly; Secure; SameSite=Lax;
   Path=/; Max-Age=600`) on the console origin.
6. 303 to `https://<h>/.carlos/signin/key?attempt=<A>`, built from the
   parsed components of `h`. Neither `next` nor anything secret is in that
   URL.

`T` is the attempt's only state and the **one owner of `next`**: the start
leg's `next` is input to begin; from here on `next` travels inside `T`,
then inside the sealed box (§3.5 step 12), and the callback redirects to it
after running `SafeNext` again (§3.6). The key leg takes no `next`.

A second begin in the same browser overwrites the cookie, so with two tabs
signing in at once, the earlier one fails at authorize with the "expired"
page of §3.5 step 2 (no link; the person goes back to the site).

An attempt begun for a host that is not a sign-in target can never mint:
`T` binds `h`, and authorize checks that `h` is the record host of an
issuable gate (§3.5).

### 3.4 Key (edge)

`GET /.carlos/signin/key` on a sign-in target (anything else, a closed name
included: plain 404).
`attempt` must be 22 base64url characters; otherwise the Sign-in page, 401.
An edge without a mesh key answers the Sign-in page with 503. The edge:

- generates a P-256 key pair (sk, pk) and a 16-byte `state` (hex);
- computes the **voucher**
  ```
  V = base64url(HMAC-SHA256(k_m, "carlos-signin-voucher v1\n" || A || "\n" || h || "\n" || pk || "\n" || state))
  ```
  under the edge's mesh signing key `k_m` (`control/edge-mesh-key`,
  `internal/edgeproof/edgeproof.go:55-59`, loaded by the edge at
  `internal/edge/mesh.go:164`; `signingKey` picks `.next` the instant it
  exists, `mesh.go:167-171`, and the console accepts either, §3.5 step 3),
  with `h` the normalised request host and
  `pk` the base64url uncompressed point. No field contains `"\n"`. The
  label separates V from the forwarded-for proof (`edgeproof.go:68`,
  `"carlos-forwarded-for\n"`) and the hop MAC (`mesh.go:329`);
- sets `__Host-carlos_signin_tx` = base64url(JSON {sk, state, h: request
  host, attempt: A, exp: now + 10 min}), `HttpOnly; Secure; SameSite=Lax;
  Path=/; Max-Age=600`, no `Domain`;
- answers 303 to
  `<Console>/signin/authorize?attempt=<A>&h=<request host>&pk=<pk>&state=<state>&v=<V>`.

The tx cookie is a `__Host-` cookie, which a sibling host under the apps
domain cannot set (the password gate records that siblings can plant
parent-domain cookies, `gate.go:116-119`). It needs no MAC: its contents
are the visitor's own.

**Who can produce V.** Holders of the mesh key: platform edges and the
console. Fleet boxes cannot read it (the store door's fleet ACL grants
exact control keys only, `internal/edge/storedoor.go:732-745`, and
`TestDoorNeverServesCertMaterial`, `storedoor_test.go:699`, pins that
`control/edge-mesh-key` and `.next` are refused). Tenant code never sees it.

### 3.5 Authorize (console)

`GET /signin/authorize`, outside `/a/{sqid}/...`. Every answer has
`Cache-Control: no-store` and `Referrer-Policy: no-referrer`. In order:

1. **Session.** None → console sign-in with `next` = this path and query
   (rare: begin required one).
   **Starting (round 5 Fable P2-1).** Then, if the console is governed by
   the lifetimes gate (`s.lifetimesGoverned()`,
   `internal/console/lifetimes_cutover.go:286-288`) and the gate's state
   is `unknown` or `draining` (`:78-81`; `current()`, `:271`), authorize
   answers **503** with `Retry-After: 60` and the existing sentence "the
   console is starting. try again in a minute" (`msgLifetimesStarting`,
   `:54`). A healthy lifetimes console is in that state for 60 to 70
   seconds after every start (`lifetimeSettle`, `:45`, counted from
   `started`, `:125`, in `activateWhenDrained`, `:212-231`; the watcher
   runs every 10 s, `:48`). The check comes before step 2, so it says
   nothing about any app, and before step 8, so the attempt is not spent
   and a reload after a minute succeeds. A console in another mode (host
   claims, or the gate's state `before`) is not "starting": it reaches
   step 6 and gets the neutral refusal.
2. **Attempt.** Some `__Host-carlos_signin_attempt` cookie on the request
   (any of the name that verifies) is a `T` whose MAC verifies under `k_a`,
   with `exp > now`, `a` equal to the query's `attempt`, and `h` equal to
   the query's `h`. Any failure → 400 "This sign-in link has expired. Go
   back to the site and sign in again.", with no link.
3. **Voucher and key.** `v` verifies over (`attempt`, `h`, `pk`, `state`)
   under the mesh key, current or next (`edgeproof.LoadKeys`,
   `edgeproof.go:132`, as the console already reads it,
   `internal/console/edgeproof.go:138`); `pk` parses as a P-256 point;
   `state` is 16 bytes hex. Any failure → the same 400.
4. **Destination, part 1.** (a) Syntactic: `h` is lower-case ASCII, has no
   port, no trailing dot and no userinfo, is a valid DNS name, and splits
   under the apps domain (`splitUnderApps`,
   `internal/domains/namespacealiases.go:38`, unexported; v1 exports it as
   `domains.SplitUnderApps` for the console, unchanged) into a prefix that is exactly
   one label and a valid app name, and a label. (b) The label is the sqid of
   an account (`accounts.sqid`), read directly; a namespace name is never
   resolved (R12.4). A namespace name cannot be read as a sqid: names that
   are sqid-shaped below seven letters, or are a sqid any account holds or
   held, are refused when chosen (`internal/domains/namespace.go:34-39`,
   `:96`). Any failure → **neutral refusal**.
5. **Membership** of that account: a `memberships` row, read by
   `Store.RoleContext` under the request's context
   (`internal/console/store.go:1583`; `Store.Role`, `:1578`, uses
   `context.Background()`, so a cancelled request would leave its lookup
   running). Not a member → neutral
   refusal. Operator or platform delegation does not count, because §6.2
   revokes only membership rows.
6. **Policy.** The `signin_gates` row for (account, app) is `issuable`
   (§5.2), **and** the console runs the lifetimes mode now
   (`s.lifetimesOn()`, `internal/console/lifetimes_cutover.go:309-311`;
   R12.8), **and** its deployment store promises atomic conditional
   writes (`release.HasAtomicConditionalPut(s.cfg.Releases)`, §4 item 14).
   A row completed before a restart into another mode, or onto another
   store, therefore issues nothing from the first request after the
   restart, before the finisher has set its `cause` (§4.4). Else neutral
   refusal, with the cause in the console log.
7. **Destination, part 2.** `h` must exactly equal the record host
   `<app>.<sqid>.<apps-domain>` of that row's app. No claim can shadow it:
   set refuses an app any claim names or targets (§4 item 4), and claim
   and path-map doors refuse while it is protected (§4). Else neutral
   refusal.
8. **Single use.** `INSERT INTO signin_attempts_used (attempt, expires)
   VALUES (A, T.exp)` must succeed; a primary-key conflict → the 400 of
   step 2. This is the flow's only SQL write, made only by a signed-in
   member of an account with an issuable gate, after every check above.
   The attempt is spent from here, whatever follows.
9. **Ordering.** Take `iat` = now, **then** re-check membership with
   `Store.RoleContext`. Not a member → neutral refusal. Reading the clock before the
   final check is what lets §6.2's post-commit stamp void this pass if the
   removal commits after it (§6.2).
10. **Mint** P with `h` = the record host (the sqid form) and `gid` = the
    row's `gid`.
11. **Seal** the JSON `{"p":P,"next":T.next}` to `pk`: ephemeral ECDH
    P-256, HKDF-SHA256 with info `"carlos-signin-v1"`, AES-256-GCM, AAD =
    `A || "\n" || state || "\n" || h`, where `h` is the request's `h`, which
    step 7 made the record host, the host the callback opens it on. A new
    small function beside
    `internal/appconfig/crypto.go`'s `sealWith` and `gcmFor` (`:188`,
    `:375`), with its own info string.
12. **Audit** (best-effort): `signin`, `signed in to <h> (console, sid
    <sid>)`.
13. **303** to `https://<app>.<sqid>.<apps-domain>/.carlos/signin/callback?s=<sealed>&state=<state>`,
    built from the validated components, never from the raw parameter.

The **neutral refusal** is a 403 page, byte-identical for every cause:
"You're signed in as <address>, which can't open this site."

**Why a substituted `pk` fails.**
- A key no edge generated has no voucher: V needs the mesh key (§3.4), so
  a forged or attacker-chosen `pk` fails step 3.
- A voucher binds `pk` and `state` to one `A` and one `h`. A different
  `A`, or another host's voucher, fails step 3 against the `T` of step 2.
- `T` is a console `__Host-` cookie MACed under `k_a`. It cannot be planted
  in a victim's browser, so a crafted authorize link opened by a victim
  fails step 2 unless the victim's own begin made that `A`.
- What remains is the victim's own `A` with a voucher the attacker got by
  calling `/key?attempt=A` themselves. That needs the attacker to read `A`
  from the victim's key URL (not logged, never in a Referer), get the
  victim's browser to authorize with the attacker's voucher before the
  victim's own authorize spends `A` at step 8 (the browser goes there within
  two redirects of begin, already signed in), and then read the victim's
  callback URL to use the sealed pass. An attacker who can read a
  browser's URLs and steer its navigation inside that window is outside
  this design's threat model, as is script on the app's origin (§2).

**What is read before membership.** Only the account row for the sqid in
`h` (step 4). Rev 4's namespace view and claim index reads are gone with
the namespace form (R12.4). Nothing from the lookup reaches the visitor:
every outcome is the neutral refusal.

### 3.6 Callback (edge)

`GET /.carlos/signin/callback` on a sign-in target (anything else, a closed
name included: plain 404, §9), so the pass cookie is only ever set on the
record host:

- some `__Host-carlos_signin_tx` cookie (any of the name that verifies) is
  unexpired, names this request's host, and has `state` equal to the
  query's;
- open `s` with that cookie's `sk` and AAD `attempt || "\n" || state || "\n"
  || host`;
- verify P (§3.7) against this route;
- set `__Host-carlos_signin` = P (`HttpOnly; Secure; SameSite=Lax; Path=/`,
  no `Domain`, `Max-Age` = exp − now), clear the tx cookie, and 303 to
  `gate.SafeNext(next)` on the sealed `next`, run again here, with a
  `/.carlos/` path becoming `/`.

Any failure gets the Sign-in page, 401, with a fresh start link. Nothing is
compared against a secret an attacker can guess, so there is no attempt
limiter. A sealed value taken from history, logs or a proxy is useless
without that browser's `sk`, and `sk` is gone after 10 minutes or one
callback.

Login CSRF (a member planting their own pass in a victim's browser) needs
the victim's tx cookie and console attempt cookie, which the member cannot
set. If it happens some other way, the victim sees what that member could
show them anyway. Accepted, as for the password gate.

A person who opens the start link in one browser and confirms the console's
email sign-in in another carries on in that other browser: the email link
signs in whichever browser confirms it and carries `next` on to
`/signin/begin` (`handleEmailLink`, `internal/console/emailsignin.go:392-397`,
`finishSignin` with `c.Next` at `:434`), so that browser's `begin` sets its
own attempt cookie and the flow completes there (round 6 Astra P3.1). The
10 minutes run from the moment `begin` sets the attempt cookie, after
console sign-in; an attempt older than that ends at the 400, and the person
goes back to the site. A stranger who clicks **Sign in** and completes a
first console sign-in gets a personal console account before the neutral
refusal (`handleHome`, `internal/console/server.go:3077-3086`). Both are accepted.

### 3.7 Every request (edge)

On a sign-in target, a `__Host-carlos_signin` cookie admits when (any
cookie of the name that verifies is accepted):

- the signature verifies under CARLOS_RELEASE_PUBKEY with the domain
  separator;
- `v == 1`, `exp > now`, `exp - iat <= 12 h`, and `iat < now + 5 min`
  (clock skew, as door keys);
- `a`, `p` and `h` equal the route row's account, app and host, and the
  request's normalised host equals that host (a closed name never admits,
  §3);
- `gid` equals the gate id in the route row's `signin` column (§5.2);
- the account's revocation list is **current** (§6.3: present,
  signature-verified, naming this account, `now + 5 min < valid_until`,
  checked at this admission), and it has no entry for `sub` with `at >= iat` and no
  account-wide entry with `at >= iat`.

Then every platform cookie is stripped (§9) and the request goes on.
Otherwise the response is the Sign-in page, 401 (`HEAD` gets no body).
Verification is one Ed25519 check and map lookups, with no console call.

`POST /.carlos/gate` on a sign-in target gets the Sign-in page, 401, with no
bcrypt compare and no limiter token (today it is special-cased before the
gate, `edge.go:2686`, `:2736`).

### 3.8 The Sign-in page

It belongs to the `login.html` family: no product name, no logo. It has a
heading, a line naming the host, and a **Sign in** button linking to
`/.carlos/signin/start?next=<path>`. On a closed name (§3) and wherever §9's
`Direct` rule withholds it, the page has no button and no link; on a
closed name it names the record host, from the alias entry, as plain text.
`Cache-Control: no-store`,
`Referrer-Policy: no-referrer`, `X-Robots-Tag: noindex, nofollow`. The edge
never redirects to the console on its own: a monitor or `curl` sees the
401, and an XHR is never sent cross-origin. Copy is reviewed before it is
written.

## 4. The v1 shape and its refusals

**Shape (R8a).** The app has exactly one instance record, whose host is
`<app>.<sqid>.<apps-domain>`. No separate minted platform row exists for it:
the domains pass does not mint a host that a route already holds
(`domains/reconcile.go:425`). Sign-in is served only on that host; its
namespace-derived form is a closed name (§3; R12.4 narrows R8a's served
names for v1). A static app's canary channels may mint
`<channel>.<app>.<sqid>.<apps-domain>` rows (`domains/reconcile.go:492`);
the #1760 fold refuses those for a gated app on current boxes, and the
floor requires every platform box of the deployment to be at or above
v0.52.0, the first release with #1760, whatever it serves or lists (§8).

The set door (§5.3) refuses with 409 and a cause when:

1. the app does not have exactly one record (instance or sidecar: an app
   with any sidecar record is refused), or the record's host is not
   `<app>.<sqid>.<apps-domain>`;
2. the record would fail the sign-in shape (§4.1), or carries a move in
   flight (`Move`), an unfinished seed (`Seed.Unfinished()`) or
   maintenance;
3. the app has any pending allocation, retirement or migration
   (`PendingLifetimesForApp`, `internal/console/lifetimes_store.go:226`;
   `PendingRetirements`, `:379`, filtered to the app; and
   `PendingMigrations`, `:407`, likewise);
4. any domain claim names the app, or any claim's `Paths` targets its host.
   Claims are read with `ClaimCache.ListWithUnread`. An unread claim gives
   503 with a generic message; the claim key goes to the log, not the
   member;
5. the app is the console's control-plane app, or its host is a console
   hostname;
6. the console origin is not `https`, or the deployment does not set
   `CONSOLE_RESERVE_PLATFORM_DOMAINS`;
7. the console holds no signing key, no deployment bucket (as door keys
   check, `internal/console/apidoorkeys.go:184-190`) or no readable mesh
   key; 503;
8. the floor check fails (§8): any router channel pointer, or any platform
   box of the deployment (every edges file's box), is below
   `SigninGateFloor`, stale, ambiguous, future-dated or unreadable, or
   reports no parseable release, or could still be rolled back below the
   floor by an unfinished system apply (its `prev_release` is neither
   `"none"` nor at the floor, and `apply_finished` is not true; rev 8,
   round 7 Astra P1.1, Fable P2-1);
9. **the password-gate precondition (R9, R10.5, R12.2, R12.3)** fails
   (§4.2): the 65-minute wait, the change index continuous since the
   touch, no other record of the app removed since the touch (no
   retirement settled and no deletion noted), and the lifetimes mode
   throughout;
10. the console does not run the lifetimes record-lifecycle mode (§4.4);
11. the app has an expiry (`apps.expires_at > 0`), is trashed or is
    restoring (§4.4);
12. **the 32-account cap** (§6.3): some box that may serve the record by
    placement scope (§8, the cap set) would then serve sign-in targets for
    more than 32 accounts. **When no box positively serves the record**
    (§8, the serving set: placement, pools and `accepts_inbound` all known
    and admitting it), set is refused (R12.1); the floor of item 8 covers
    every box regardless;
13. the app's `signin_gates` row has an earlier change still finishing
    (`done_gen < gen`): its finisher's index bump (§5.2) must not land
    inside the wait §4.2 judges;
14. **the deployment store does not promise atomic conditional writes
    across processes** (round 5 Astra P1.4). Every compare-and-swap this
    design relies on (the record writes in `WriteRecord`, the touch and the
    converge; the change index's read-modify-CAS; the list publish) is
    raced by writers in other processes: box agents, a bucket-mode CLI.
    The check is the store's own marker, as the console's conditional
    config write already uses it (`internal/console/apiconfig.go:461`):
    `release.HasAtomicConditionalPut(s.cfg.Releases)`
    (`internal/release/store.go:201-213`), true only for a store that
    implements `release.AtomicConditionalStore` (`:186-199`). `*S3Store`
    does (`:1218-1221`: the bucket evaluates If-Match); the console's timed
    S3 store is still a `*release.S3Store` (`TimeS3Store`,
    `internal/console/perfs3.go:21-24`). `DirStore` deliberately does not:
    its check and replace are one step only under a mutex inside one store
    instance (`store.go:194-196`), and the console builds one for
    `CARLOS_DEPLOYMENT_DIR` with the change index on
    (`cmd/console/main.go:1125-1128`). A prefix store answers for the
    store beneath it (`store.go:206-209`). Refused with 409 ("this
    deployment's store cannot hold a sign-in gate"). Issuance (§3.5 step
    6, §7) checks the same, and every sign-in store writer checks it
    **before its first write** and writes nothing on such a store (§5.2,
    §6.1; round 6 Astra P1.3).

**A repeated set (round 5 Astra P2.4).** After authorization and before
any of the above, `lifetimesAdmit` included (so also while the console is
starting; the answer reads only SQL), set reads the app's `signin_gates`
row (round 6 Fable P3-4). If its `state`
is already `on`, set changes nothing, touches nothing and runs no
precondition: it answers 200 with the row's state (`on`, or `on
(pending)` while `done_gen < gen`, with any `cause`). A retry of a set
whose response was lost therefore returns its status and never restarts
the wait (completion zeroed `gate_since` by design, §4.2, so running the
preconditions again would touch and refuse). Clear does the same for a
row already `off`, and answers 200 `off` for an app with no row. Same-state
calls do not bump `gen` (§5.2).

**How set runs (R11.8, R12.6).** Set is admitted as a mutating lifetimes
unit (`lifetimesAdmit(ctx, true)`, `internal/console/lifetimes_cutover.go:292`),
so it is refused while legacy units drain (`:150-153`). Its bucket reads
happen before it takes the shape lock, and every phase has a stated bound:
1. With no lock held, set checks everything above once (a fast refusal).
   If the record's `gate_since` is 0, or item 9's continuity, removal or
   mode evidence fails (§4.2), it makes the §4.2 touch, as a separate
   operation (the shape lock shared, then the app lock), and refuses,
   saying when to try again. **When the touch stops because a removal or
   the console's activation is too recent** (§4.2, round 6 Fable P2-2),
   set answers 409 with `Retry-After: N`, N at most 32 seconds, and "a
   record of this app was removed, or the console started, moments ago;
   try again in N seconds", not the 65-minute message: a set after N
   seconds touches and starts the wait.
2. It takes `signinFloorMu` (blocking; set holds nothing else) and makes
   the §8 floor and cap reads, the §4.2 change-index read, and a first
   claim read for item 4 under it, all within **one 20-second deadline**
   (each read also has its own 5 seconds); past it, set releases the lock
   and answers 503. It keeps the ETag of the app's record that the cap's
   serving set was judged for. The claim read goes through
   **`s.signinClaims`, a `domains.ClaimCache` of set's own** (round 5
   Astra P2.1), used by nothing else and only while `signinFloorMu` is
   held, never through the console's shared `s.claims`. It starts cold at
   each console start, and its first read is one GET per claim, one after
   another (`internal/domains/claimcache.go:173`), so with some hundreds of
   claims the first set after a start may answer 503; entries read before
   the deadline are kept (`:200`), so a retry gets further (round 6 Fable
   P3-2).
3. It tries the shape lock exclusive (§4.3: `TryLock`, never queued) and,
   holding both, re-checks under **one 8-second deadline for the whole
   hold**: one LIST and one GET of the app's records (items 1, 2 and the
   record's `gate_since` for item 9), which must show the one record with
   the ETag kept in step 2, so item 12's cap still holds for it (item 8's
   floor does not depend on the record); one
   `s.signinClaims.ListWithUnread` for item 4 (one LIST, plus one GET per
   claim body changed since step 2's read,
   `internal/domains/claimcache.go:147-173`); then SQL and memory for items
   3, 9 (retirements, the deletion note and `onAt`), 10, 11 and 13, as
   below. Items 5 to 7 and 14 (control-plane app, console origin, keys,
   store) are judged in step 1 only: they are configuration, and a key
   lost since then only makes key and authorize answer 503. The SQL reads
   and the `state = 'on'` write are one transaction under the same
   deadline (below); it commits only if every check passed before the
   deadline.

**The SQL in the hold is one transaction under the deadline (round 6
Astra P2.1; rev 8, round 7 Astra P1.3).** The console's database has one
connection (`db.SetMaxOpenConns(1)`, `internal/console/store.go:123`), and
the existing pending-work helpers take no context (`allocationsOrdered`,
`PendingRetirements` and `PendingMigrations` call `s.db.Query`,
`internal/console/lifetimes_store.go:176`, `:357`, `:408`), so a call to
them could wait for the connection past set's deadline while every door
waits for the shape lock. Set does not call them inside the hold. Rev 7
took the connection with `s.db.Conn(ctx)`, which does not compile:
`Store.db` is a `sqlHandle` (`store.go:55`), whose methods
(`internal/console/store_gate.go:117-128`) include `BeginTx` and
`QueryRowContext` but no `Conn`, and reaching for `Store.rawPool` from a
sign-in file fails `TestClaimSQLSeamCallers`
(`internal/console/claim_sql_census_test.go:29-40`, which allows the raw
handles only in `store.go` and `store_gate.go`). So, after its store
reads, set opens **one transaction, `s.db.BeginTx(holdCtx, nil)`**, where
`holdCtx` is the hold's 8-second deadline, and runs in it, each statement
with `holdCtx`:
- **one app-scoped `EXISTS`** over `host_allocations`,
  `record_retirements` and `record_migrations` for a row of
  (account, app) in state `pending` (item 3), with `QueryRowContext`;
- one read of the latest `settled_at` of the app's retirements for any
  other host (item 9), and one of the app's row in `apps` and in
  `signin_gates` (items 11 and 13), with `QueryRowContext`;
- if every check passed, the **conditional write**: `UPDATE signin_gates
  SET state = 'on', gen = gen + 1, gid = ?, ... WHERE account_id = ? AND
  app = ? AND gen = <the gen read above>` (or the row's `INSERT`), with
  `ExecContext`; then `tx.Commit()`.

All of it lives in **one function that takes the `*sql.Tx` and no
`*Store`** (`signinSetHoldTx`), so nothing inside the hold can reach
`s.db` and wait on the connection the transaction already holds (round 7
Fable P3-2); a guard test pins that the function's parameters include no
`*Store` and that its body makes no context-free `Query`, `QueryRow` or
`Exec`. The deletion note, `onAt` and the mode (items 9 and 10) are
memory, read before the transaction.

**What the deadline does.** `BeginTx` waits for the one connection under
`holdCtx`; a connection not free by the deadline ends the hold. Every
statement runs under `holdCtx`, and the driver interrupts a running
statement when its context ends (`modernc.org/sqlite` v1.55.0,
`interruptOnDone`, `sqlite.go:75-111`). When the deadline passes before
the commit, `database/sql` rolls the transaction back and `Commit`
returns the context's error: nothing is committed, both locks are
released, set answers 503, and a retry starts at step 1. Two waits can
outlast the deadline, and the bound counts both, never together: a
statement already inside SQLite's busy wait for the write lock when the
deadline passes returns within `busy_timeout`, 5 seconds
(`store.go:127`), whether or not the interrupt cuts it short (this spec
does not rely on that), and then rolls back; and a `Commit` begun before
the deadline runs to its end. That commit waits for no lock: in WAL mode
(`store.go:128`) the `UPDATE` already took SQLite's write lock under the
deadline, so the commit is one append to the log of the pages it wrote.
There is no detached context anywhere in the hold. (Moving the SQL before
the shape lock was the other choice; it was not taken, because item 3 and
item 13 must be judged under the exclusive hold, where no door can begin
new pending work.) Step 1's fast refusal may use the existing helpers:
nothing waits on it.

**SQL census.** The transaction is on `s.db`, the handle every console
file uses, so it is inside the claim gate's seam rules unchanged; on a
claims console (where `s.db` would be the bound view) set has already
refused (§4.4). `signin_gates` is classified app-scoped and the other
sign-in tables `NonApp` in the table classification
(`store_gate.go`, "table classification"), as §5.2 says.

**Every wait inside the hold is under its deadline.** The shared claim
cache holds its mutex while it reads changed claim bodies
(`claimcache.go:156-157`), and a settings page reads through it
(`internal/console/appsettings.go:791`), so a set that waited on it could
outlive its context while every door blocked (round 5 Astra P2.1). Set's
own cache has no other user: its mutex is taken only by set, and set runs
one at a time under `signinFloorMu`, so the mutex is always free. The
other waits in the hold are store calls run with the deadline's context,
the transaction and statements above, and short in-memory mutexes never
held across I/O (the cutover gate's for `onAt`; the deletion note's,
`internal/console/remoteinstances.go:873-881`). So the hold ends at its
8-second deadline, or up to 5 seconds after it when a statement was in
SQLite's busy wait (then rolled back), whatever any other door is doing:
**at most 13 seconds**, the one step outside any deadline being a commit
begun before the deadline, which waits for no lock (above).

A record ETag that differs in step 3 means the app changed (a move, a
seed, a rewrite) since its serving set was judged: set releases both locks
and starts again at step 1, once; a second mismatch is a 503 ("the app
changed while the gate was being set; try again"). A deadline that passes
in step 3 releases both locks, commits nothing, and answers 503. A check
that fails in step 3 (item 9 included, for example a deletion noted
between step 1 and step 3) rolls the transaction back, releases both
locks and answers 409 with step 1's message; it makes no touch there
(the touch needs the shape lock shared), and the next set's step 1
touches (round 7 Fable P3-3). The touch and the finisher's converge are
each admitted as a mutating lifetimes unit, like set, and make their
record writes under `s.recordCtx` (`internal/console/lifetimes_cutover.go:301-306`)
like every other record write on a lifetimes console (round 7 Fable
P3-4).

**What other operations see meanwhile.** A door, on any account, that
arrives during the exclusive hold waits in `RLock` for at most that hold,
13 seconds, then runs; it never fails because of it. Outside the hold
nothing waits on set (console SQL waits for the one connection only while
the hold's transaction is open). A channel publication waits
on `signinFloorMu` for at most set's whole lock span: 20 s of reads, 2 s
of `TryLock` retries (§4.3) and the hold, so 35 seconds.

While the app is **protected** (§5.2), these doors refuse with 409 (`turn
the sign-in gate off first`), each checking under its shared hold of the
shape lock (§4.3):
- domain attach, and path-map writes naming the app or targeting its host;
- instance and sidecar create (including import,
  `internal/console/apiinstanceimport.go`), instance delete and move;
- placement, tunnel, link and replication changes;
- the instance PATCH when it changes `Addrs`
  (`internal/console/apiinstances.go:3169-3178`) or the password gate
  (`:3241`, `:3255`);
- share create on either of its names;
- app rename, account move (`console migrate-app` refuses inside its SQL
  transaction; `carlos accounts migrate` stops before copying a record that
  carries `signin`), trash and purge;
- the app TTL door (`setAppTTL`, `internal/console/apitemporary.go:299`),
  §4.4;
- the per-host password doors (`internal/console/appsettings.go:1239`);
- the legacy gate-pass door (§7).

**Deletion and retirement paths.** None may remove a protected app's
record. Set runs only in the lifetimes mode (§4.4), so the paths are that
mode's, each refused at its door or by a backstop:
- the instance delete and remote delete doors, and app trash and purge
  (whose record retirements run through `claim_retire.go` and
  `claim_purge.go`): refused at the door, above;
- the expiry worker's automatic trash and purge
  (`internal/console/expirypass.go:212`, `:301`): it skips a protected app
  (§4.4), and set refuses an app with an expiry or in the trash, so a
  protected app is never trashed and so never purged;
- a retirement (`retireRecordWithLifetime`) is begun only by those doors,
  so none begins while protected, and set refuses while one is pending
  (item 3). Its recovery writes a tombstone through `WriteRecord`
  (`lifetimes_retire.go:366`), which refuses a tombstone of a record
  carrying `signin` (§4.1);
- every console physical delete of an instance record goes through
  `s.deleteRecordIfMatch` (`internal/console/remoteinstances.go:888`). The
  three direct `release.DeleteIfMatch` calls on a record key are moved onto
  it: `seedfinish.go:155`, `apiinstanceimport.go:1181` and
  `retireLegacyInstanceRecord` (`hostclaimops.go:73`, legacy mode). It
  takes the caller's shape-lock hold (§4.3) and refuses a protected app
  with one SQL read. A guard test fails on any other `release.DeleteIfMatch`
  of a `provision.RecordKey` in `internal/console` outside the claim-mode
  files (`claim_*.go`), which never run on a console where set is allowed;
- the claim chain's and the legacy mode's other deletes
  (`internal/hostops/record.go:121`; `provision.RetireRecord` to
  `provision.DeleteRecord`, `internal/provision/retirement.go:64-70`,
  `internal/provision/provision.go:2993-2994`) are not reached for an
  instance record on a lifetimes console (`retireHostRecord`,
  `hostclaimops.go:16-44`, sends instances to `retireRecordWithLifetime`);
- `hostops` purge (`internal/hostops/purge.go:131`) is reached from the
  console's purge door (refused) or by an operator on a box (R6).

### 4.1 One shape check, in the one write primitive

`provision.WriteRecord` (`internal/provision/record_sequence.go:125`) is
"the only record-key Put primitive", and that is pinned: the B8 census
fails on any other record-key Put (`internal/provision/plan9_b8_census_test.go:320-326`).
Every writer reaches it: the console's direct calls, the narrow setters
(`provision.SetRecord*`, through `updateRecord`, `provision.go:1132` and its
`WriteRecord` call at `:1212`), `hostops` (`internal/hostops/create_effects.go:103`,
`console_move_grant.go:205`, `record_sequence.go:49`) and every box writer
in `internal/host`. It already carries guards that hold for every writer
(`replicaFieldsFixed`, `runtimeFixed`, `checkKindUnchanged`,
`record_sequence.go:143-187`). The sign-in rule joins them.

**The shape** is one function, `provision.validSignInShape(rec)`, called by
`ValidateShape` (`internal/provision/provision.go:710`) for any record
carrying `SignIn`, and by `WriteRecord`. It holds when `Gate != ""`;
`SignIn.Gen > 0`; `SignIn.GID` is 32 hex; `SignIn.Console` is an https
origin with nothing but a host; the host begins with `<App>.<Account>.`
(the apps domain is not known to `provision`, so a label count cannot
work; the set door checks the rest, §4 item 1); `Addr` and `Addrs` are
empty; the record is not fleet-placed
(`registry.FleetPlacement(rec.Region)` false, `FleetBox` empty); and it is
not replicated or HA (`Role != "replica"`, `Replicas` empty,
`ReplicaAssignment` nil, `HA` false). Tunnel and link bindings are console
SQL, not record fields; their doors refuse while protected (§4).

**The write rule**, `signinFixed(ctx, before, body)`, inside `WriteRecord`
beside `runtimeFixed`, checked on the body handed in and on the bytes `Put`
stores:
- a body carrying `signin` must pass `validSignInShape`;
- a write that adds, removes or changes `signin`, or changes `Gate` or
  the host while `before` carries `signin`, is refused with
  `ErrSigninProtected` unless `ctx` carries `provision.WithSigninConverge`,
  which only `convergeSigninGate` creates (a guard test pins its one call
  site);
- a create (`before` = `{}`) carrying `signin` is refused, converge or not:
  the converge never creates, so a copy, import, restore or migration can
  never land a sign-in record;
- a tombstone of a `before` carrying `signin` is refused: the converge
  never retires.

So a fleet-placement, replica, coordinator, move or region write by the
console, `hostops` or a box, on a record carrying `signin`, either keeps
the shape or is refused, with no SQL read. `WriteRecord` does not run the
whole of `ValidateShape`: records written before some of its rules would
become unwritable.

**Guard tests.** (1) The B8 census already pins `WriteRecord` as the only
record-key Put. (2) A new test drives `WriteRecord` with a `before`
carrying `signin` and, in turn, each shape-breaking body (an `Addr`, a fleet
region, a `FleetBox`, a replica assignment, `HA`, a changed host, a changed
`Gate`, a dropped `signin`, a tombstone) and a create carrying `signin`;
every one is refused, and the same writes with the converge context pass
only for `Gate` and `signin`. (3) A test reaches the rule through one
narrow setter in `provision` and one `hostops` writer, to show the path.

What `WriteRecord` cannot see is the second record: a create of a new
record carrying no `signin`. That is refused at the door (instance and
sidecar create, import), and a lifetime **recovery replay**
(`allocRecordLocked`, `internal/console/lifetimes_create.go:495`, which
already judges replays under the app lock at `:500`) refuses one for a
protected app under its shared hold of the shape lock; a refused replay
stays pending and is judged again each pass. Set and completion refuse
while the app has any pending allocation (§4 item 3), so no allocation
begun before activation can land a record after it.

`Backing` lives only on the registry route (`registry.go:312`), not in the
record, so neither the console nor `WriteRecord` can check it. It stays an
operator rule (R6), beside `carlos route` bindings and DNS overrides.

### 4.2 The password-gate precondition (R9, R10.5, R12.2, R12.3)

A password-gated app publishes no asset block
(`internal/host/assetpolicy.go:325`: `r.Gate != ""` returns nothing).
A far edge serves a remote asset hit only on a block whose authority time
`at` passes `AssetsFor` (`internal/edge/homemap.go:1432`): refused when its
age is **over** one hour (`assetsFreshFor`, `:1402`) or it is more than
five minutes ahead (`assetsFutureSkew`, `:1408`). A block's `at` is the
start of the home box's last complete reconcile pass for the app
(`internal/host/assetauthority.go:11-26`).

**Cached reads (R11.3).** With the change index armed, a pass does not
read the bucket: it reads the record view's snapshot, refreshed at the
start of the pass (`viewStore`, `internal/host/reconcile_filter.go:80`;
`internal/host/changeindex.go:136-154`), and the asset authority is given
the pass's start, taken before that refresh (`reconcile_filter.go:64`,
reported at `:153`). A refresh re-reads only the scopes whose generation in
`control/changes.json` moved (`RecordView.Refresh`,
`internal/provision/recordview.go:129-158`, which polls the index with a
conditional GET each time). The generation is moved by a hook after each
store write that logs and swallows its own failure (`bumpAfterMutation`,
`internal/release/changeindex.go:192-207`). So a password write whose bump
failed leaves the old, ungated record in every armed box's view until the
backstop rebuild (`release.ChangeIndexBackstop`, 30 minutes ±10%,
`internal/release/changewatch.go:17`; `recordViewBackstopLoop`, `internal/host/changeindex.go:177`),
and longer if that rebuild fails. A pass that starts after `T_w` can then
apply the ungated record and publish a public block with an `at` after
`T_w`. The existing test `staleView` (`internal/provision/recordview_test.go:1016`)
builds exactly that view.

Adding the cache's bound to the window does not work: a failed rebuild
has no bound. The conservative choice is taken instead: **`gate_since` is
taken only after a confirmed bump of the record's change scope**, a call
that returns the error instead of swallowing it.

**The confirmed bump, floored at the clock (R12.2).** The index has no
incarnation. A missing object reads as an empty index
(`readChangeIndex`, `internal/release/changeindex.go:110-113`) and the next
bump creates it with every counter from 0, while a view re-reads a scope
only when the observed generation is above the one it applied
(`recordview.go:147`, `have < gen`). So after a recreation, an armed box
whose applied counter for the app's scope is above the new counter would
not re-read on a `+1` bump, and could keep an ungated record while the
console's bump "succeeded" (round 4 Astra P1.2). The confirmed bump is
therefore a new call, `release.BumpChangeIndexPast(ctx, s, key, floor)
(uint64, error)`: the same read-modify-CAS as `bumpChangeIndex`
(`changeindex.go:138-179`), which sets the key's scope to `max(gen + 1,
floor)` and returns the value it wrote. The sign-in code passes `floor` =
the console's wall clock in unix nanoseconds, read just before the call,
at the touch (below) and at completion (§5.2), and nowhere else; a guard
test pins those call sites. That value is about 1.8 × 10^18, inside both
`uint64` (`ChangeIndex.Entries` is `map[string]uint64`, `:33-38`, which
`encoding/json` round-trips exactly) and `int64`. No reader changes.

Two properties follow, given the console clock never steps back (§3.1):
- **It passes every value a view can hold.** A generation any view ever
  applied for the scope, in any incarnation of the object, came from `+1`
  bumps (each a store CAS), or from an earlier floored bump at console time
  `t0` followed by `k` such bumps. `+1` bumps alone stay many orders of
  magnitude below 10^18, and `t0` in nanoseconds plus `k` is below any later
  `t` in nanoseconds, since `k` CAS round trips take far more than `k`
  nanoseconds. So after the bump every armed view is behind the scope and
  re-reads it, whatever happened to the object before.
- **It makes a later recreation visible.** A recreated object restarts the
  scope at 0, and ordinary writes move it by 1; it cannot climb back to a
  clock value. If the scope's generation at set is at least the value the
  touch wrote, the object has not been recreated since the touch. The
  exception would be a recreation followed by another floored bump of the
  same scope; the only callers are a touch, which resets the evidence
  before it bumps (below), and the finisher of this app's row, which set
  refuses while it is unfinished (§4 item 13). One finisher bump can still
  follow a record that kept its pair: set commits `on`, a clear arrives
  before the converge, and the `off` finisher bumps a record that still
  has its password and its `(gate_since, gate_index_gen)`. A recreation
  before that bump is then hidden from the next set. It is harmless: the
  first set passed the continuity check, so no recreation came in its 65
  minutes, and by then every armed view had rebuilt from the gated record,
  which no later write has ungated (an ungating write zeroes the pair).

**Armed or not.** The console cannot see which boxes read through the
index: arming is each box's own `CARLOS_CHANGE_INDEX=read`
(`internal/host/changeindex.go:32-34`; never on a fleet box, `:66-68`), and
nothing the console reads publishes it. So the argument below covers both
kinds of box and set never asks. An unarmed box, or an armed one whose
view cannot vouch (a failed refresh or an incomplete snapshot), reads the
bucket live: `viewStore` hands back the live store
(`internal/host/changeindex.go:136-154`) and the pass walks it
(`reconcile_filter.go:80`). An index never created is the ordinary absent
case: the touch's bump creates it (a create-only CAS), and set reads it
like any other.

**Why 65 minutes bounds it.** Let `T_w` be the write that made `Gate`
non-empty and `T_b` the moment `release.BumpChangeIndexPast` on the
record's key returns nil with value `g_t`, after the console read the gated
record (so `T_w < T_b`).
- A box with no armed view, or whose view cannot vouch, reads the bucket
  after its pass starts; a pass that read the record ungated read it
  before `T_w`, and started earlier.
- A box with an armed view: a pass that starts at or after `T_b` refreshes
  after `T_b`. With the object not recreated since `T_b`, the scope's
  generation is at least `g_t`, above everything the snapshot applied
  before `T_b`, so it re-reads the app's records, now gated; a snapshot
  that had already applied a generation of at least `g_t` read them after
  its own poll, also after `T_b`. A pass that starts before `T_b` reports a
  start before `T_b`.
- A recreation between `T_b` and set is refused by the continuity check
  below. One after set cannot reach back: by set, over 65 minutes after
  `T_b`, every armed box has started at least one backstop rebuild after
  `T_b` (every 27 to 33 minutes on its own goroutine,
  `recordViewBackstopLoop`, `internal/host/changeindex.go:177-199`), which
  re-reads every scope (`rebuildLocked`, `recordview.go:264-306`) and so the
  gated record. A rebuild that fails leaves the view incomplete
  (`recordview.go:273-282`), so passes walk the bucket; one that hangs holds
  the view's lock, so no pass completes on it. A stale view only repeats
  what it read, and what any view read after `T_b` is gated.

So every public block has `at < T_b` on the home box's clock. Passes after
`T_b` read the gate and publish no block. A far edge accepts a block until
its own clock passes `at + 1 h` (inclusive, the check is `>`). The home
box's clock may lead the far edge's by up to the 5 minutes
`assetsFutureSkew` treats as ordinary drift; a larger lead is a clock
failure, outside R9's healthy boxes. So every far edge has stopped
accepting every public block once its clock passes `T_b + 60 + 5 = T_b +
65 min`. The console's own clock is assumed NTP-synced with the boxes to
well within that budget, as door keys and the revocation list already
assume. Set therefore requires `now - since > 65 min`, where `since` is a
console time read after `T_b`.

**The evidence lives in the record**, as `gate_since` (unix seconds) and
`gate_index_gen` (the generation the touch's bump wrote), and
`WriteRecord` keeps both, so every writer at the floor is covered and the
history cannot break unseen:
- when a write changes `Gate` (including a create, so a new incarnation
  starts over), `WriteRecord` sets both to 0, unproven;
- when `Gate` is unchanged, it carries `before`'s values; a writer's own
  values are ignored, as `record_seq` is set by the primitive and not the
  caller;
- the only ways to set them are the two writes of a **touch**, each
  accepted only when `before.Gate == body.Gate != ""`:
  - a **reset**, a write with `provision.WithGateReset()`, which sets both
    to 0;
  - a **stamp**, a write with `provision.WithGateSince(t, g)`, accepted
    only when `before` has both at 0, so a stamp always follows a reset
    (or a `Gate` change, which zeroes them too).

  The console, holding the shape lock shared and the app lock, and only
  on a store that passes `release.HasAtomicConditionalPut` (§4 item 14;
  on any other store the touch writes nothing, and set refuses anyway):
  1. reads `t_l` = now, then the record (gated) with its etag, and **lists
     both record families of the app live**, `provision.RecordsPrefix`
     and `provision.SidecarsPrefix` (`internal/provision/provision.go:439`,
     `internal/provision/sidecar.go:128`); it stops (no touch) unless the
     only record is this one, a tombstone counting as removed. It also
     stops, before any write, as **too recent** if the app's deletion
     note, any `settled_at` of a retirement of the app for another host,
     or `onAt` is at or after `t_l - 31 s`, or if `onAt` is unset (the
     console's lifetimes gate is not on; set has already refused on item
     10 then, so only a password door's touch, which skips, reaches this
     case, and it has no `Retry-After`; round 7 Fable P3-5);
  2. **resets**: unless the record already has both at 0, writes the reset
     as a CAS on the etag of (1), and stops if that fails;
  3. reads `t0` = now and calls `release.BumpChangeIndexPast` on the
     record's key with floor `t0` in nanoseconds and a 10-second deadline,
     which returns `g`, and stops if that fails;
  4. reads `t` = now, after `T_b`, and stops if `t - t_l > 30 s`. It reads
     the three times of (1) again and stops as **too recent** if any is at
     or after `t - 31 s` (a removal noted, or a retirement settled, during
     the touch), stamping nothing (round 6 Fable P2-2);
  5. **stamps** `(t, g)` as a CAS on the etag the reset (or read (1))
     left, so nothing came between.

  Stopping at any step leaves no stamp (after step 2, the record holds
  `(0, 0)`) and the caller is told to try again; a lost CAS starts again
  at (1). Step (4)'s limit gives
  `gate_since - 31 < t_l <= t0`, which the removal rules below rely on.

  **Why the touch checks the removal times itself (round 6 Fable P2-2).**
  Set requires those three times to be before `gate_since - 31` (below). A
  stamp written while one of them is at or after `t - 31` could never
  pass: the next set would find the rule failing against the new
  `gate_since`, touch again, and restart the 65-minute wait, so an owner
  who deleted a sidecar and asked for the gate ten seconds later would be
  told to wait 65 minutes and then be refused. The touch therefore stops
  as "too recent" instead, and set answers a short retry (§4 step 1):
  `Retry-After: N` with N = (the latest of the three) + 32 - now, at most
  32 seconds. A set after it touches with a `t` that the times already
  pass, and the wait it starts is the one that passes at 65 minutes. The
  password doors, whose touch is best effort, skip it on "too recent" as
  on any failed step; the next set touches.

**Why the reset comes first (round 5 Astra P1.1).** Rev 5 bumped first and
then wrote the evidence. If that write failed after a bump, the record kept
the previous touch's pair while the index now showed a generation above
it, so the next set could certify an interval the old pair never covered:
1. touch A completes: the record holds `(s1, g1)`;
2. the index is recreated before an armed box observes `g1`; the box's
   applied counter is above the new one, so it keeps its ungated snapshot
   and publishes public blocks dated after `s1`;
3. set sees the scope below `g1` and re-touches: rev 5's bump raises the
   scope to `g2 > g1`, and the evidence write then fails;
4. the next set sees `(s1, g1)` and a scope of at least `g1`, and passes
   at once, while a far edge still accepts a block from step 2.

With the reset first, every interruption of step 3's re-touch leaves the
next set nothing to certify:
- the reset fails: nothing was bumped, the record still holds
  `(s1, g1)`, the scope is still below `g1`, and the next set sees the
  same break and re-touches;
- the reset lands and the bump fails, or the bump lands and the stamp
  fails: the record holds `(0, 0)`, and the next set touches and refuses
  (`gate_since` is 0).

The only other floored bump is the finisher's, which set refuses while it
is unfinished (§4 item 13; the one harmless `off` case is above). So a pair in a record was always written by
the stamp of the same touch whose bump returned it, after that touch's
reset: the record proves exactly the interval since its own touch.

Both fields go through the same prepared-body update as `record_seq`,
applied before the `exact` comparison and the nested-call check
(`internal/provision/record_sequence.go:152-159`), so a nested call that
presents the prepared bytes still matches.

**Continuity since the touch (R12.2).** Set reads `control/changes.json`
(`release.ReadChangeIndex`, `changeindex.go:106`; §4 step 2) and requires
the generation of the record's scope, `apps/<sqid>/<app>`, to be at least
`gate_index_gen`, and `gate_index_gen` to be non-zero. An absent index, an
unreadable one or a lower generation means the index was recreated or
lost since the touch, or its continuity cannot be shown: set makes a new
touch and refuses, saying the wait has restarted. Runbook (round 5 Fable
P3-4): after a scope was floored, a recreated index's ordinary `+1` writes
cannot pass an armed view's applied value (`recordview.go:147`), so the
view sees the app's later writes only at its next backstop rebuild, which
resets the applied values (`recordview.go:287-297`); after recreating the
index, restart the agents or wait one backstop.

**One record throughout the wait (R12.3).** Asset authority is per
hostname: a far edge can serve a warm asset of a second, ungated record
of the app under that record's own host, from a block its home box
published, without asking it (`internal/host/assetpolicy.go:318`,
`internal/edge/homemap.go:1425`). So the one-record shape must have held
for the whole wait, not only at set. A record of either family counts: a
sidecar host publishes no asset block (`assetpolicy.go:319`), but R12.3
asks for exactly one record, so an app that had a sidecar during the wait
is refused like one that had a second instance (round 5 Astra P1.3). The
console's own evidence, on a lifetimes console:
- **Retirement rows (R12.3, kept).** Every lifetimes retirement is a
  `record_retirements` row (`BeginRetirement` and
  `BeginCancellingRetirement`, `lifetimes_create.go:599-601`,
  `internal/console/lifetimes_retire.go:188`, `:213`), which writes its
  tombstone (`lifetimes_retire.go:366`) before the row leaves `pending`.
  Rows carry `created_at`, the begin time, but no settle time; rev 5 adds
  `record_retirements.settled_at INTEGER NOT NULL DEFAULT 0`, set by
  `setState` (`internal/console/lifetimes_store.go:131`) in the same
  UPDATE that moves a row out of `pending`; the migration backfills rows
  already settled with its own time, an upper bound. Rev 5 said every
  console removal is such a row; that is wider than the code (round 5
  Fable P3-2). Only `Family == "instance"` reaches a lifetimes retirement
  (`retireHostRecord`, `internal/console/hostclaimops.go:32-36`); a
  sidecar goes to `provision.RetireRecord` in every mode (`:44`, from
  the sidecar delete door, `internal/console/apisidecars.go:555`); and a
  stale or corrupt body the slot does not vouch for is deleted on its
  ETag with no row (`lifetimes_retire.go:218`; also `lifetimes_create.go:420`,
  `:428`, `:470`, `lifetimes_migrate.go:238`).
- **The deletion note (new in rev 6), which covers every family and
  path.** `noteRecordDeletion(acct, app, at)`
  (`internal/console/remoteinstances.go:873-881`) records, in memory and
  before the delete, that a record of the app is being removed now. Every
  console path that removes an instance or sidecar record calls it first:
  `retireHostRecord` (`hostclaimops.go:22`, so the sidecar door and the
  legacy and claim branches), `retireRecordWithLifetime`
  (`lifetimes_retire.go:88`), every lifetime retirement step, the
  tombstone included (`retirementStepsLocked`, `:256`, which recovery
  reaches too), `deleteRecordIfMatch` (`remoteinstances.go:889`, so every
  stale-body delete), the seed finish (`seedfinish.go:143`), the import's
  cleanup (`apiinstanceimport.go:1174`), the owner's purge
  (`ownership.go:754`), the lifetimes purge (`lifetimes_purge.go:44`,
  `:281`), the expiry purge (`expirypass.go:297`) and the claim paths
  (`claim_retire.go:36`, `claim_purge.go:318`). The canary-retire guard
  already rests on that list (`remoteinstances.go:741-750`).
  `retireHostRecord` also **notes again after its delete returns**
  (round 6 Fable P3-1): the sidecar door notes before an unconditional
  delete (`internal/console/apisidecars.go:555`, `hostclaimops.go:22`,
  `:44`) that can land after a sidecar created in between, and the second
  note is at or after that removal whatever its timing. The map keeps
  the latest note per app and is never pruned (`:873-881`; read at `:898`,
  `:910`). It is not durable, and need not be: it is per process, and set
  already requires that this process has run since before the touch
  (`onAt`, below), so every removal since the touch was noted by this
  process. (The demo purge deletes keys only of an app whose SQL row is
  already purged, `internal/console/demo_expiry.go:435-442`, which a
  protected or set-eligible app never is.) A guard test extends §4's
  delete guard: any `release.Delete` or `release.DeleteIfMatch` of a
  `provision.RecordKey` or `provision.SidecarRecordKey` in
  `internal/console` outside `claim_*.go` goes through
  `deleteRecordIfMatch` or `retireHostRecord`.
- **The touch's live listing.** Step (1) of the touch lists both record
  families of the app and stops unless the gated record is the only one,
  so at `t_l` no other record existed, or one being deleted had already
  gone.

Set requires, besides exactly one record now (§4 item 1) and nothing
pending (item 3):
- every `record_retirements` row of the app for a host other than the
  record's own has `settled_at < gate_since - 31`;
- the app's deletion note, if any, is before `gate_since - 31`;
- this console process has run the lifetimes mode since before the touch:
  its activation time (`onAt`, `internal/console/lifetimes_cutover.go:117`,
  set at `:230`) is before `gate_since - 31`. A process in another mode
  removes records without leaving a row, and `onAt` and the deletion note
  are per process, so after any console restart set re-touches and the
  wait starts over. That refusal says the console restarted since the
  wait began (round 5 Fable P3-8), and the runbook says to set a gate
  when no console release is due.

Otherwise set makes a new touch and refuses, saying when to try again: 65
minutes after a touch that stamped, or the short `Retry-After` of §4 step
1 when the touch stopped as too recent.
Why this is enough. Take any record R other than the survivor that
existed at some moment after `t_l`:
- R existed at `t_l`: the listing would have shown it, and the touch
  would have stopped. A delete begun before `t_l` and not yet applied
  leaves R listed, so this case includes it.
- R was created after `t_l`: it is still there (item 1 refuses), or it was
  removed, and every console removal notes the app at a time at or after
  R's creation (the note before the delete, or for `retireHostRecord` the
  one after it returns), so after `t_l > gate_since - 31`: refused.

So every record other than the survivor was gone by `t_l <= t0`, before
the touch's bump began. The app's scope holds every record of the app
(`ChangeScope`, `changeindex.go:61-66`), so each box's first pass after
`T_b` reads the tombstone or the absence (armed) or the bucket (unarmed),
as above, and that record's last public block, like the survivor's, has
`at < T_b`. The retirement rule is now implied by the note rule; it is
kept as R12.3 ruled it. Removals outside the console (an operator's
`hostops` purge on a box, a raw bucket delete) are R6. The surviving
record's own age needs no check: a create zeroes `gate_since`.

The password doors (the form, `appsettings.go:1239`, and the PATCH,
`apiinstances.go:3255`) touch the record right after their own write
returns, by the procedure above (their `Gate` write has already zeroed
the pair, so the touch makes no reset write); a failed step only skips
the touch, and the password write still succeeds. The set door touches,
and refuses saying when to try again, when `gate_since` is 0 or when the
continuity, removal or mode evidence above fails. A gated record from before this
release starts at 0, so it counts 65 minutes after its first touch. Older
binaries: below this release only the console writes `Gate`, through the
typed record; old box binaries never write `Gate`, and their typed
rewrites drop the unknown fields, which read as 0. A raw bucket write that
forges them is an operator act (R6).

The evidence is a **set-time precondition only**. The converge's own write
replaces `Gate` with the unknowable hash by design (§5.2), which zeroes
`gate_since`; completion never looks at it (R10.6).

### 4.3 One exclusion: `signinShapeMu`

A console-wide `sync.RWMutex`. The rules:

- **Shared: taken once, at operation entry, with `RLock`.** A door, or a
  background pass per item (lifetime recovery per allocation, retirement
  and migration; the converge; the expiry worker's per-app trash and purge,
  §4.4; the drain does not need it), takes it before any other lock and
  releases it when the operation ends. It is never taken by a record write,
  never taken while any other lock is held, and never taken twice by one
  operation. A door that reads a client-paced body takes it only after the
  body is read: the import upload takes it after `spoolImport`
  (`internal/console/apiinstanceimport.go:547-562`) returns, and judges
  protection then.
- **Exclusive: never queued (R11.8).** Set, clear and the finisher's third
  step take it with `TryLock`, never `Lock`. Set and clear retry every
  50 ms for at most 2 seconds, then answer 503 ("the console is busy; try
  again"). The finisher tries once per run and, on failure, leaves the row
  for its next run (after the next door write, or the 5-minute sweep,
  §5.2). Because no exclusive request ever waits, Go's rule that a waiting
  writer blocks new readers never applies: a door waits only while an
  exclusive holder actually holds the lock, and every exclusive hold is
  bounded (set: one 8-second deadline over its whole re-check and its
  transaction, at most 13 seconds, §4; clear and the finish: SQL only, one
  `s.db.BeginTx` transaction under a 5-second deadline in a function that
  takes the `*sql.Tx` and no `*Store`, as set's, so at most 10 seconds;
  round 7 Fable P3-1).
- **The cost: the exclusive side can starve.** `TryLock` fails while any
  shared holder exists, so a long door (an import's box and bucket work, a
  purge), or one tenant's overlapping doors, keeps set, clear and every
  finisher at "busy" for as long as they last, on every account. That
  fails closed: a gate that cannot finish is not issuable. The finisher
  logs and raises an alert (`signin: <sqid>/<app> unfinished for <d>`)
  when a row has had `done_gen < gen` for more than 10 minutes. The per-app
  lock that would remove the cost is a follow-up (§15).
- The acquire functions return a `signinHold` value (an unexported field,
  so only they can make one); inner functions that rely on it
  (`deleteRecordIfMatch`, the recovery replay's judgement,
  `convergeSigninGate`) take a `signinHold` argument, so the compiler
  checks the caller acquired it.

**Why one lock, not one per app.** A per-app key would let a door lock only
the apps it names, but path maps, claim `Paths` and account moves reach
another app's host, so every such door would have to find every app it can
affect: a guard narrower than its claim, the fault #1750 kept finding. One
console-wide lock whose exclusive side never queues keeps §4's door list as
the whole argument and removes the stall.

**Lock order** (first to last), for blocking acquisitions:

1. `signinShapeMu` (shared);
2. `fleetFloorMu` (channel publications only, as today);
3. `signinFloorMu` (§8);
4. the account lock, then the app lock, then the hostname lock (the
   existing order, `internal/console/applocks.go:80-82`);
5. `regionalMu`;
6. SQL transactions.

A door takes 1 (shared), then 4 and below. The converge, the §4.2 touch and
the expiry worker take 1 (shared), then the app lock. Set takes 3
(blocking, holding nothing), then **tries** 1 exclusive, then SQL; its §4.2
touch, when it makes one, is an earlier, separate operation (1 shared, then
the app lock). Clear and the finish try 1 exclusive with nothing held, then
SQL. A channel publication takes 2, 3, 5 and never 1.

**Why it cannot deadlock.** A `TryLock` never waits, so it is in no wait
chain, whatever its holder holds. Every blocking acquisition of 1 is
`RLock` by a goroutine holding nothing, and it waits only for a current
exclusive holder; each exclusive holder holds at most 3 and SQL, waits for
nothing but SQL and (set only) its own store reads under one deadline
while it holds 1, takes no other lock, and releases. Below 1, `signinFloorMu`
is taken by set (holding nothing) and by channel publications (after 2,
before 5); nothing holding an account, app or hostname lock takes 2 or 3.
Every blocking wait goes forward in the order, so a cycle is impossible.
Rev 2's reentrant case cannot arise: the record write takes nothing.

Completion's bucket reads (the record, the list publish, the bumps) happen
before it takes the lock; under it, it re-checks only SQL (§5.2). One
serving process per console database is the serve lock's guarantee
(`cmd/console/servelock_unix.go`).

**Tests.** The lock-event witness (`lockEvent`,
`internal/console/lifetimes.go:175`) gains kind `signinshape`; a test hook
fails when the shared side is acquired while the same operation holds any
other lock. A door held open by a hook **after** it acquired the shared
side, then a set and a finisher arriving: both get "busy" within their
bound, and a second door, for another account, still completes. An import
whose upload body is still unread holds nothing: a set for another app
arriving meanwhile succeeds. A set whose `TryLock`
succeeds between a door's check and its write is impossible: the door holds
the shared side throughout.

**Operator rule (R6):** `carlos route` bindings made on a box, DNS
overrides under the apps domain, and registry `Backing` are outside the
console. The runbook says not to use any of them on a sign-in app.

### 4.4 Record-lifecycle mode and expiry (R11.4)

The console creates and retires records in one of three modes
(`retireHostRecord`, `internal/console/hostclaimops.go:16-44`):

- **Claim chain** (`CARLOS_HOST_CLAIM`, `:23-31`). Retirement runs through
  `hostops` and deletes there (`internal/hostops/record.go:121`), and
  pending work lives in the app's admission object, resumed by claim
  recovery (`internal/console/claim_runtime.go:277-296`). §4 item 3, the
  finisher's predicate and the delete guard see none of it.
- **Lifetimes** (claims off, the unit admitted with the cutover on, `:32-36`;
  `lifetimesUnit`, `internal/console/lifetimes.go:159-162`; the cutover is
  latched on, `internal/console/lifetimes_cutover.go:81`). Retirement is a
  tombstone through `WriteRecord`, which refuses one for a record carrying
  `signin` (§4.1), and pending work is in the lifetimes tables §4 item 3
  reads.
- **Legacy** (claims off, cutover not on, `:41-44`). An instance retirement
  deletes directly (`retireLegacyInstanceRecord`, `:72-73`) with no lock
  ordering it against a create, and sidecars go through
  `provision.RetireRecord` to an unconditional delete.

Only lifetimes gives both a pending-work record that set can read and a
retirement the write primitive refuses, so v1 supports only it. **Set
answers 409 unless `!s.cfg.HostClaim` and its own unit is admitted with the
cutover on** (§4 item 10). Both issuance doors check `s.lifetimesOn()` on
every request too (authorize, §3.5 step 6; the watch door, §7; R12.8): a
row already completed satisfies `issuable`, and the finisher, which also
checks the mode in its `on` predicate and then sets `cause`, runs only at
start, after door writes and every 5 minutes. So a console restarted in
another mode issues nothing from its first request, and the app stays
closed to strangers. `lifetimesOn()` is also false for the first 60 to 70
seconds of every healthy lifetimes console (the gate's state `unknown` or
`draining`, §3.5 step 1), which is "not yet", not "another mode" (round 5
Fable P2-1): there the issuance doors answer 503 "starting", and the
finisher treats the mode as a transient read, sets no `cause`, and runs
again once the gate turns on. Only a console not governed by the gate
(host claims) or with the gate's state `before` is another mode. Claim
and legacy support are follow-ups (§15).

**Expiry.** A temporary app is trashed by the expiry worker when its expiry
comes due (`expireOne`, `internal/console/expirypass.go:178`, `TrashApp` at
`:212`) and later purged (`purgeOne`, `:237`; with lifetimes,
`purgeAppWithLifetimes`, `:301`). Neither goes through a door. So:
- set refuses an app with `expires_at > 0`, a trashed app, or one
  restoring (§4 item 11);
- an expiry is never added to a protected app: no door makes an existing
  app temporary (`SetAppExpiry` moves only a non-zero expiry,
  `internal/console/tempstore.go:153-160`), and the TTL door (`setAppTTL`,
  `apitemporary.go:299`) refuses a protected app with 409 under its shared
  hold, as the other §4 doors do;
- the worker's `expireOne` and `purgeOne` take the shape lock shared at
  entry, before `lockApp` (`expirypass.go:179`, `:238`), and **skip a
  protected app**, logging `expiry pass: <sqid>/<app> has a sign-in gate;
  not expiring it` (a backstop: by the two rules above it never has an
  expiry).

## 5. Record, registry and desired state

### 5.1 Record

```go
// SignIn marks a sign-in gate (#852). Gate holds the bcrypt hash of a
// secret nobody keeps, so a box that predates this field shows a password
// page nothing passes.
SignIn *SignInGate `json:"signin,omitempty"`

// GateSince is when the console first saw the current Gate, unix seconds;
// 0 is unproven. Kept by WriteRecord (§4.2), never by a caller.
GateSince int64 `json:"gate_since,omitempty"`

// GateIndexGen is the change-index generation the touch that set GateSince
// wrote (§4.2); 0 with GateSince 0. Kept by WriteRecord, never by a caller.
GateIndexGen uint64 `json:"gate_index_gen,omitempty"`

type SignInGate struct {
	Console string `json:"console"` // the console's https origin
	Gen     int64  `json:"gen"`     // signin_gates.gen this record reflects
	GID     string `json:"gid"`     // signin_gates.gid: 32 hex, random per generation
}
```

`ValidateShape` applies `validSignInShape` (§4.1) to a record carrying
`SignIn`. API views shadow `gate` and `signin`, and report `gate_kind`:
`""`, `"password"` or `"signin"`. They do not expose `gate_since` or
`gate_index_gen`: the generation is above 2^53, which a JavaScript reader
would round.

**The hash is not a credential on new boxes.** A sign-in target never
accepts `carlos_gate` (`v1` or any other version). The hash exists only so
an older box fails closed.

### 5.2 Registry and desired state

Registry: `ALTER TABLE routes ADD COLUMN signin TEXT NOT NULL DEFAULT ''`
holds `<console origin> <gid>`, with `""` meaning no sign-in gate. It
appears in `routeCols`, `scanRoute`, `Upsert` and `Fingerprint()`. The
**pair rule** from #1750 applies: in `Upsert`, `gate` and `signin` are both
kept when the incoming `gate` is empty and both replaced otherwise.
`SetGate` writes `(host, hash, signin)` in one UPDATE, through the remote
dispatcher too.

**The pair is compared and repaired whole** wherever the gate is today:
the converge (`internal/provision/reconcile.go:2353` compares only `Gate`,
so an upgraded row with the right hash and an empty `signin` would stay in
password mode; it becomes `existing.Gate != rec.Gate || existing.SignIn !=
rec.SignInColumn()`), minting and adoption alike. Forward rows classify
`SignIn` as forbidden and clear it, and `InertForward` checks it.
`Route.Gated()` is `Gate != "" || SignIn != ""`, used at every gate test. A
guard test pins that.

Console:

```sql
CREATE TABLE signin_gates (
  account_id INTEGER NOT NULL, app TEXT NOT NULL,
  state TEXT NOT NULL,              -- 'on' | 'off'
  gen INTEGER NOT NULL,             -- bumped on every change of state
  gid TEXT NOT NULL,                -- 16 random bytes, hex; new with every gen
  done_gen INTEGER NOT NULL DEFAULT 0,
  announce_pending INTEGER NOT NULL DEFAULT 0,
  cause TEXT NOT NULL DEFAULT '',
  set_by TEXT NOT NULL, set_at INTEGER NOT NULL,
  PRIMARY KEY (account_id, app));

CREATE TABLE signin_secret (
  id INTEGER PRIMARY KEY CHECK (id = 1),
  subject_key BLOB NOT NULL,        -- 32 random bytes
  attempt_key BLOB NOT NULL);       -- 32 random bytes, k_a (§3.3)

CREATE TABLE signin_attempts_used (
  attempt TEXT PRIMARY KEY, expires INTEGER NOT NULL);
CREATE INDEX signin_attempts_used_expires ON signin_attempts_used (expires);

CREATE TABLE signin_lists (
  account_id INTEGER PRIMARY KEY, sqid TEXT NOT NULL,
  revision INTEGER NOT NULL,        -- highest revision reserved (§6.1)
  published_at INTEGER NOT NULL);
```

- `protected = state = 'on' OR (state = 'off' AND done_gen < gen)`.
- `issuable = state = 'on' AND done_gen = gen AND cause = ''`.

`signin_attempts_used` rows are deleted by a sweep every minute once
`expires < now`, through the index.

**The secret, and key loss (R10.3).** The migration creates the table
empty; it never inserts. At start, before serving, the console runs one
transaction: if `signin_secret` has its row, nothing happens. If it has
none and `signin_gates` has no row, it inserts fresh keys. If it has none
**and** any `signin_gates` row exists, the key was lost: in the same
transaction it inserts fresh keys, moves every row to a new `gen` and
`gid` with `done_gen` behind, and **queues one account-wide revocation row
(`all_members = 1`, `at` NULL, §6.2) for every account with a
`signin_gates` row** (R11.6). Initialisation therefore can never hide the
loss.

Why the cutoff: an edge still serving the old record compares passes with
the old `gid`, and a member removed after the restart gets a subject under
the new key, which no old pass carries. The account-wide cutoff voids every
old pass whatever `gid` or subject it holds. The ordering:
1. the start-up transaction commits (keys, new `gen`/`gid`, cutoff rows);
2. the console starts serving; the drain (§6.2) stamps each cutoff `at` =
   now, after commit and so after every old pass's `iat`, and publishes the
   account's list. From then on, every edge holding a current list refuses
   every old pass, before it installs the new record, and an edge still
   holding the previous list refuses at that list's admission limit (§6.3);
3. no gate is issuable until its finisher completes (`done_gen` behind),
   and the finisher's list publish (step 2 below) is refused while the
   cutoff is unstamped (§6.1), so the first new pass has `iat` after the
   stamp (a pass minted in the stamp's own second is voided, and the person
   signs in again).

`cmd/console member` reads the key and never creates one; with no row it
queues an account-wide revocation (§6.2), which is safe. `attempt_key`
can be lost harmlessly (in-flight attempts fail) but lives in the same row,
so the same rule covers it.

`gid` is minted with `gen`. Because it is random, a row deleted with its app
and recreated later starts with a `gid` no old pass carries.

`convergeSigninGate(hold, acct, app)` runs under the app's record lock,
inside an operation holding the shape lock (§4.3), and makes the one record
agree with the row, writing through `WriteRecord` with
`provision.WithSigninConverge(ctx)`. It checks
`release.HasAtomicConditionalPut` itself before its read and write, and
returns an error with no write on any other store, so the guard holds even
for a caller that skipped the finisher's step 0:
- `on`: `Gate` = a fresh unknowable hash per generation, and
  `SignIn = {Console, Gen: gen, GID: gid}`. `Gate` is non-empty before and
  after (the §4.2 precondition), so no box ever sees the app ungated during
  the switch. A box that has not yet converged keeps enforcing the old
  password gate, so password holders may pass there until it does (R9).
- `off`: `Gate = ""` and `SignIn = nil`, but only on a record whose
  `SignIn` is set. A member's own password is left alone. The record has
  no field left to carry `gen`; the off predicate below does not need one.

Each write is a CAS that re-reads on loss. **Completion** (R9: desired state
published) is one finisher per row (single-flight), in a gate and three
operations, each operation taking the shape lock once:
0. **Gate, before any write (round 6 Astra P1.3).** Every run, the start-up
   run and every resumed run included, first checks, from memory:
   - `release.HasAtomicConditionalPut(s.cfg.Releases)` (§4 item 14), for
     `on` and `off` alike. False: the run makes **no store write** (no
     record write, no list publish, no change-index bump, no serial
     bump), sets `cause` ("this deployment's store cannot hold a sign-in
     gate") in one SQL update, and ends;
   - for `on` only, the lifecycle mode (§4.4): a console still starting is
     a transient (no `cause`, no write; the run comes again when the
     gate turns on); a console in another mode makes no store write, sets
     `cause`, and ends. An `off` run is not held back by the mode: its
     one record write removes `signin` through `WriteRecord`'s CAS, which
     an atomic store keeps in any mode.

   Only then does step 1 run. The check is repeated in step 3's predicate,
   as before, but it no longer comes after the writes it protects: rev 6
   judged the store in step 3, after step 1 had written the record and
   step 2 had published the list and bumped the index and serial, so a
   console restarted onto a `DirStore` with an `on` still finishing could
   lose a concurrent record update to a check-then-replace race before it
   recorded the refusal. A row held at step 0 stays `protected` and not
   `issuable`: its doors stay refused, issuance gives nothing, and with
   renewal also stopped on such a store or in such a mode (§6.1 step 0)
   its account's lists reach their admission limit, so its sign-in apps
   close (fail closed) until the console runs on an atomic store, in the
   lifetimes mode, again, when the next run clears `cause`. This is the one
   outcome of a wrong-mode restart (rev 8, round 7 Astra P2.2): existing
   passes lapse at most 5 minutes (accurate edge) after the last list
   published, only the removal drain still publishing (§6.1 step 0).
1. **Converge** (shape lock shared, then the app lock): the write above.
2. **Publish and announce** (no lock): for `on`, the account's revocation
   list is published (§6.1) in a publish whose SQL read began after the
   row's `gen` was written, so a signed current snapshot exists before the
   gate is issuable. Then, in this order, each with a 10-second deadline:
   `release.BumpChangeIndexPast` on the record's key with the console clock
   as its floor (§4.2; the store's own bump after the converge write is
   best effort and may have been swallowed, and a `+1` bump would not move
   a box whose view is ahead of a recreated index), then `release.BumpSerial`
   (`internal/release/serial.go:51`). `announce_pending` (set before step
   1) is cleared only when both return nil. Not `s.bumpSerial`
   (`internal/console/serialbump.go:32`), which returns nothing. The record
   is read back.
3. **Finish** (shape lock exclusive by `TryLock`, §4.3; SQL only): a
   conditional update sets `done_gen = gen WHERE gen = <the gen
   converged>`, so a newer change wins. The predicates, with the read-back
   of step 2:
   - **on:** the record carries `SignIn = {Console, gen, gid}` and a
     non-empty `Gate`; the list publish of step 2 succeeded; both bumps
     returned nil; the app has no pending allocation, retirement or
     migration and no expiry; the console runs the lifetimes mode (§4.4);
     the store promises atomic conditional writes (§4 item 14). The
     last two are also step 0's gate, judged before any write.
     The password-gate evidence is **not** re-checked (R10.6): it is a
     set-time precondition, and step 1 replaced the hash by design. The
     floor is not re-checked either: the row has been `protected` since set
     committed, so the channel judge has refused every downgrade since
     (§8).
   - **off:** the record carries no `SignIn` (and, if step 1 cleared it, an
     empty `Gate`); both bumps returned nil.

   The read-back of step 2 stays valid under the lock: only the converge
   context can change `signin` or `Gate` on such a record (§4.1), and only
   this finisher runs the converge for the row. A failing `on` predicate
   other than a transient sets `cause`, which an owner sees. Transients
   set no `cause`: a failed read, a busy `TryLock`, and a console still
   starting (the lifetimes gate `unknown` or `draining`, §4.4; round 5
   Fable P2-1). A console not governed by the gate, or in state `before`,
   or on a store without atomic conditional writes, is not transient. **A
   run whose predicate passes clears `cause`** in the same conditional
   update that sets `done_gen`, so a row refused once, for example at a
   start in another mode, is issuable again once the console is right.

Same-state door calls do not bump `gen` and touch nothing (§4, "A
repeated set"). The finisher runs after door writes, at console start,
once when the lifetimes gate turns on, and every 5 minutes for any row
with `done_gen < gen`, `announce_pending` or `cause`. The 3-minute renewal (§6.1) also
reads each `on` row's record, and reopens the finisher (`done_gen` behind)
if the record no longer reflects it, which repairs a record rewritten by a
binary that dropped `signin`.

**Activation latency, honestly (R10.6).** A box installs the record's gate
in its registry in the full pass (`runFull`, `internal/host/agent.go:3310`;
the gate compare at `reconcile.go:2353`), not in the serial tick that
feeds the revocation worker (§6.3). On a busy box a full pass is already
running when the serial moves (25 to 50 s measured), so enforcement
follows within the rest of that pass plus one full pass: tens of seconds.
That following pass sees the new record on a box with an armed record view
because the clock-floored change-index bump was confirmed before the
serial moved (step 2; the same argument as §4.2: the bump puts the scope
above anything the view applied, in any incarnation of the index, so a
refresh after it re-reads the app's records).
Until then the box still enforces the password gate: closed to strangers,
open to password holders. That is within R9's healthy-boxes standard. A
box's registry write that fails is logged and retried on its next pass
(`reconcile.go` marks it unapplied).

**SQL census:** `signin_gates` is app-scoped and written under the app's
permit. `signin_revocations` and `signin_lists` (§6) are account-scoped,
`NonApp`, and survive account reaping. `signin_secret` and
`signin_attempts_used` are console-wide, `NonApp`. All go in the claims SQL
census and writer inventory.

### 5.3 Doors

- **API:** `PUT` and `DELETE /api/cli/apps/{account}/{app}/signin-gate`.
- **Form:** `POST /a/{sqid}/apps/{app}/signin-gate`, `action=on|off`, CSRF.
- **Begin:** `GET /signin/begin` (§3.3).
- **Authorize:** `GET /signin/authorize` (§3.5).
- **Watch pass:** `POST /api/cli/apps/{account}/{app}/instances/{host}/signin-pass`
  (§7).

All are listed in `routedecls.go`, with linked-app policy entries (linked
apps refused) and `parity.tsv` rows for the browser routes. **On** is open
to any member (R3). **Off** is owner-only, with `requireFreshAuth` last on
the form and `apiStepUpOwnerOnly` on the API. Turning the gate off makes
the app public (the earlier password is gone), and the confirmation copy
says so. Audit records `set sign-in gate on <app>` and `cleared sign-in
gate on <app>`. CLI: `carlos gate set -app <a> -signin`, `carlos gate clear
-app <a> -signin`, and `list`, which shows `signin` or `signin (pending)`.
`docs/site/cli.md` gains the flag.

## 6. Revocation within seconds (R5)

### 6.1 The list

One signed object per account: `control/signin/revocations/<sqid>.json`.

```
{payload: b64(json), sig: b64(Ed25519(sk_root, "carlos signin-revocations v1\n" || payload))}
payload = {"v":1,"a":<sqid>,"revision":<n>,
           "entries":[{"sub":..,"at":<unix>}, {"all":true,"at":<unix>}],
           "signed_at":<unix>,"valid_until":<signed_at + 10 min>}
```

- **One publish operation** per account, used by the drain, the renewal and
  gate-on alike, under a per-account publication mutex held throughout (the
  door-key publisher's pattern, `publishDoorKeys`,
  `internal/console/apidoorkeys.go:63-96`). Unlike that one, which waits
  in `mu.Lock()` (`:91`) with no way out, this mutex is a one-slot channel
  acquired in a `select` with the caller's context, so a wait for it ends
  at the caller's deadline (round 5 Astra P2.2). In order (R11.7):
  0. **The store first (round 6 Astra P1.3).** If
     `release.HasAtomicConditionalPut(s.cfg.Releases)` is false, the
     publish writes nothing (no SQL reserve, no PUT) and returns
     `errSigninStoreNotAtomic`, whoever called it: the drain keeps its rows
     open, a renewal ends (and is not retried every 15 s; the scheduler
     logs once and does not run on such a store), gate-on's finisher has
     already stopped at its step 0 (§5.2). No list is written, so the
     account's sign-in apps close at the last list's admission limit (fail
     closed). `release.BumpSerial` for sign-in (the drain's, the
     finisher's and the start-up one) is guarded the same way.
     **The mode too, for the renewal and gate-on (rev 8, round 7 Astra
     P2.2).** On a console in another lifecycle mode (not governed by the
     lifetimes gate, or its state `before`, §4.4), a publish called by the
     renewal or by gate-on writes nothing and returns
     `errSigninWrongMode`; the renewal scheduler logs once and stops
     renewing until the mode is right. A console still starting (state
     `unknown` or `draining`) is not another mode: renewal goes on, as
     the finisher treats it as transient. The drain is not held back by
     the mode: a removal is still published within seconds (R5), and each
     such publish signs a list whose admission limit is 5 minutes later
     on an accurate edge (§6.3). So in another mode existing passes lapse
     at most 5 minutes (accurate edge) after the last renewal or removal
     publish, and the account's sign-in apps close: fail closed. One
     intended outcome for a wrong-mode restart: issuance refuses at once
     (§3.5 step 6), renewal stops, lists expire, apps close;
  1. GET the bucket object and its etag; its revision `r_b` is the one a
     valid signature vouches for, and 0 for anything absent or
     unverifiable (overwritten, never trusted).
  2. One SQL transaction: the drain's stamp (§6.2) when the caller is the
     drain; then read the account's `signin_revocations` rows. **If any
     row of the account has `at IS NULL`, the publish is refused**: the
     transaction rolls back, nothing is signed, and the drain is woken.
     Otherwise **reserve** revision `n = max(signin_lists.revision, r_b) +
     1` by writing it to `signin_lists`, and commit. `signed_at` is the
     console clock read just before this transaction begins, so
     `signed_at <= removal` holds exactly for any removal the read missed.
  3. Sign revision `n` and PUT it against the etag of step 1
     (create-only when there was none), within the caller's deadline (a
     renewal's is below; the drain and gate-on give the whole publish 10
     seconds too).
  4. A lost CAS starts again at step 1 and reserves a new `n`; revisions
     may have gaps. On success the publish captures the PUT's completion
     time `p` and records `published_at = p` in one SQL statement, run
     under **the caller's same deadline** (rev 8, round 7 Astra P2.1). If
     that statement fails or the deadline passes after the PUT succeeded,
     the publish returns an error: the list is visible and valid, but the
     caller counts the attempt as failed (a renewal is retried 15 seconds
     after it ended, below; the drain keeps its rows open and retries), so
     the schedule never starts from a time it did not record.

  A row with `at` set is in the read, so every stamped removal is included
  by construction. The payload keeps rows whose `at` is within the last
  12 h + 5 min, done or not, with the latest `at` per subject and the
  latest account-wide `at`. It never starts from the previous bucket
  object. Rows older than 12 h + 5 min are deleted by the publish, and by a
  sweep every hour for accounts that never publish; by then every pass
  they could void has expired.
- **Stamping is the drain's** (§6.2), never the renewal's. So if the drain
  stalls with a committed removal unstamped, renewals stop, and the last
  list stops admitting within the §6.3 bound: the account's sign-in apps
  close rather than keep admitting the removed member.
- **Revision never goes backwards, and is never reused.** The revision is
  reserved and committed in SQL (step 2) before the PUT that makes it
  visible (step 3), so a publisher that stops after the PUT has already
  recorded `n`, and every later publish writes above it; a lost or
  recreated object continues above what every running edge has seen. Each
  `n` is reserved once, so two different objects never carry the same
  revision. A delayed renewal cannot supersede a newer removal snapshot:
  the mutex serialises publishes, and a CAS against an etag read before a
  newer PUT loses and starts again from a fresh read.
- **Renewal (R12.5).** A scheduler beside `StartDoorKeyResign`
  (`apidoorkeys.go:357`, which runs only on a console with key and bucket,
  `:358`) renews each account with a protected `signin_gates` row:
  - **at console start**, before its first wait, as `StartDoorKeyResign`
    does (`apidoorkeys.go:357-376`), unless the console is in another
    lifecycle mode or on a store without atomic conditional writes (step
    0): then the start-up renewal publishes nothing either, and makes no
    serial bump;
  - then **3 minutes after the account's last successful `published_at`**,
    not on a free-running tick (the 3-minute cadence is unchanged);
  - a renewal that fails (a store error or timeout, a lost CAS beyond the
    publish's own retries, a busy database, its deadline) or is refused
    (an unstamped removal) is **retried 15 seconds after it ended**, until
    one succeeds;
  - accounts are renewed at most 4 at a time, so one slow account does
    not hold up the rest.

  **One attempt, one deadline (round 5 Astra P2.2; rev 8, round 7 Astra
  P2.1).** A renewal attempt is everything from the moment it is due to
  the recording of its `published_at`: the wait for one of the 4 slots,
  the wait for the account's publication mutex (the drain or gate-on may
  hold it), the GET of step 1, the SQL transaction of step 2 (the
  reserve), signing, the PUT of step 3, and the `published_at` statement
  of step 4. All of it runs under **one 10-second deadline**, taken when
  the attempt is due; an attempt that has not finished by then has failed,
  whatever it was waiting for, even if its PUT landed. So "ended" below
  means "succeeded or failed by the deadline", and a slow queue, a held
  mutex or a slow database, before or after the PUT, costs the same as a
  failed PUT: it is counted in the arithmetic, not outside it. The
  scheduler keeps each account's next due time in memory, set from the
  `published_at` it recorded on success, or to 15 seconds after the end
  of a failed attempt; a PUT whose bookkeeping failed is followed by a
  retry 15 seconds later, which publishes again.

  A renewal does not bump the serial; the edge's 30 s backstop read picks
  it up. Lists last 10 minutes and an accurate edge admits on one until
  `signed_at + 5 min` (§6.3).

  **When the edge has it (round 6 Astra P2.2; restated in rev 8, round 7
  Astra P1.4).** A list is usable on an edge when that edge's first GET of
  it completes, not when the backstop fires. Let a renewal's PUT land at
  `E`. The production store issues a fresh `GetObject` for every read
  (`internal/release/store.go:1147`), and S3 reads after a write see it,
  so **any GET that starts after `E` reads the new list**. A round reads
  all N accounts, at most 4 at a time, so on a healthy store, which the
  arithmetic takes as every GET within `g = 1 s` (the latency test
  measures tens of milliseconds), a round lasts at most `r = ceil(N/4)·g`,
  8 s at the cap's N ≤ 32 (§6.3). The backstop is a 30-second ticker of
  its own (§6.3), so it fires by `E + 30 s`. Then either a round is in
  flight, which began at or after `E + 30 s - r`, after `E`, so its GET of
  the account began after `E` and it ends by `E + 30 s + r`; or none is,
  and the backstop starts one, which ends by the same time. So **the
  edge's first GET of the new list completes by `E + 30 s + r = E + 38 s`**,
  whatever the order within the round and whether or not a trigger is
  coalesced; any other trigger only makes it sooner. (Rev 7 counted two
  rounds, `E + 46 s`: the coalesced round after one in flight. No
  schedule the worker can run puts the account's first new GET there,
  because a round in flight at `E + 30 s` began after `E`.)

  With `s` the current list's `signed_at` (read inside its attempt, so its
  attempt ended, and its `published_at` was recorded, by `s + 10 s`), on
  an accurate edge, in the worst case where every failure takes its whole
  deadline and the edge's first GET of each new list completes 38 s after
  its PUT:
  - **healthy:** the renewal is due by `s + 3:10`, its PUT has landed by
    `s + 3:20`, and every edge has completed its first GET of it by
    `s + 3:20 + 38 s = s + 3:58`: **62 seconds** of slack before
    `s + 5:00`;
  - **one failure:** the attempt has failed by `s + 3:20`, the retry is due
    at `s + 3:35`, its PUT has landed by `s + 3:45`, and it is read by
    `s + 4:23`: **37 seconds** of slack;
  - **two failures in a row:** the second has failed by `s + 3:45`, the
    retry is due at `s + 4:00`, its PUT has landed by `s + 4:10`, and it is
    read by `s + 4:48`: **12 seconds**;
  - **three:** the third retry is due at `s + 4:25`, its PUT lands by
    `s + 4:35`, and it is read by `s + 5:13` at worst, after the edge
    stopped admitting at `s + 5:00`. Faster failures, or a read that is not
    the worst case, leave room for a later retry that succeeds in time, so
    three failures *may* close the account's sign-in apps; so may two, on a
    store whose GETs take over 2.5 s (the 12 s of slack, plus the 8 s the
    arithmetic already allows, over 8 batches). What is guaranteed is that the edge admits exactly
    while it holds a list with `now + 5 min < valid_until` (§6.3),
    whatever the console does. A closure lasts until the next success is
    read, and is logged: fail closed. The ten-minute fail-closed bound of
    §6.3 holds whatever the timing.

  A console that was down longer than that renews every account at start;
  until each edge reads the new list, that account's apps stay closed. So
  that the edges read it in seconds rather than at their next 30 s
  backstop, the console makes one `release.BumpSerial` after the start-up
  round (round 5 Fable P3-7): **once per start, and only when at least one
  account has a protected row** (round 6 Fable P3-5), since each bump costs
  every box a full pass.
- **At gate-on** the console publishes the account's list before the gate
  is issuable (§5.2 step 2), so a sign-in target never exists without a
  signed snapshot.
- **After reap.** An account with a `signin_lists` row (it has published
  before) is published by the drain whenever it has a new removal, even with
  no protected row left, so `ReapAccount`'s account-wide cutoff reaches a
  box still serving an old record. It is not renewed, so the list reaches
  its admission limit (§6.3) and any such record closes.
- **Fleets cannot read it.** The store door's fleet ACL (`aclRead`,
  `internal/edge/storedoor.go:732-745`) grants `control/serial` and a few
  exact control keys, never a `control/` prefix, so `control/signin/` is
  denied. An ACL test pins that `control/signin/revocations/<sqid>.json` is
  refused to the account's own fleet.

**Consequence, by design:** a console that cannot publish closes every
sign-in app of the affected accounts within 5 minutes of its last good
publish, on an accurate edge (fail closed; §6.3 has the bound with skew).
Password gates and ungated apps are unaffected.

### 6.2 Removal queues publication

```sql
CREATE TABLE signin_revocations (
  id INTEGER PRIMARY KEY, account_id INTEGER NOT NULL, sqid TEXT NOT NULL,
  subject TEXT NOT NULL DEFAULT '',      -- '' with all_members = 1
  all_members INTEGER NOT NULL DEFAULT 0,
  removed_at INTEGER NOT NULL,           -- pre-commit time, for the record only
  at INTEGER,                            -- stamped by the drain, after commit
  attempts INTEGER NOT NULL DEFAULT 0, next_at INTEGER NOT NULL DEFAULT 0,
  done_at INTEGER);
```

- **Unconditional queueing.** `removeMembershipRowsTx`
  (`internal/console/store.go:1757`), the one per-address membership delete,
  inserts a row in the same transaction for every removal, whatever
  credentials the member holds and whether or not the account has any
  `signin_gates` row. A guard test fails on any other per-address
  `DELETE FROM memberships`.
- **Account-wide deletes** queue one `all_members = 1` row in the same
  transaction as their delete (each already has one, `store.go:2013`,
  `ownership.go:1015`): `ReapAccount` (`store.go:2009`, delete at `:2021`) and
  `DeleteAccount` (`internal/console/ownership.go:1011`, delete at
  `:1062`). The guard test covers these too. `ReapAccount` also deletes the
  account's app rows (`store.go:2018-2025`), `signin_gates` among them;
  `signin_lists` and `signin_revocations` survive, so the final cutoff is
  still published (§6.1).
- **The stamp is post-commit, in the drain.** The removal reads its time
  before the delete commits (`removeMemberRevokingTx` calls `time.Now()` at
  `store.go:1749`; the delete runs at `:1765`). That time goes in
  `removed_at` and is never published. The drain, which can only see
  committed rows, stamps and reads in **one transaction**: it sets `at =
  now` on every row of the account with `at IS NULL`, then reads the rows
  for the publish (§6.1), so its own read never contains an unstamped row.
  With authorize and the watch door reading `iat` before their final
  membership check (§3.5 step 9, §7): a check that still saw the row ran
  before the commit, so `iat <= check < commit <= at`, and `at >= iat`
  voids the pass. Whole seconds keep the inequality (`at` is floored from a
  later instant). A member re-added in the same second has to sign in
  again; harmless.

**The drain** for an account: stamp and read, sign, CAS the list (a lost
CAS repeats from the stamp-and-read), then `release.BumpSerial` with a
10-second deadline. A row is marked done only when it was included in a
snapshot that was written **and** a bump after that write returned nil.
Otherwise the row stays open and is retried with backoff (`attempts`,
`next_at`); each retry is a fresh stamp-and-read. The drain runs
immediately when the console process made the removal. A due-row scan every
5 s picks up removals committed by another process (`cmd/console member`).
An account with neither a protected `signin_gates` row nor a `signin_lists`
row has its rows stamped and kept but not published; if it later turns a
gate on, its initial snapshot includes them.

### 6.3 The edge mirror

The edge keeps an in-memory map from account to (revision, subject cutoffs,
account-wide cutoff, `valid_until`) for every account that has a sign-in
target in this box's registry. It reads `control/signin/revocations/<sqid>.json`.

**Admission rule.** A sign-in target admits only on a list that is present,
signature-verified under the domain separator, names that account, has
`valid_until - signed_at <= 10 min`, `signed_at < now + maxSkew`, and
**`now + maxSkew < valid_until`** at the moment of admission, with
`maxSkew` = 5 minutes, the door keys' `MaxClockSkew`
(`internal/doorkey/doorkey.go:217`). Absent, unreadable, expired, or never
read by this process (a cold start reads before admitting) all mean:
**admit nobody** on that account's sign-in targets. A revision below the
highest this process has seen is ignored, and the newer one kept; an equal
revision is the same object (§6.1) and refreshes it.

**The bound, with skew (R11.5).** The door-key verifier compares expiry to
its own `now` with no allowance (`doorkey.go:204`), so an edge whose clock
trails the console's would admit on a list for longer than its signed life.
Here the edge subtracts the skew instead. Measure everything on the
console's (signer's) clock, and let the edge's clock trail it by `s`
(negative if it leads), with `|s| <= 5 min`, the platform's skew
assumption. The edge stops admitting on a list when its own clock reaches
`valid_until - 5 min`, which is console time `valid_until - 5 min + s =
signed_at + 5 min + s <= signed_at + 10 min`. A removal that a list does not
contain committed after that list's SQL read (§6.1 step 2), so `signed_at <=
removal` and:

```
removal-to-refusal  <=  5 min + s  <=  10 min     (every edge with |s| <= 5 min)
  accurate edge (s = 0):        <= 5 min
  edge 1 minute slow (s = 1):   <= 6 min
  edge 5 minutes slow (s = 5):  <= 10 min
```

That is the stalled-drain and dead-console worst case; on the healthy path
the removed member is refused within seconds (below). The cost falls on
fast edges: one whose clock leads by `f` stops admitting at `signed_at + 5
min - f`, so with renewals every 3 minutes and the 30 s backstop read it
closes sign-in apps between renewals once `f` passes the healthy slack of
§6.1, about 62 seconds.
That fails closed and is logged (`edge: sign-in list for <sqid> is outside
its admission window`); it is a clock failure, which the platform already
treats as outside healthy boxes. Unlike the door-key mirror, where dropping a record closes a
door (`doorkeys.go:143-161`), here a dropped list closes the app, never
opens it.

**Preconditions.** A sign-in target admits nobody on an edge without
CARLOS_RELEASE_PUBKEY or without a deployment store, which today are parsed
together in `enableStaticFromEnv` (`internal/edge/edge.go:6070-6074`).

**Refresh worker.** Its own goroutine, coalesced (a trigger during a round
starts one more round after it), at most 4 reads in flight, 10 s per read.
It reads only the accounts with a sign-in target in this box's registry,
least recently read first. Triggers:
- a **cold-start read** of every such account before the first admission;
- a **serial trigger**: `fastTick` hands it every serial it reads, on every
  tick, ahead of the 5 s full-pass clamp and of `runFull`, the way the
  managed-ready leg is called (`internal/host/agent.go:3266`; the clamp is
  `:2676`, the serial branch `:3299`, `runFull` `:3310`). The worker keeps
  its own last-seen serial and the time of its last serial observation.
  The tick goroutine is not a 2-second clock: it sleeps 2 s **plus up to
  1 s of jitter** after the previous tick's work (`fastTickEvery`,
  `agent.go:2675`; the sleep, `:3785`; the next `fastTick`, `:3790`), and
  that work can be a full pass (25 to 50 s measured), a scoped index pass
  (`indexTick`, `:3374`) or a synchronous release sweep (`PassFilter`,
  `:3412`). So the worker reads the serial **itself, on its own goroutine,
  whenever 4 s have passed with no serial observation** from either
  source, whatever leg the agent is running (R12.7), and **only while this
  box's registry holds at least one sign-in target** (round 5 Fable P2-2).
  The gap between two tick observations is the sleep (at most 3 s) plus
  all of the tick's work on both sides of its read (`release.ReadSerial`,
  `:3259`; the work around it, `:3253-3259` and `:3785-3790`), and with
  the serial held at boot the tick reads nothing (`:3255-3259`). So on an
  idle agent, whose tick work stays under about a second, the gap stays
  under 4 s and the worker reads nothing; the test asserts exactly that
  on a fake clock: no worker read while tick observations arrive under
  4 s apart (round 6 Fable P3-3). The cost: one
  serial GET per 4 s per box with a sign-in target, only while the tick's
  work runs longer than that (a full pass, a scoped pass or a sweep); a box
  with no sign-in target makes none. (Rev 5's 2 s threshold sat below the
  tick's 2 to 3 s sleep, so the worker read before nearly every tick read,
  on every box: about 40,000 extra GETs a day per box);
- a **30 s backstop**, like the door-key mirror (`doorkeys.go:49`): a
  ticker of its own, firing every 30 s whatever the other triggers do, and
  coalesced like them. An edge with no agent (standalone `carlos edge`,
  devbox) relies on it alone. A renewal, which bumps no serial, is picked
  up by it: the first GET of it completes by 30 s plus one round after its
  PUT (§6.1).

**The bound (R10.3).** The serial names no account (`serial.go:58`), so a
trigger rereads all N accounts with sign-in targets on the box, in
`ceil(N/4)` batches. With `g` one healthy store GET (tens of milliseconds,
measured in the latency test), a removal reaches the box's mirror within
the serial observation (at most 4 s after the bump, by the worker's own
read, plus that read, `g`) plus at most two rounds (a round in flight,
then the coalesced one): `4 s + g + 2·ceil(N/4)·g`. v1 supports **N ≤ 32** sign-in
accounts per box for the seconds bound: at most 8 batches a round, about a
second of reads. **The cap is enforced at set** (§4 item 12, R11.2): for
every box that may serve the record (§8's cap set: the boxes that serve
it by placement scope, plus those whose unknown facts could make them),
the console counts the distinct
accounts among this app and every `protected` row whose record that box
may serve (the same §8 predicate on each such record, one GET each
under the set's floor lock, inside its 20-second deadline, §4; an
unreadable record is a 503), and refuses with 409 if any count would
exceed 32. A record no box positively serves is refused (R12.1, kept;
§8's serving set); the floor judges every box either way (§8). A static
record's serving set is every pool-matching platform box (§8), so every
such box counts every static sign-in app: in a shared pool the cap is 32
accounts with a static sign-in app across the whole deployment. A box that
joins later, or a pool change, can still push one box over; the edge
counts the accounts with sign-in targets in its registry after each full
pass and logs and raises an alert (`edge: sign-in targets for <n>
accounts; the seconds bound holds for 32`) past 32. On a sick store each
read is capped at 10 s, so a round costs at most `ceil(N/4)·10 s`; the
admission bound above still caps everything at 10 minutes. The worker's load is capped at N GETs per serial
change plus N per 30 s, plus at most one serial GET per 4 s while the
tick is busy.

**Latency on healthy boxes:** removal commit → drain (immediate, or within
the 5 s scan) → stamp-and-read, one CAS → `BumpSerial` → the serial
observation (the tick's read, every 2 to 3 s plus its work, or the
worker's own read once 4 s pass without one) → at most two rounds of GETs
→ refusal. That is seconds, and a test measures it with a full pass
running, with a slow release sweep running, and with N = 32 accounts, the
removed one last in the order (§10). Requests admitted before the change (an open
WebSocket, a stream) are not cut.

Other ends of access:
- **Gate off or on:** `gid` changes and every pass is void.
- **Console sign-out or session expiry:** the pass lives to its 12 h expiry
  (R1).
- **A copied pass** works until expiry or revocation of its subject.

## 7. The deploy watch

On a sign-in app, the watch is for people only (R6). A service credential
gets 403. For a person, the new door mints P for the record host directly
over the CLI's TLS session: a console still starting answers 503 with
`Retry-After: 60` and the starting sentence first (as §3.5 step 1); then
`issuable`, the lifetimes mode and the store's atomic conditional writes
(`s.lifetimesOn()` and `release.HasAtomicConditionalPut`, as §3.5 step 6;
else 409 with the cause) are checked, then `iat` is read,
then membership is checked with `Store.RoleContext` (the §3.5 ordering), and
`exp` is 15 minutes. It returns it as the `__Host-carlos_signin` cookie
value. Probes carrying it stop at the first redirect unless it goes to the
exact original https origin. Header mode reads `X-Carlos-Version` on the
redirect response itself.

The legacy gate-pass door (`internal/console/apigatepass.go`) treats any
non-empty `Gate` as a password gate (`:79`) and mints a `v1` cookie from it
(`:103`). It refuses a record carrying `signin` with 409 before either.

## 8. Older binaries

`SigninGateFloor` (`internal/release/layoutintent.go`), pinned by a test.
A box follows its own channel (`CARLOS_SYSTEM_CHANNEL`,
`internal/host/systemprobe.go:25`), so the floor judges every channel's
pointer, the way the fleet floor learned to (`internal/console/fleetfloor.go:150-153`:
"the published pointers themselves, every channel's, not the channels the
heartbeats say are followed").

- **Set preflight.** (a) **Every router channel pointer** is at the floor:
  one listing of the router's system pointers and one GET per channel
  pointer, two-segment `canary/<branch>` channels included, release
  identities skipped, exactly as `fleetCreateFloorRefusal` reads them
  (`fleetfloor.go:179-210`, `systemChannelOf` at `:224`). A pointer below
  the floor, or one that does not parse, refuses with 409 naming the
  channel, **whether or not it was published with an override**: the
  override accepts a cost for that channel's own publication, not for a new
  gate. An absent pointer passes (nothing is on its way to a box). A
  listing or read that fails is a 503. (b) **Every platform box of the
  deployment (round 6).** Rev 4 to rev 6 judged the boxes that serve the
  record, and rev 6 added the boxes whose edges file lists a name of the
  app. Both reviewers showed that what a box serves or publishes is not
  what it can still answer: the edges file's writer skips every row of a
  pool the box does not serve (`internal/host/edgesfile.go:723`,
  `:762-764`), a minted static canary row carries no pool
  (`mintedRoute`, `internal/domains/reconcile.go:1359-1378`), and the edge
  serves a static row without asking its pool. So a pre-#1760 box (below
  v0.52.0, commit 8ac7bca78) that no longer serves the record's pool and
  no longer lists the canary name can still answer it open
  (`internal/edge/platformalias.go:39-41`), outside both rev 6 checks
  (round 6 Astra P1.1, Fable P2-1). And a box whose `served_pools` is `[]`
  serves no pool at all (`PoolEvidence.Serves`,
  `internal/edgesfile/servedpools.go:42-45`), so it could not stand for a
  serving box (round 6 Astra P1.2). Rev 7 drops both inferences and judges
  **every platform box**, whatever it serves or lists, exactly as the
  lifetimes cutover's floor judges every edges file
  (`lifetimesBoxFloor`, `internal/console/lifetimes_floor.go:77-114`, its
  evidence rules at `:86-111`):
  - **The inventory.** One read of the edges files (`edgesfile.ReadSnapshot`,
    `internal/edgesfile/snapshot.go:259`, every `control/edges/<box>` file:
    box, placement and served pools) and one of the status heartbeats
    (`status.LoadBoxesComplete`, `internal/status/fleet.go:236`). Each edges
    file is one platform box. (`managedHeartbeat`, cited in rev 3, reads
    one customer-fleet box and is not this.)
  - **Every box judged.** For each edges file, its box must have **exactly
    one** heartbeat with its label (two reports claiming one label are
    ambiguous and refused, as `lifetimes_floor.go:95-108` does); that
    heartbeat must be **fresh and not future-dated** by the lifetime
    floor's own rule (`lifetimesBoxReportFresh`, `:119-122`: at most 10
    minutes old and not more than a minute ahead; `status.BoxStale`,
    `internal/status/fleet.go:138`, accepts any future time, so it is not
    used); and its `Metrics.Release` (`internal/status/snapshot.go:752`)
    must parse at or above `SigninGateFloor`. **A missing or unparseable
    release counts as below.**
  - **No rollback below the floor (rev 8, round 7 Astra P1.1, Fable
    P2-1).** A box can go below the floor with no channel publication: an
    unfinished system apply that fails restores `carlos.prev`
    (`ApplyFinished` is false while root's apply journal exists, "and a
    failed one may still put carlos.prev back",
    `internal/host/systemprobe.go:53-62`; the heartbeat carries all three
    facts together, `internal/host/agent.go:4957-4965`, fields at
    `internal/status/snapshot.go:752-754`). So the same heartbeat must also
    show that no automatic rollback can put the box below the floor, by the
    predicate the replica and fleet-size floors already use
    (`RollbackAtReplicaFloor`, `internal/console/fleetbox.go:135`;
    `fleetSizesRollbackAtFloor`, `internal/console/fleetsize.go:52-60`),
    mirrored exactly:
    `m != nil && (m.PrevRelease == "none" || atReleaseFloor(m.PrevRelease,
    SigninGateFloor) || m.ApplyFinished)`
    (`atReleaseFloor`, `internal/console/appcopies.go:58`: a build that is
    not a release is below every floor). An unknown `prev_release` (`""`,
    `prevReleaseOf`, `internal/host/movesfloor.go:660-669`) with no
    `apply_finished` is neither, and refuses. The refusal is a 409 naming
    the box ("box <b> is still finishing an update; try again when it
    has"), and it clears by itself when the apply finishes. The whole
    per-box judgement is one function, `signinBoxAtFloor(m)`, the
    `fleetSizesBoxAtFloor` shape (`fleetsize.go:62-67`): release at the
    floor **and** no rollback below it. An edges file whose box has no heartbeat, or
    only a stale or future-dated one, refuses like a box below the floor
    (409, "box <b> has not reported in 10 minutes", as
    `msgLifetimesBoxSilent`): a stale box is not assumed retired; an
    operator removes a retired box's edges file (R6) or brings the box
    back. Each refusal names the box, and the release it reports or
    "ambiguous". `SigninGateFloor` is pinned by a test at or above v0.52.0,
    so a pre-#1760 box refuses by name wherever it is and whatever it
    serves or lists.
  - **Unreadable evidence is a 503.** A failed listing of either prefix, an
    edges file that could not be read or parsed (`Snapshot.Complete`
    false, `snapshot.go:273-284`), or a status listing that is not
    complete (`LoadBoxesComplete`'s `complete` false) is a 503 with the
    cause in the log: a box the read could not see could be below the
    floor. (The lifetime floor answers 409 for an unread edges file and
    only logs incomplete status; set is stricter, since a 503 is the
    transient answer here.) **A fresh heartbeat with no edges file**
    (fresh by the same `lifetimesBoxReportFresh`, 10 minutes, not
    `JoinLive`'s `BoxStale`, 15; round 7 Fable P3-5) is a
    503 too, as `JoinLive`'s ruling (A) treats it (`snapshot.go:207-220`):
    its box may reconcile the record, and with no edges file its placement
    and pools are unknown, so the cap below cannot place it. The 503 names
    the label.
  - **The serving set and the cap set (R11.2, R12.1, R13.2).** Pools and
    placement do not decide the floor; they decide two things: the
    32-account cap (§6.3), judged over the boxes that **may serve** the
    record, and R12.1's nonempty check, which needs one box that
    **serves** it (both defined below). Both are asked of
    `BoxServesRecord(BoxScope{Region: <f's placement>, Pools: <f's served
    pools>}, rec)`. **`f.Placement`, not `f.Region`.** An edges file carries
    two region fields: `Region` is the cloud region (from IMDS or
    `CARLOS_AWS_REGION`), and `Placement` is `CARLOS_REGION`, "the same env
    the reconcile pass scopes by" (`internal/host/edgesfile.go:1397-1410`).
    The reconciler's own scope takes `BoxScope.Region` from `CARLOS_REGION`
    (`BoxScopeFromEnv`, `internal/host/agent.go:3914-3917`), and a record's
    `Region` is a placement code compared with it (`inScope`,
    `internal/provision/reconcile.go:557-568`); the edge's own reader of the
    file compares a route's region with `f.Placement` too
    (`internal/edge/wakeplacement.go:207`).

    **Two sets, one predicate (rev 8, round 7 Astra P1.2).** Rev 7
    counted a file whose placement was absent or `null`, or whose pools
    were unknown, as serving, for the cap and for the nonempty check alike.
    That is right for the cap (counting a box that may not serve costs
    only headroom) and wrong for the nonempty check: such a box need not be
    one the reconciler would admit for this record, so set could pass with
    no box able to serve it, against R12.1. Rev 8 asks the reconciler's
    own question, `provision.BoxServesRecord`, with each fact the file
    actually gives, and keeps two answers per box:
    - **serves** (positive): the box's placement and pools are known,
      `BoxServesRecord(BoxScope{Region: <placement>, Pools: <pools>}, rec)`
      is true, and its `accepts_inbound` is present and true. The last
      mirrors the mint path, which refuses every routed instance on a box
      that declared `CARLOS_INBOUND=none` (`internal/provision/reconcile.go:2180-2184`;
      the file publishes it, `internal/host/edgesfile.go:1419`, and
      `PlacementView.AcceptsInbound` is a pointer, absent = unknown,
      `internal/edgesfile/snapshot.go:64-69`), so a matching box that
      refuses inbound and holds no existing route cannot serve the record
      however its scope reads;
    - **may serve** (for the cap): every box that serves, plus every box
      whose unknown facts could make it serve: `BoxServesRecord` is true
      when each unknown is taken in the record's favour (unknown pools as
      serving the record's pool; a `null` placement as the record's own
      placement), whatever its `accepts_inbound` says.

    **The placement value.** The console decodes the raw `placement` key
    (the edge already tells `null` from empty,
    `internal/edge/homemap.go:1063-1066`; the console also tells absent;
    `PlacementView.Placement` is a plain string,
    `internal/edgesfile/snapshot.go:37`, so `ReadSnapshot` carries whether
    the key was present). An **absent** key is the legal unset state: a
    current box with no `CARLOS_REGION` (a single-box deployment)
    publishes no key at all (`internal/host/edgesfile.go:365-373`), and
    every box judged here is at `SigninGateFloor` (above), far past the
    release that added the key (v0.17.0). So an absent key is a **known**
    placement, `""`, exactly the `BoxScope.Region` that box's reconciler
    uses (`BoxScopeFromEnv`, `internal/host/agent.go:3914-3917`, trims
    `CARLOS_REGION`, unset reads `""`), and the box is judged with it
    (round 5 Astra P3.1, Fable P3-1: a missing key is not an old binary).
    A `null` key, or pools the decoder cannot read (`PoolEvidence.Pools`
    reports not known, `internal/edgesfile/servedpools.go:12`), are
    unknown: such a box may serve, and never serves. (Every box at the
    floor publishes `served_pools` and `accepts_inbound` too, since
    v0.34.6 and v0.23.0, so on a deployment that passes the floor these
    unknowns come only from a writer other than the box agent.)

    **The home-boxed case with no `CARLOS_REGION` (R13.2).** A home-boxed
    record (a process, a socket or an upstream; `everywhereClass` false)
    whose `Region` is a named placement, say `ie`, and a box whose file
    has no `placement` key: the box's scope region is `""`, `inScope`
    compares `"ie" == ""`, false, and does not widen for a home-boxed
    record (`reconcile.go:557-568`), so the reconciler would never mint
    the record there. That box neither serves nor may serve it. If it is
    the only box, the serving set is empty and set is refused (409,
    R12.1), and the refusal says no box serves the app's placement. A
    static record (`everywhereClass` true) in the same deployment is
    served by that box, since `inScope` widens between platform regions,
    `""` included.

    A file whose `served_pools` is `[]` (a box
    configured with only invalid pools,
    `internal/provision/reconcile.go:3765-3780`) is **known to serve no
    pool** and is in neither set: `PoolEvidence.Serves` is false
    for every pool (`servedpools.go:42-45`). It is never handed to
    `BoxScope.Pools` as an empty slice, which `poolServed` would read as
    the shared pool (`reconcile.go:3757-3763`). Its box is still judged
    by the floor above, like every box. For an ordinary static record the
    set is every pool-matching platform box in every placement; for a
    home-boxed record it is the boxes of its own placement. `FleetBox` is
    left empty: the shape refuses fleet-placed records (§4.1). Rev 3 read
    the boxes of the record's region, but a static record is served
    outside its region: `everywhereClass` (`reconcile.go:412`) returns
    true for an ordinary static record (`:445`), and `inScope` (`:557`)
    then admits a pool-matching platform box in any region; so the set
    asks the reconciler's own question, `provision.BoxServesRecord`
    (`:613`, `inScope` with `everywhereClass`, then `ownsRecord`).
  - **An empty serving set is refused (R12.1, kept).** "Empty" means no
    box **serves** the record positively, by the definition above; boxes
    that only may serve it do not make it nonempty (rev 8). Rev 5 refused it
    because the floor was judged over that set. The floor now judges every
    box, so the refusal is no longer what keeps a box unjudged; it is kept
    because an app no box serves has nothing to gate and an operator
    should see why, and because keeping it changes no ruling. A box that
    later starts to serve the record was judged by the floor at set if it
    existed then, and is the residual below if it joins later, as any
    box is.
  - **The same record throughout.** The two sets and the cap are
    judged for the record's ETag read in set's step 2; the exclusive
    re-check requires that same ETag (§4), so a move that lands between
    the reads and the commit restarts set instead of counting the cap on
    the old placement's boxes.

  This replaces rev 2's "effective system channel", rev 3's "boxes of the
  record's region", and rev 4 to rev 6's floor over the serving set and
  the advertising boxes.
- **Channel judge.** No router channel pointer, on any channel, can be
  published below the floor while any `signin_gates` row is `protected`.
  It is the all-box view's other half: every platform box follows one of
  those pointers (`CARLOS_SYSTEM_CHANNEL`, above), so while any gate is
  protected no box of the deployment is moved below the floor, whatever
  it serves or lists, just as set required every box to be at it. The
  judge does not look at which boxes serve a protected record.
  A rollback after set stays at the floor too: set required every box's
  apply to be finished, or its `carlos.prev` to be at the floor or absent
  (above), and an apply started after set from a running release at the
  floor backs that release up as `carlos.prev` (`decidePrev`,
  `internal/host/systemapply.go:1022-1062`), so a later failed apply
  restores a release at the floor (rev 8, round 7 Fable P2-1).
  There is no override: R10.4 has the judge refuse, and an
  `AllowBelowSigninGateFloor` (rev 3) would let any operator publication
  reopen what set checked. To downgrade, clear the gates first.
- **Two-sided lock (first slice).** A console-wide `signinFloorMu`, the
  fleet floor's pattern (`fleetFloorPublish`, `fleetfloor.go:109`;
  `createFleetAboveTheFloor`, `:240`). Every channel publication takes it
  inside `fleetFloorMu` and before `regionalMu`, re-judges "any `protected`
  row" from SQL under it, and publishes under it. Set takes it before it
  tries the shape lock (§4, §4.3) and holds it from its pointer, box and
  cap reads through the `state = 'on'` commit, at most 35 seconds (§4). A
  downgrade judged just before a set, and a set
  judged just before a downgrade, are therefore serialized: one of them
  sees the other. From the commit on, the row is `protected`, so
  completion needs no floor re-check (§5.2).
- **Residual (R6):** a box that slips past both (for example one that
  joins later from an old image), by version:
  - from before the password gate: serves the host open;
  - from after it: shows a password page nothing passes, but admits a `v1`
    cookie that anyone holding the record's hash could mint. Hash readers
    are root, bucket readers and the account's fleets through the store
    door;
  - from before #1760: a static app's minted canary row
    (`domains/reconcile.go:492`) copies no gate (`internal/edge/platformalias.go:39`)
    and serves the canary's bytes open by its platform name;
  - a box whose running binary is not one `applied.json` names (a
    hand-rolled binary): `decidePrev` then leaves an older `carlos.prev`
    in place (`internal/host/systemapply.go:1049-1057`), which a later
    failed apply could restore. Set judged its `prev_release` at set; one
    that changes after set without a publication is the same residual the
    replica and fleet-size floors accept.

  The floor, over every platform box of the deployment and every channel
  pointer, is what keeps such a box out; what remains is a box that slips
  past both after set (R6), for example one that joins from an old image
  or is pinned outside the router.

## 9. Edges, caches, cookies

- **Reserved on every ingress.** `/.carlos/signin/start`, `/key` and
  `/callback` (and any other path under `/.carlos/signin/`) are dispatched in
  `serveReservedFirst` style (`internal/edge/edge.go:2318`), before route
  selection reaches tenant code: answered by the edge, never proxied to an
  app. On a route that is not, or is no longer, a sign-in target they get a
  plain 404 with `no-store`, never the app. So a callback that arrives
  after the gate is cleared reaches neither the app nor its redirect rules
  (`internal/edge/redirects.go:421` would otherwise carry the query on).
  The 404 is the answer of the edge that holds the host's route row. An
  edge that does not hold it hands the reserved paths to the home box over
  the verified backhaul hop, as it does every other request for the host,
  and never answers 404 from its own lack of a row.
- **Two cookie rules, one per verifier (R11.1).** Each cookie follows the
  gate that verifies it.
  - **The sign-in cookies**, `__Host-carlos_signin` and
    `__Host-carlos_signin_tx`, are verified only by a platform edge holding
    a sign-in target. A new `gate.StripSigninCookies` removes both before
    every dispatch to tenant code, local or remote: after a sign-in
    admission, after a password gate's `Admit`, on every ungated route, and
    before any tunnel, customer-fleet, link or share dispatch. An unreadable
    one is refused 400. The cost is one scan of the Cookie header per
    request. Reason for the wide scope: the cookies are host-only, but a
    host that was a sign-in target keeps them in browsers after the gate
    turns off or the route changes, and no app may see them.
  - **`carlos_gate` keeps today's rule exactly** (`admitGate`,
    `internal/edge/edge.go:4612-4626`): a password-gated route's `Admit`
    strips it; a target selected locally and not reached over a reverse
    channel has it stripped by `gate.StripCookie`
    (`internal/gate/gate.go:312`), unchanged; a target reached over a
    reverse channel keeps it "for the gate on the far edge", because there
    the fleet edge or the tunnel's box is the verifier
    (`TestForwardLoginThroughTheRealFleetGate`,
    `internal/edge/fleetforward_test.go:873`, asserts the hub passes it
    and the fleet edge admits; `TestForwardHostPathMapCookieAndHAIdentity`,
    `:669`, asserts the box sees it at `:720`;
    `TestUngatedTunnelFrontLoginReachesTheGateThatRenderedIt`,
    `internal/edge/tunnel_login_test.go:149`). Both tests still pass
    unchanged. On a sign-in target, which is never on a reverse channel
    (§4.1), the sign-in admission strips `carlos_gate` as a password gate's
    `Admit` does, since that route's gate is here.
- **Which remote endpoints may receive the sign-in cookies (R10.6).** Only
  a verified platform hop to a platform edge of this deployment that holds
  the route: a backhaul hop or an HA hop, whose receiving edge judges the
  request itself. Never the reverse channel: it carries `-tunnel` bindings
  and customer-fleet routes (`ArmTunnel`, `edge.go:1334`; fleet placement
  over the same channel, `:1340`), and its rewrite preserves request
  headers (`tunnelRewrite`, `:6177`), but its receiving end is
  tenant-controlled. Never a link or share dispatch either. Before any of
  those, the edge strips the two sign-in cookies (not `carlos_gate`, above)
  and answers the reserved paths itself, whatever arm the host has moved
  to.
- `Gated()` covers the page cache, asset catch, the response LRU (lookup
  and store), `fleetFrontTarget`, `loginPassesThrough` and the asset
  publisher. Responses admitted by a sign-in leave with
  `Cache-Control: private, no-store` at final commit.
- **Remote asset cache.** Refused up front by §4.2: the app has had a
  password gate for over 65 minutes, so no far edge accepts any public
  authority for it, and `Gate` stays non-empty through the switch.
- `Direct` (from #1750 rev 4, narrowed by R12.4): the start link is offered
  only when the request host is the record host itself, resolved by exact
  key on the box that holds the row, or through a verified backhaul or HA
  hop for that same host. The namespace-derived alias entry is a closed
  name (§3). Anything else gets the page with no link.

## 10. Tests

- **Pass:** sign and verify with the domain separator, expiry, skew,
  `exp - iat` over 12 h refused, and the `a`/`p`/`h`/`gid` match. A pass
  signed without the separator, or by another key, is refused. A pass
  with an old `gid` after purge and recreate is refused.
- **Subject:** HMAC under the stored key; the same address as stored in
  `memberships` gives the same subject at mint and at removal; the key is
  never in a deployment-bucket object or on a box.
- **Secret and key loss:** reopening a database with live gates and no
  `signin_secret` row inserts new keys and moves every row to a new `gen`
  and `gid` and queues an account-wide row for every gated account, in one
  transaction; with no gates it only inserts; `cmd/console member` with no
  row queues an account-wide revocation and creates no key;
  - **an edge that refreshes its list while its registry still holds the
    old `gid`** (the reviewer's case): after the restart's cutoff is
    stamped and published, the edge refuses every old pass before it
    installs the new record; a member removed after the restart (subject
    under the new key) has no old pass that survives; no gate is issuable
    before the cutoff is stamped.
- **Seal:** open with the right sk and AAD; refused with the wrong
  attempt, state or host; info-string separation from `appconfig`.
- **Browser binding (stateless attempt):**
  - begin makes **no attempt row and no write other than session
    telemetry**: `signin_attempts_used` is unchanged, and the only write a
    test may see is the session lookup's hourly last-seen write
    (`noteSeen`, `internal/console/server.go:3030`,
    `internal/console/lastseen.go:58`); with no session begin sends the
    person to console sign-in first;
  - **ordinary cookie isolation**: a second browser (another cookie jar)
    that has the authorize URL but no attempt cookie gets the 400 of step
    2. The verifier has no browser identifier: a copied `T` presented with
    its own matching `A` and `h` passes step 2, and what keeps `T` in its
    browser is that it is an HttpOnly `__Host-` cookie on the console
    origin. The test asserts only the isolation;
  - **mismatched attempts**: a `T` whose MAC fails, an expired `T`, or an
    `h` or `attempt` in the query other than `T`'s is refused at step 2; a
    voucher over another `A` or `h`, or a `pk` with no voucher, fails step
    3;
  - **replay after consumption** (the reviewer's known-`A` case, as it can
    be tested): the victim's browser authorizes and spends `A`; an
    attacker then calls `/key?attempt=A`, gets a valid voucher for its own
    `pk`, and presenting it with the victim's `T` gets the 400 at step 8.
    The residual before consumption (§3.5) is outside the threat model and
    not tested;
  - a second authorize with the same `A` fails at step 8; the single-use
    row is written only after membership, policy and destination pass;
  - a voucher made under the mesh key's `next` during a rotation verifies;
  - two attempt cookies of the name: the verifying one is accepted;
  - a planted non-`__Host-` tx cookie is ignored; two tx cookies, the one
    matching `state` is used;
  - `next` with `//`, a tab, or a `/.carlos/` path becomes `/` at begin and
    again at callback; the key URL carries no `next`; the landing page is
    `T`'s `next`.
- **Edge (production-wired):**
  - the full flow through `ServeHTTP` on the record host, including a
    backhaul hop;
  - **closed name** (R12.4): on the namespace-derived name every request
    gets the Sign-in page with no link, the three legs get 404, a valid
    pass for the record host presented there is not admitted, and no
    response there sets a sign-in cookie, and the page there names the
    record host as plain text; **namespace handover**: the
    name retired and taken by another account after the cooldown, a
    browser holding the old tenant's pass on the record host sends nothing
    to the new tenant's app under that name;
  - no pass gets the 401 page with the link; `HEAD` gets no body;
    `POST /.carlos/gate` gets the 401 page with no compare;
  - a forged, expired, wrong-`gid` or revoked pass is refused;
  - `carlos_gate` is refused on a sign-in target;
  - start, key and callback on an ungated route, a password-gated route, and
    a route whose gate was just cleared get 404 and never reach the app or
    its redirect rules; on a far edge without the row they go over the
    backhaul to the home box, which answers;
  - the two sign-in cookies never reach tenant code on any dispatch:
    ungated, password-gated after `Admit`, sign-in after admission, prefix
    target; kept across a verified backhaul or HA hop; stripped, and the
    reserved paths answered locally, for a host moved to each of tunnel,
    customer fleet, link and share;
  - **`carlos_gate` unchanged** (R11.1): on one request carrying all three
    cookies to a forward row on a customer fleet and to an ungated
    `-tunnel` front row, the far end sees `carlos_gate` and neither sign-in
    cookie; `TestForwardLoginThroughTheRealFleetGate`,
    `TestForwardHostPathMapCookieAndHAIdentity` and
    `TestUngatedTunnelFrontLoginReachesTheGateThatRenderedIt` pass
    unchanged;
  - every leg's response has `no-store` and `no-referrer`; the key and
    callback queries are not in the access log;
  - the cache, LRU and activator are untouched before admission;
  - no pubkey or no store: a sign-in target admits nobody; no mesh key: key
    answers 503.
- **Revocation list and mirror:**
  - absent, unverifiable, wrong-account, past its admission limit (`now +
    5 min >= valid_until`), over-long (`valid_until - signed_at > 10 min`)
    and never-read lists each admit nobody, including after an edge
    restart;
  - **skew** (the reviewer's case): with removal just after a list is
    signed and the drain stalled, an edge 1 minute slow refuses within 6
    minutes of the removal and one 5 minutes slow within 10, measured on
    the console's clock; an accurate edge keeps admitting across healthy
    3-minute renewals;
  - a lower revision is ignored; an equal one refreshes;
  - **revision reservation**: a publisher stopped after the PUT and before
    anything else leaves `n` reserved in SQL, and the next publish, after
    the object is deleted, writes above `n`; a lost CAS reserves a new
    revision (a gap); a renewal delayed past a drain's publish loses its
    CAS and its retry includes the removal;
  - revocation rows of an account that never publishes are swept after
    12 h + 5 min;
  - an account-wide entry voids every pass with `iat <= at`;
  - **the drain paused across a renewal** (the reviewer's case): a
    committed, unstamped removal makes every renewal refuse, the list
    stops admitting at its admission limit, and the app closes; resuming
    the drain stamps, publishes and reopens it;
  - every publish rebuilds from SQL in one read and includes done rows; a
    CAS retry reads again;
  - the object deleted, with a running edge that saw revision n: the next
    publish writes above n from `signin_lists`, and the edge accepts it;
  - the console publishes the initial snapshot before `done_gen = gen`;
  - after `ReapAccount`, the account-wide cutoff is published;
  - a console that cannot publish closes the app at the admission limit;
  - **renewal** (R12.5; round 5 Astra P2.2 and Fable; round 6 Astra
    P2.2; rev 8, round 7 Astra P1.4): on a fake clock, driven by each
    list's `signed_at`, the completion time of the edge's **first
    successful GET of each new revision**, and its actual expiry. The
    invariant checked at every step: the edge admits exactly while it
    holds a list with `now + 5 min < valid_until`. The edge's worker has
    **N = 32** accounts, at most 4 reads in flight, each GET taking the
    arithmetic's `g = 1 s` (so a round lasts 8 s); the store fake serves
    every GET fresh, as `S3Store.Get` does. **Worst case:** the renewal's
    PUT lands at `E`, just after the worker read the account, no serial
    trigger comes, and the backstop's ticker is phased to fire at exactly
    `E + 30 s`, starting a round in which the account, read most
    recently, comes last. Assert that the first GET of the new revision
    completes **at or before `E + 38 s`** (the fixture makes it exactly
    `E + 38 s`). Failures injected **at worst-case timing**, each
    consuming its whole 10-second attempt deadline, in turn in the slot
    wait, the publication mutex (held by a hooked drain), the GET, the
    SQL reserve, the PUT, and the `published_at` statement after a PUT
    that landed: with zero, one and two consecutive failures an accurate
    edge admits throughout, and the slack measured at that first GET is
    **at least** §6.1's figures (62, 37 and 12 s; the fixture meets them
    exactly); with three it stops admitting at `s + 5:00` and admits
    again when the next success is read, and the closure is logged. With
    three **quick** failures the test asserts only the invariant, not a
    closure. **Coalescing, separately:** a serial trigger arrives during a
    round that began before `E` and had already read the account; the
    trigger is coalesced into one more round, and the account's first GET
    of the new revision is in that round, within `r` of its start. **The
    bookkeeping write** (round 7 Astra P2.1): a hook holds the console's
    SQL connection from just after a renewal's PUT until past the
    attempt's deadline: the attempt fails, the list it put is valid on the
    edge, `published_at` is not advanced, the retry comes 15 s after the
    attempt ended and publishes a higher revision, and the edge admits
    throughout. A console restart just before a renewal was due publishes
    at start, bumps the serial once (and not at all with no protected
    row), and the edge keeps admitting; the next renewal is scheduled
    from `published_at`; one account whose store calls hang ends its
    attempt at the deadline and does not delay the others;
  - **a wrong-mode restart** (round 7 Astra P2.2): with a member holding a
    valid pass, the console restarts into the claim chain, and again into
    the cutover state `before`: the start-up renewal and every later one
    publish nothing (no SQL reserve, no PUT, no serial bump), authorize
    and the watch door issue nothing, the edge keeps admitting the
    existing pass until the last list's admission limit and then refuses
    it, and the closure is logged; a member removed in that mode is still
    published by the drain and refused within seconds; a restart of a
    lifetimes console that is still starting renews as usual; after a
    restart back into the lifetimes mode, the start-up renewal publishes
    and the pass is admitted again;
  - **a store without atomic conditional writes** (round 6 Astra P1.3): on
    a `DirStore`, the publish writes nothing (no SQL reserve, no PUT) for
    the drain, a renewal and gate-on alike, the renewal scheduler does not
    run, and no sign-in `BumpSerial` is made;
  - the fleet ACL refuses `control/signin/revocations/<sqid>.json`.
- **Removal ordering:** an interleaving test where authorize's final check
  runs, then the removal commits, then the pass is minted: the pass is
  voided. The same for the watch door.
- **Queueing:**
  - every per-address removal queues, with no credentials held and with no
    `signin_gates` row; `ReapAccount` and `DeleteAccount` queue an
    account-wide row;
  - the drain stamps and reads in one transaction, publishes, bumps and
    finishes;
  - a failed CAS or a failed `BumpSerial` leaves the row open, and the
    retry stamps and reads again;
  - a removal by `cmd/console member` is picked up within the 5 s scan.
- **Latency:** removal to refusal on an edge with a full pass running and
  N = 32 sign-in accounts, the removed one last, is within seconds
  (worker's own serial read); the same with a slow release sweep, and with
  a slow scoped index pass, holding the tick goroutine (R12.7). On a fake
  clock, the worker makes no serial read of its own while tick
  observations arrive under 4 s apart (round 6 Fable P3-3; not "an idle
  agent makes none" on the real clock, which can flake); with a slow pass
  holding the tick it reads every 4 s; a box with no sign-in target makes
  none (round 5 Fable P2-2). Standalone edge within the 30 s backstop.
  Activation: publication to refusal of the old password with a full pass
  already running is within that pass plus one full pass, and the old
  password still admits until then; the same on a box with an armed record
  view whose ordinary change-index bump for the converge write was
  dropped (the confirmed bump of §5.2 step 2 carries it).
- **Console authorize:** each step, with byte-identical neutral refusals;
  `h` with a port, a trailing dot, upper case, two app labels, or a
  namespace name in place of the sqid (one the account holds included) is
  refused; the redirect is built from components; **lifecycle mode at
  issuance** (R12.8): the first authorize, and the first watch-door call,
  after a restart into the claim chain or the legacy mode, or onto a
  `DirStore`, on a row with `done_gen = gen`, no `cause` and a matching
  record, issue nothing; **starting** (round 5 Fable P2-1): a restart of a
  lifetimes console, then authorize within its first minute answers 503
  with `Retry-After: 60`, spends no attempt (no `signin_attempts_used`
  row), and the same attempt succeeds after activation; the watch door
  answers 503 likewise; afterwards no row has a `cause`.
- **Set and clear:** every §4 refusal, including a pending allocation,
  retirement or migration, a record with a move or unfinished seed, any
  channel pointer below the floor (one overridden pointer included), a
  stale box, no key, no bucket or no mesh key, an app with a
  sidecar record, a row with `done_gen < gen`, set while legacy units drain
  (refused as a mutating unit); refusing doors while protected, including
  the instance PATCH on `Addrs`, sidecar create, import, the TTL door and
  the legacy gate-pass door; `pending` and `cause`; a crash mid-converge;
  - **a repeated set** (round 5 Astra P2.4): a `PUT on` for a row already
    `on` and complete (so `gate_since` is 0 after the converge) answers 200
    with its state, writes no record, makes no touch, bumps no `gen`, and
    the gate stays issuable; one for a row `on` and pending answers its
    pending state likewise, also while the console is starting; a
    repeated clear of an `off` row the same, and a clear for an app with
    no row answers `off`;
  - **the store** (round 5 Astra P1.4; round 6 Astra P1.3): a console on a
    `DirStore` refuses set with 409; a guard test pins that the console's
    S3 store, as built by `openStore`, passes
    `release.HasAtomicConditionalPut`; **a restart onto a `DirStore`**
    with an `on` row still finishing (`done_gen < gen`,
    `announce_pending` set), and again with an `off` row still finishing:
    the finisher's start-up run and every later run make **zero writes**
    to the record, the revocation list, the change index and the serial
    (a recording store wrapper asserts it), set `cause`, and leave the
    row `protected` and not issuable; `convergeSigninGate` called directly
    on that store returns its error with no write; after a restart back
    onto S3 the next run finishes and clears `cause`;
  - **the record changes under set** (R12.1): a move that lands between
    the floor reads and the exclusive re-check changes the ETag; set
    restarts once and then answers 503; it never commits on the old
    placement's boxes;
  - **the whole hold** (R12.6): with several changed claim bodies and a
    store hook that slows each read, the exclusive hold ends within 8 s
    and commits nothing, a door for another account waits no longer than
    that and then completes, and the floor reads stop at 20 s with a 503;
    **contention on the shared claim cache** (round 5 Astra P2.1): a
    settings-page claim read held inside `s.claims`'s mutex by a hook for
    longer than 8 s while set reaches its hold: set's hold still ends
    within 8 s (it never takes that mutex), and a door for another account
    completes; **the database connection occupied** (round 6 Astra P2.1):
    a hook holds the console's one SQL connection for longer than 8 s
    while set reaches its SQL reads: `BeginTx` waits under the deadline,
    the hold ends at it with a 503, commits nothing, releases both locks,
    and a door for another account completes once the connection is free;
    **the deadline inside the transaction** (round 7 Astra P1.3): a hook
    that delays the hold between its last read and `Commit` past the
    deadline leaves no `on` row (the transaction rolled back), answers
    503, and a retry succeeds; a hook that holds SQLite's write lock from
    a second connection (as `cmd/console member` would) past the deadline
    while set's `UPDATE` waits: the hold ends within 13 s, nothing is
    committed; a guard test pins that `signinSetHoldTx` (and clear's and
    the finisher's hold functions) take a `*sql.Tx` and no `*Store`, and
    contain no context-free `Query`, `QueryRow` or `Exec`; the file
    passes `TestClaimSQLSeamCallers` unchanged (no raw handle);
  - **too recent** (round 6 Fable P2-2): a sidecar deleted, then set at
    once: the answer is 409 with `Retry-After` of at most 32 s, no
    reset or stamp is written, and no 65-minute message is given; a set
    after the `Retry-After` touches and starts a wait that passes at 65
    minutes; the same after a retirement settles, and within 31 s of the
    console's lifetimes activation; a deletion noted during a touch,
    between its steps (1) and (4), makes the touch stop at (4) with no
    stamp; a password door's touch skips on "too recent" and the password
    write succeeds;
- **Lifecycle mode and expiry (R11.4):** set refused with
  `CARLOS_HOST_CLAIM` and with the cutover not on; refused on an app with
  an expiry, trashed or restoring; the TTL door refused while protected;
  **the expiry worker, lifetimes on and off**, with a protected app whose
  `expires_at` was forced past due in SQL: it logs and neither trashes nor
  purges; an `on` row on a console restarted in another mode gets a
  `cause` and, before it does, issues nothing (Console authorize, above);
  the finisher's start-up run on a lifetimes console still starting sets
  no `cause`, and a run whose predicate passes clears a `cause` set
  earlier;
  the delete guard covers `hostclaimops.go:73`, `seedfinish.go:155` and
  `apiinstanceimport.go:1181`.
- **Cap (R11.2):** the 32nd account on a box passes, the 33rd is refused
  with 409; a protected row whose record another placement's box serves
  counts on that box; a home-boxed protected row counts only on the boxes
  of its placement, with fixtures whose `Region` and `Placement` differ; an
  edge with sign-in targets for 33 accounts logs and alerts.
- **Completion:** a healthy `on` reaches `done_gen = gen` although the
  converge zeroed `gate_since`; a healthy `off` reaches it with no
  `SignIn` in the record; a newer `gen` written during the finish wins the
  conditional update; a failed `release.BumpChangeIndexPast` keeps
  `announce_pending` and the row unfinished.
- **Shape across writers (R10.1):** the `WriteRecord` guard test of §4.1
  (every shape-breaking body refused for a `before` carrying `signin`; a
  create carrying `signin` refused; a tombstone refused; the converge
  context passes only for `Gate` and `signin`), reached through a narrow
  setter and a `hostops` writer; the converge context has one call site; a
  recovery replay for a protected app stays pending; `deleteRecordIfMatch`
  refuses a protected app; guard test on any other `release.DeleteIfMatch`
  of a record key in `internal/console` outside `claim_*.go`.
- **Lock (R10.1, R11.8):** the `signinshape` witness fails when the shared
  side is acquired while any other lock is held; set, clear and the
  finisher use `TryLock` only (a guard test finds no `Lock()` on it); a
  door held open by a hook after it acquired the shared side, then a set
  and a finisher arriving: both answer "busy" within their bound and a
  second door for another account completes; an import whose upload body
  is still unread holds nothing, and a set arriving meanwhile succeeds
  (two fixtures, two outcomes); the converge for app X, a set for app Y
  and a door for app X run together without deadlock; a row unfinished for
  over 10 minutes raises the finisher's alert.
- **Password-gate precondition:** `WriteRecord` zeroes `gate_since` and
  `gate_index_gen` on any `Gate` change by any writer, carries them
  otherwise, ignores a caller's values, accepts a reset only on an
  unchanged non-empty `Gate`, and accepts a stamp only on an unchanged
  non-empty `Gate` whose `before` has both at 0 (a stamp over a stamped
  record is refused); a touch whose steps (1) to (4) take over 30 s writes
  no stamp;
  - **interrupted touch** (round 5 Astra P1.1), with touch A complete at
    `(s1, g1)` and the index then recreated while an armed box keeps its
    ungated snapshot: set re-touches, and the test interrupts it in turn
    at the reset (CAS refused), between the reset and the bump (bump
    fails), and between the bump and the stamp (stamp write fails). After
    each, the next set refuses: the first leaves `(s1, g1)` with the scope
    still below `g1`, so set sees the break and re-touches; the other two
    leave `(0, 0)`, so set touches. No interleaving lets set pass on
    `(s1, g1)` once the scope has been raised past `g1`;
  a gate removed and restored with the same hash restarts the clock; the
  set door touches and refuses at 0, refuses at 65 minutes exactly and
  passes just after. A warm far-edge hit whose block `at` is the last
  pre-gate pass start, with the home clock 5 minutes ahead, is refused by
  the far edge before the set door would pass.
  - **Missed bump** (the reviewer's case): a box with an armed record view
    whose ordinary change-index bump for the password write was dropped
    (`staleView`'s fixture): no touch is made while
    `release.BumpChangeIndexPast` fails; once it succeeds, the next pass that
    starts after it applies the gated record, and every public block has
    `at` before the touch's `t`.
  - **Recreated index, box ahead** (round 4 Astra P1.2): the index deleted
    and recreated while an armed box's view holds the ungated record with
    an applied counter above the new one; the touch's floored bump makes
    the box's next pass re-read and apply the gated record. The same for
    completion's bump and the sign-in record. `BumpChangeIndexPast` writes
    `max(gen + 1, floor)`, retries a lost CAS from a fresh read, and its
    value survives an ordinary `+1` writer's read-modify-write exactly.
  - **Recreated after the touch:** the index deleted between the touch and
    set; set finds the scope below `gate_index_gen`, re-touches and
    refuses; an absent index at set does the same.
  - **Second record** (round 4 Astra P1.3): a second, ungated record of the
    app retired after the touch (its row settled at `gate_since - 31` or
    later) makes set re-touch and refuse; one settled before it does not; `settled_at` is set with the state change and backfilled
    by the migration; a console restarted after the touch (`onAt` at or
    after `gate_since - 31`) re-touches and refuses, saying the console
    restarted;
  - **every family** (round 5 Astra P1.3): a sidecar created after the
    touch and deleted just before set, and a stale instance body deleted
    by `deleteRecordIfMatch` after the touch, each make set re-touch and
    refuse (the deletion note); a sidecar whose delete began before the
    touch and has not landed when the touch lists makes the touch stop; a
    touch with a sidecar present stops; the delete guard test covers
    `provision.SidecarRecordKey`; a sidecar created after the delete
    door's first note and removed by that door's delayed delete leaves a
    note at or after its creation (the second note, round 6 Fable P3-1).
- **Floor:** preflight on every channel pointer, including a mixed stable
  and `canary/<branch>` deployment with one pointer already low;
  - **every platform box** (round 6 Astra P1.1, Fable P2-1), with the
    edges files and heartbeats built by the production writers, not by
    hand: a box that serves **no pool of the record and lists no name of
    the app** in its edges file, holding a retained minted canary row that
    the writer skipped on the pool check (the row absent from `hosts`),
    reporting a release below v0.52.0, refuses by name; the same box at
    the floor passes and does not count toward the cap; a box below the
    floor in another placement, and one with `served_pools: []`, refuse
    likewise; a heartbeat with no `release`, or one that does not parse,
    refuses as below; an edges file whose box has no heartbeat, or only a
    stale one, refuses as silent, naming the box; `SigninGateFloor` is
    pinned at or above v0.52.0;
  - **rollback** (rev 8, round 7 Astra P1.1, Fable P2-1): a fresh
    heartbeat whose release is at the floor, with `apply_finished`
    absent and `prev_release` below the floor, refuses by name ("still
    finishing an update"); the same with `prev_release` `""` (unknown)
    refuses; the same with `apply_finished: true`, with `prev_release:
    "none"`, and with `prev_release` at the floor, each passes; heartbeats
    built by the production writer (`agent.go`'s metrics, over a fixture
    opt directory with and without `journal.json` and `carlos.prev`);
  - **evidence:** an unreadable edges file, a failed listing, an
    incomplete status listing, and a fresh heartbeat with no edges file
    are each a 503 (the last naming the label); **ambiguous or future
    heartbeats** (round 5 Astra P2.3): two reports with one box's label
    refuse as ambiguous; a report dated more than a minute ahead refuses
    as silent;
  - **the cap's serving set** by `BoxServesRecord` over `f.Placement`,
    every fixture's `Region` (a cloud region) differing from its
    `Placement` (R12.1): a **home-boxed** record counts only on the boxes
    of its placement; a **static** record counts on a box in another
    placement; an edges file with unknown pools, or with `placement`
    `null`, counts toward the cap but does not make the serving set
    nonempty: as the only candidate, set is refused (409, R12.1) (rev 8,
    round 7 Astra P1.2); `placement` **absent** (a current single-box
    fixture with no `CARLOS_REGION`, written by the production writer) is
    the placement `""`: it serves a static record, and for a **home-boxed
    record whose `Region` is `ie`** it neither serves nor counts, so as
    the only box set is refused (409) naming the placement; a box whose
    scope matches but whose `accepts_inbound` is `false` counts toward the
    cap and does not serve: as the only candidate, set is refused; a
    **single candidate with `served_pools: []`** (round 6 Astra P1.2) is
    in neither set, and is never read as the shared pool; **an empty
    serving set** is refused (409, R12.1), whatever the floor;
  - the channel judge on every channel with no override; the two-sided
    lock, with hooks, in both interleavings.
- **Registry pair:** an upgraded row with the right hash and empty `signin`
  is repaired by the converge, mint and adoption.
- **Guards:** `Gated()` everywhere; one per-address membership delete and
  the two account-wide ones; the SQL census.
- **Watch:** person only; `iat` before the membership check; redirects
  stop.
- **API views:** no view of a record exposes `gate_since` or
  `gate_index_gen`.
- **CLI:** `set -signin`, `clear -signin`, `list`.

## 11. Census and order of work

Edge, registry, provision and gate are in the root binary: census card and
the reviewer's approval. First slice (stopping rule 6):
- record and registry, with the pair compared whole; `validSignInShape`,
  `signinFixed`, `gate_since` and `gate_index_gen` in `WriteRecord`;
- `release.BumpChangeIndexPast`, and `record_retirements.settled_at` with
  its backfill;
- edge start/key/callback legs with the voucher, on the record host only
  (the namespace form closed), reservation on every ingress,
  `gate.StripSigninCookies` (with `carlos_gate`'s rule untouched), and
  admission with the skew allowance;
- the console begin (stateless), authorize and on/off doors, the shape lock
  (shared at operation entry, exclusive by `TryLock`), the lifecycle-mode
  and expiry refusals with the expiry worker's skip, and
  `deleteRecordIfMatch`'s check with the three legacy deletes moved onto it;
- the touch as reset, clock-floored change-index bump, stamp, with its
  live listing of both record families and its "too recent" stop with
  set's short `Retry-After`; the floored bump before the serial; set's
  continuity, removal (retirement rows and the deletion note, noted again
  after the sidecar delete) and mode checks; the repeated-set answer; the
  store capability check at set, at issuance, and before the first write
  of every sign-in store writer (finisher step 0, converge, publish,
  sign-in serial bumps, touch); the start-up 503; set's own claim cache;
  the hold's SQL as one `BeginTx` transaction under its deadline;
- the revocation list with `valid_until`, the publish operation with the
  revision reserved first and a cancellable mutex, the drain, the renewal
  (at start, from the last success, retried every 15 s, one 10-second
  deadline per attempt that covers recording `published_at`, stopped in
  another lifecycle mode), `signin_lists`, the key-loss cutoff, and the
  mirror's refresh worker with its own serial read (sign-in boxes only,
  after 4 s);
- the floor: preflight over every pointer and every platform box (every
  edges file's box, one fresh, unambiguous, not future-dated heartbeat
  at the floor with no rollback below it, by the lifetime floor's
  evidence rules and the replica floor's rollback predicate); the
  32-account cap over the boxes that may serve the record, and R12.1's
  refusal unless one box positively serves it, both by
  `BoxServesRecord` with placement, pools and `accepts_inbound`; the
  channel judge and the two-sided lock, with set's stated deadlines.

That slice is observable: the handbook signs in.

## 12. Not built, on purpose

- outside identity providers (later slices of #852);
- identity headers to the app;
- a subset of members;
- the wider app shapes §4 refuses;
- cutting open streams on revocation;
- a box-to-console confirmation of enforcement (R9);
- a gate converge outside the full pass (R10.6);
- sign-in on the app's namespace-derived name (R12.4).

## 13. What #1750's findings still apply to, and how

| #1750 lesson | Here |
|---|---|
| Hash readers mint access | No: the pass is root-signed under its own separator; record, bucket and registry readers cannot mint. Root-key holders can, as for everything else (§2, §3.1). The hash only makes old boxes fail closed (§5.1, §8). |
| Bearer reaches the wrong server | The pass travels sealed to a key a platform edge generated and vouched for under the mesh key; the attempt is a console-MACed `__Host-` cookie with single use recorded after authentication; the destination is a validated serving name built from components (§3.3 to §3.6) |
| Rotation across records, provenance, repair races | Gone: revocation is one signed list per account, rebuilt from SQL on every publish, never signed over an unstamped removal (§6) |
| Every serving name enforces | v1 shape: one record at its own platform name, and sign-in served only on that sqid-form host (§3, §4); #1760 for static apexes and canaries (§8) |
| Cookie reaches another app | Sign-in paths reserved on every ingress; the sign-in cookies stripped before every tenant dispatch and before every tunnel, customer-fleet, link or share dispatch; `carlos_gate` follows today's rule (§9) |
| A cookie rule wider than its verifier (new, round 3) | Each cookie follows the gate that verifies it: sign-in cookies only to platform edges, `carlos_gate` to the far edge that checks it, as today (§9) |
| Caches | `Gated()` everywhere, LRU, `private, no-store`; remote asset cache refused up front by the 65-minute password-gate precondition (§4.2, §9) |
| Writers racing activation | The sign-in shape enforced in `WriteRecord`, the one record-write primitive, for every writer, console or box; one shape lock taken once at operation entry with a stated lock order; protected and issuable predicates; pending lifetimes refused; deletes refused at the door with a backstop (§4, §4.1, §4.3, §5.2) |
| A guard narrower than its claim (new, round 2) | The check lives where the census already proves every write passes, not in a helper a guard must chase across call sites (§4.1) |
| Old binaries | Unknowable hash + floor over every channel pointer and every platform box of the deployment, with the channel judge serialized against set (§8) |
| Watch redirects | Stop at the first non-origin redirect; legacy pass door refuses sign-in records (§7) |
| Revocation ordering (round 1) | `iat` before the final check, `at` stamped after commit; random `gid` per generation (§3.5, §6.2) |
| Negative lists fail open (round 1) | Signed `valid_until`; absent, expired or never read admits nobody (§6.3) |
| A fresh signature over stale content (new, round 2) | Renewal refused while any removal is unstamped; stamping and reading in one transaction; revision kept in SQL (§6.1, §6.2) |
| Transitions that cannot finish (new, round 2) | Separate on and off completion predicates; set-time preconditions are not re-checked at completion (§5.2) |
| Every serving box enforces (new, round 3) | Rev 7: the floor judges every platform box, so no serving box can be missed; the cap's serving set is the reconciler's own `BoxServesRecord` over every platform box, not the record's region; incomplete evidence refuses (§8, §6.3) |
| Publication must precede authority derived from it (new, round 3) | `gate_since` and the serial announcement each follow a confirmed change-index bump, not the best-effort hook (§4.2, §5.2); a list revision is reserved before it is visible (§6.1) |
| One-record protection across every deletion path (new, round 3) | Only the lifetimes mode is supported; no expiry on a protected app; the expiry worker skips one; every legacy record delete goes through the guarded helper (§4, §4.4) |
| Stale authority across clocks and identities (new, round 3) | The edge subtracts the skew bound at list admission; key loss publishes an account-wide cutoff before issuance resumes (§5.2, §6.3) |
| A lock that one tenant can stall (new, round 3) | The exclusive side never queues (`TryLock`, then 503); no shared hold across a client-paced body (§4.3) |
| Two vocabularies for one word (new, round 4) | The cap's serving set is fed the edges file's placement, the value the reconciler scopes by, not its cloud region (§8) |
| A counter with no incarnation (new, round 4) | The sign-in code's confirmed bumps raise the scope to the console clock in nanoseconds, above anything any view applied, and set checks the scope has not fallen back since the touch (§4.2) |
| Evidence about one object standing in for the whole (new, round 4) | The one-record shape must hold for the whole wait: no other record of the app removed since the touch, and the lifetimes mode throughout, from the console's own retirement rows and deletion note (§4.2) |
| A credential on a name that can change hands (new, round 4) | The pass cookie lives only on the sqid-form host, whose owner never changes; the namespace form is closed (§3) |
| A fail-closed bound tightened without its availability arithmetic (new, round 4) | Renewal retries every 15 s, publishes at start and schedules from the last success; the slack is stated for zero, one and two failures (§6.1) |
| A hold or latency bounded per step, not as a whole (new, round 4) | Set's exclusive hold has one deadline, its floor reads another; the revocation worker on a box with a sign-in target reads the serial itself whenever 4 s pass without one, whatever the agent is doing (§4, §6.3) |
| A check at one door of two (new, round 4) | The lifecycle mode is checked at authorize and the watch door, not only by the finisher (§3.5, §7) |
| Evidence written after the act it certifies (new, round 5) | A touch resets the record's evidence before it bumps and stamps after, so an interrupted touch leaves nothing a later set could certify (§4.2) |
| Who should serve a name, not who still can (new, round 5) | Rev 7: the floor judges every platform box, whatever it serves or lists (§8) |
| A marker for one family standing for all (new, round 5) | The one-record rule takes the deletion note every console record delete makes, of either family, plus a live listing of both families at the touch (§4.2) |
| A primitive's promise assumed of every backend (new, round 5) | Set, the finisher and issuance require the store's own marker for cross-process atomic conditional writes (§4 item 14) |
| A bound with an unbounded wait inside it (new, round 5) | Set's hold uses a claim cache only set touches; a renewal attempt's deadline covers its queue, mutex, read, reserve and write (§4, §6.1) |
| A join that cannot tell two reports apart (new, round 5) | Duplicate labels and future-dated heartbeats refuse, as the lifetime floor already does (§8) |
| A retry read as a new transition (new, round 5) | A repeated `PUT on` returns the row's state and touches nothing (§4) |
| "Not yet" read as "never" (new, round 5) | A console still starting answers 503 and its finisher sets no `cause`; a passing finisher clears `cause` (§3.5, §5.2) |
| A request budget for a cadence the code does not have (new, round 5) | The worker's own serial read runs only on sign-in boxes, after 4 s, above the tick's idle gap; the cost is stated (§6.3) |
| What a box publishes standing in for what it can answer (new, round 6) | No inference from a box's pools or its edges file's `hosts`: the floor judges every platform box by its own heartbeat, as the lifetime floor does; pools only size the cap (§8) |
| A capability checked after the writes it protects (new, round 6) | Every sign-in store writer checks `HasAtomicConditionalPut` (and, for `on`, the mode) before its first write, and writes nothing on failure (§5.2, §6.1) |
| A deadline that does not reach the database (new, round 6) | The hold's SQL runs with `QueryRowContext` on a connection taken under the deadline; the bound counts the commit (§4) |
| Availability measured at the trigger, not at admission (new, round 6) | Renewal slack counts the backstop's coalesced round with the account last; the test asserts at GET completion (§6.1, §10) |
| A stamp written without checking the rule it will be judged by (new, round 6) | The touch stops as "too recent" when a removal or activation is within 31 s, and set answers a short `Retry-After` (§4, §4.2) |
| A floor judged on what a box runs, not what it can become (new, round 7) | Every box's heartbeat must also show no automatic rollback below the floor: `prev_release` `"none"` or at the floor, or `apply_finished` (§8) |
| "May serve" standing in for "serves" (new, round 7) | Two sets from one predicate: the cap counts boxes that may serve; R12.1 needs one that the reconciler would actually admit, `accepts_inbound` included (§8) |
| A design against a method the type does not have (new, round 7) | The hold's SQL is one `s.db.BeginTx` transaction in a function that takes the `*sql.Tx`, inside the SQL census seams (§4) |
| A worst case the mechanism cannot produce (new, round 7) | The renewal test asserts the first GET of a new list at the bound the worker can actually reach, `E + 38 s`, with the slack as a minimum (§6.1, §10) |

## 14. Round 1 findings and their fixes

Rev 2's answers; where rev 3 changed the mechanism, the rev 3 form is noted
and §16 has the detail.

| Finding | Fix |
|---|---|
| Astra P1.1, browser binding | Three-leg start with a console attempt cookie checked before minting; `__Host-` cookies; `SafeNext` again at callback (§3.2 to §3.6). Rev 3: the attempt is a stateless console-MACed token, the key is edge-vouched, single use recorded after authentication |
| Astra P1.2, callback reaches tenant code | Sign-in paths reserved on every ingress, 404 off a sign-in target; all platform cookies stripped before every tenant dispatch; `no-store`, `no-referrer`, no query logging (§3, §9) |
| Astra P1.3, removal before `iat`; reap | `iat` before the final membership check; `at` stamped by the drain after commit; account-wide cutoffs from `ReapAccount` and `DeleteAccount` (§3.5, §6.2, §7) |
| Astra P1.4, stale list kept fresh | Signed `valid_until`; renewal is a full SQL rebuild; initial snapshot before issuable; absent, expired or never-read admits nobody (§6.1, §6.3). Rev 3: 10 minutes, re-signed every 3, refused while a removal is unstamped |
| Astra P1.5, activation vs enforcement and warm remote cache | R9 (Paul): `on` = desired state published; set refused unless the app has had the same password gate long enough, and `Gate` stays non-empty through the switch (§0, §4.2, §5.2). Rev 3: 65 minutes, evidence in the record kept by `WriteRecord` |
| Astra P1.6, pending allocation, PATCH, `Backing` | Recovery replays refused for a protected app; instance PATCH refuses `Addrs`; set and completion refuse pending allocations; `Backing` an operator rule (§4, §4.1). Rev 3: the shape check moved from the dropped console helper into `WriteRecord` |
| Astra P1.7, floor race | `signinFloorMu` two-sided lock with the channel judge, in the first slice (§8, §11). Rev 3: every channel pointer and the serving boxes |
| Astra P2.1, destination | Normalized host, one app label, current namespace ownership, exact match to a serving name not shadowed; redirect from components; pre-membership read narrowed (§3.5) |
| Astra P2.2, serial acknowledgement and timing | `release.BumpSerial` with a deadline; rows done only when in a written snapshot followed by a good bump; refresh worker ahead of the clamp with its own serial read during full passes; latency test (§5.2, §6.2, §6.3) |
| Astra P2.3, subject privacy and signer custody | HMAC subject under a console-held key; custody stated plainly, exclusive issuance not claimed; set refused without key or bucket (§2, §3.1, §4) |
| Astra P2.4, compatibility marker | Pair compared and repaired on converge, mint and adoption; legacy gate-pass door refuses sign-in records; pre-#1760 canary residual documented (§5.2, §7, §8) |
| Fable P2-1, removal stamp before commit | As Astra P1.3 (§3.5 step 9, §6.2) |
| Fable P2-2, `gen` repeats, unqueued removals | Random `gid` per generation; queueing unconditional (§3.1, §5.2, §6.2) |
| Fable P2-3, absent, expired, never-read lists | One admission rule, all three admit nobody; initial snapshot at gate-on (§6.3) |
| Fable P2-4, planted tx cookie and `next` | `__Host-` cookies, any verifying cookie accepted, `SafeNext` at begin and callback, `/.carlos/` paths refused (§3.3, §3.6) |
| Fable P2-5, serial trigger timing | As Astra P2.2 (§6.3) |
| Fable P2-6, signing preconditions | Edge without pubkey or store admits nobody; set refused without key or bucket; `release.BumpSerial` acted on (§4, §5.2, §6.3) |
| Fable P2-7, unkeyed subject | As Astra P2.3 (§3.1) |

Round 1 P3s taken in rev 2: Astra P3 (exact ACL statement and test, §6.1);
Fable P3-1 (cross-reference, §3.7), P3-2 (AAD host, §3.5 step 11), P3-3
(parse, §3.5 step 4), P3-4 (lifetime bound and `sid`, §3.1), P3-5 (login
POST, §3.7), P3-6 (`Store.Role`, §3.5 step 5), P3-7 (account-wide deletes,
§6.2), P3-8 (list contents, §6.1), P3-9 (lock hold time, §4.3), P3-10 (strip
reason and alias entry, §9), and the two-tabs line from P3-11 (§3.3).

## 15. Follow-ups, not in v1

- Conditional GET on the list's ETag in the mirror, and a longer backstop
  than 30 s (round 1 Fable P3-11). The store already offers it: both S3
  and the directory store implement `release.ConditionalGetter`
  (`internal/release/store.go:315-342`), so this is deferred work in the
  mirror, keeping an ordinary GET for a store without it (round 5 Astra
  P3.2). Or a per-account change hint beside the serial, so a trigger
  reads only the changed account (round 2 Astra P2.2, alternative). Either
  lifts the N ≤ 32 per box limit of §6.3.
- A dedicated issuance key with a pinned verifier, if exclusive console
  issuance is ever wanted (round 1 Astra P2.3, alternative).
- Withdrawing remote asset authority actively, so an app need not be
  password-gated for 65 minutes first.
- `Backing` checked from registry evidence rather than an operator rule.
- Faster revocation for an edge with no agent hook than the 30 s backstop.
- A gate-record path to the registry outside the full pass, if activation
  must beat one full pass (round 2 Astra P1.7's fix, not taken under
  R10.6).
- A browser binding that also holds against an attacker who can read the
  victim's URLs and steer its navigation within the attempt (round 2 Astra
  P1.3, the residual of §3.5).
- "Replace with a password" as the way off a sign-in gate without a public
  window (round 2 Fable P3-5).
- Sign-in gates on claim-chain and legacy consoles: set and the finisher
  would also refuse while the app's admission has an `Op`, claim recovery
  would take the shape lock shared and refuse a protected app, and the
  delete guard would cover `hostops` and `provision.DeleteRecord` (round 3
  Fable P2-2, the alternative not taken).
- Sign-in gates on temporary apps, with the expiry worker routed through a
  protection-aware trash (round 3 Astra P1.3, the wider fix).
- A per-app shape lock, if the console-wide one's 503 "busy" ever shows in
  practice (round 3 Fable P2-1, the alternative not taken).
- A clock-health signal from boxes, so the list's admission allowance could
  follow measured skew instead of the fixed 5 minutes (round 3 Astra P1.5,
  the alternative).
- Pool evidence from every box writer, so an edges file with unknown pools
  need not count toward the cap (§8).
- Sign-in on the namespace-derived name, with namespace reuse fenced until
  every pass issued on that name has expired or been revoked (round 4
  Astra P1.4, the alternative not taken).
- An incarnation in the change index that readers act on, so any
  recreation forces a rebuild (round 4 Astra P1.2, the alternative). Rev 5
  needs no reader change; this would also let set drop its continuity
  check.
- A durable record of the console's lifecycle mode and of its record
  deletions across restarts, so a console restart need not restart a
  set's wait (§4.2; round 5 Fable P3-8).
- Sign-in gates on a deployment whose store lacks atomic conditional
  writes (the directory store), if a cross-process lock is ever added to
  it (round 5 Astra P1.4).

## 16. Round 2 findings and their answers

| Finding | Answer |
|---|---|
| Astra P1.1, completion re-checks what the write replaced; clear has nothing to reflect | Completion never re-checks the password evidence (set-time only); separate `on` and `off` predicates; the finish is a conditional update on the converged `gen` (§4.2, §5.2) |
| Astra P1.2, renewal over an unstamped removal; 15 minutes; reap skips publication | One publish operation refused while any row has `at IS NULL`; the drain stamps and reads in one transaction; `valid_until` = `signed_at` + 10 min, re-signed every 3; accounts with a `signin_lists` row are published after reap (§6.1, §6.2) |
| Astra P1.3, recipient key not bound to the attempt | Stateless attempt `T` in a console-MACed `__Host-` cookie; the edge's voucher V binds `pk` and `state` to `A` and `h` under the mesh key; single use recorded after authentication; begin requires a session so the window is two redirects; why a substituted `pk` fails, and the residual, stated (§3.3 to §3.5, §15) |
| Astra P1.4, one hour does not cover skew; restored hash | 65 minutes with the reasoning from `homemap.go:1432`; evidence in the record, zeroed by `WriteRecord` on any `Gate` change by any writer, so a removed-and-restored hash restarts the clock (§4.2) |
| Astra P1.5, lock deadlock; deletion missed | Shape lock once at operation entry, never inside a write, with a `signinHold` token, a total lock order and the no-deadlock argument; tombstones refused in `WriteRecord`; physical deletes refused at the door with `deleteRecordIfMatch` as backstop; pending retirements refused at set (§4, §4.1, §4.3) |
| Astra P1.6, one channel for a mixed-channel deployment | Every router channel pointer at set and in the judge, as `fleetCreateFloorRefusal` reads them, plus the boxes serving the record (§8) |
| Astra P1.7, activation waits behind a full pass | Stated: enforcement follows within one full pass (tens of seconds), the app stays password-gated meanwhile, within R9; a faster path is a follow-up (§5.2, §15) |
| Astra P2.1, which remote endpoints get the cookies | Only verified backhaul or HA hops to a platform edge; never tunnel, customer fleet, link or share, stripped and reserved paths answered before them (§9) |
| Astra P2.2, latency with many accounts | Worker reads only accounts with sign-in targets on the box; bound `2 s + 2·ceil(N/4)·g`; N ≤ 32 supported; test with the removed account last (§6.3) |
| Astra P2.3, revision restarts after object loss | `signin_lists.revision`; publish writes `max(SQL, object) + 1` (§6.1) |
| Astra P2.4, secret initialization masks key loss | Migration inserts nothing; one start-up transaction detects "gates but no key" before inserting and resets every `gen` and `gid` (§5.2) |
| Astra P2.5, unbounded writes at begin | Begin writes nothing; the only write is single use at authorize, by a signed-in member, after every check (§3.3, §3.5) |
| Astra P3.1, `next` has no single owner | `next` lives in `T`, then in the sealed box; key takes none (§3.3, §3.6) |
| Fable P2-1, shape lock taken twice | As Astra P1.5 (§4.3) |
| Fable P2-2, helper covers a quarter of writers and no box writer | The rule is in `WriteRecord`, which the B8 census proves every writer reaches; helper and its guard dropped (§4.1) |
| Fable P2-3, "effective channel" undefined; only fresh boxes | As Astra P1.6; "effective channel" removed; the serving boxes must be fresh (§8) |
| Fable P2-4, unauthenticated insert at begin | As Astra P2.5 (§3.3) |

Round 2 P3s taken: Astra P3.1 (above); Fable P3-1 (origin script, §2),
P3-2 (two tabs, §3.3), P3-3 (unused `next` column, gone with the row),
P3-4 (other browser, first sign-in, §3.6), P3-5 (off makes the app public,
confirmation copy, §5.3), P3-6 (one clock, §3.1), P3-7 (revision in SQL,
§6.1), P3-8 (steady-state repair by the renewal, §5.2), P3-9 (deployment
bucket, §3.1, §10), P3-10 (reap, §6.1, §6.2), P3-11 (renewals do not
bump, §6.1; host normalised, §3.2; read deadlines under the set lock, §4;
the `free` test's route halves, §3.5 step 7), P3-12 (the bound is now 10
minutes, matching the brief).

## 17. Round 3 findings and their answers

| Finding | Answer |
|---|---|
| Astra P1.1, a static app served on a box the floor never checks; the judge's override | The serving set is every platform box for which `provision.BoxServesRecord` (`inScope` with `everywhereClass`) admits the record, from the edges files joined with the heartbeats; incomplete evidence is a 503; unknown pools count as serving; every box in the set fresh and at the floor; no `AllowBelowSigninGateFloor` (§8) |
| Astra P1.2, a cached reconcile certifies public asset access; the sign-in write's missed bump | Conservative choice: the touch that sets `gate_since` follows a confirmed `release.BumpChangeIndex`, so every public block has `at` before `gate_since` and 65 minutes still holds (window arithmetic in §4.2); completion confirms the record's bump before `BumpSerial` (§5.2) |
| Astra P1.3, automatic expiry trashes and purges a protected app; the legacy conditional delete | Set refused outside the lifetimes mode and on an app with an expiry, trashed or restoring; no expiry on a protected app; the expiry worker takes the shape lock shared and skips (and logs) a protected app; `hostclaimops.go:73` moved onto `deleteRecordIfMatch` (§4, §4.4) |
| Astra P1.4, stripping `carlos_gate` breaks fleet password gates | Only the two sign-in cookies are stripped before reverse-channel, link and share dispatch; `carlos_gate` keeps `admitGate`'s rule exactly; the three existing tests pass unchanged, and one request carrying all three cookies is tested (§9, §10) |
| Astra P1.5, ten minutes on the signer's clock | The edge admits only while `now + 5 min < valid_until`; removal to refusal ≤ 5 min + the edge's lag ≤ 10 min, arithmetic stated; renewal schedule unchanged; fast edges fail closed (§6.3) |
| Astra P1.6, key recovery leaves old passes outside per-member revocation | The key-loss transaction queues an account-wide cutoff per gated account; the drain stamps and publishes it before any gate is issuable; ordering stated (§5.2) |
| Astra P2.1, revision reserved after it is visible | Reserved and committed in SQL inside the publish's read transaction, before the PUT; per-account mutex and read order stated; gaps allowed (§6.1) |
| Astra P2.2, the 32-account limit has no enforcement point | Set refuses with 409 if any box in the serving set would hold sign-in targets for more than 32 accounts; the edge logs and alerts past 32 (§4 item 12, §6.3) |
| Astra P2.3, two tests assert more than their mechanisms | Begin: no attempt row and no write other than session telemetry; the copied-token case is now cookie isolation plus mismatched attempts, and the known-`A` case is replay after consumption (§10) |
| Fable P1-1, `carlos_gate` stripped before tunnel and fleet dispatch | As Astra P1.4 (§9) |
| Fable P2-1, a waiting exclusive holder stalls every door | The exclusive side uses `TryLock` with a 2-second bounded retry, then 503; the finisher retries on its next run; set's bucket reads happen before it tries the lock; the import upload takes its shared hold after the body is spooled; one lock kept rather than per-app, with the reason (§4, §4.3) |
| Fable P2-2, refusals written for one of three lifecycle modes | Refused up front: set only on a lifetimes console; the three modes and why only lifetimes is supported in v1; the direct-delete count corrected to three (§4, §4.4) |

Round 3 P3s taken: Astra P3.1 (`Store.RoleContext`, §3.5 steps 5 and 9,
§7); Fable P3-1 (set and the app lock: the touch is a separate operation
under the app lock, §4, §4.3), P3-2 (the edge's signing key, §3.4), P3-3
(`gate_since` through the prepared-body update, §4.2), P3-4 (edge log and
alert past 32 accounts, §6.3), P3-5 (sweep of rows for accounts that never
publish, §6.1), P3-6 (same transaction, §6.2), P3-7 (host form in
`validSignInShape`, §4.1), P3-8 (far edge hands the reserved paths to the
home box, §9, §10), P3-9 (the box listing named, §8). None left over.

## 18. Round 4 findings and their answers

| Finding | Answer |
|---|---|
| Astra P1.1, set can omit a running box from the version check and the cap (`f.Region`; a move between the reads and the commit) | The serving set is `BoxServesRecord(BoxScope{Region: f.Placement, ...})`, the `CARLOS_REGION` the reconciler scopes by; a file with no placement counts as serving; an empty set is a 409; the exclusive re-check requires the record ETag the floor and cap were judged for, else set restarts once, then 503; home-boxed and static floor tests with `Region` and `Placement` differing (§4, §8, §10) |
| Astra P1.2, a recreated change index leaves a stale record marked current | Refused up front, without reader changes: the touch and completion use `release.BumpChangeIndexPast`, which raises the app scope to at least the console clock in nanoseconds, above every value any view applied in any incarnation; the touch keeps the value as `gate_index_gen`, and set re-touches and refuses unless the index still shows at least that value (continuous since the touch). The console cannot see per-box arming, so the argument covers unarmed boxes (live reads, `viewStore`) and armed ones alike; after set, the backstop rebuild covers a later recreation (§4.2, §5.2, §10) |
| Astra P1.3, one record's history does not cover a second, ungated record retired before set | Refused up front from the console's own evidence: every lifetimes-mode removal is a `record_retirements` row, now with `settled_at`; set re-touches and refuses if another host's retirement settled at or after `gate_since - 31`, or if this console process has not run the lifetimes mode since before the touch; the touch's 30-second limit ties `gate_since - 31` to before its bump (§4.2, §10) |
| Astra P1.4, a namespace changes tenants while a browser holds a pass for its old owner | Sign-in is offered, completed and admitted only on the sqid-form record host, whose account id is spent once; the namespace-derived name is a closed name (no link, legs 404, no cookie set or read); authorize no longer resolves namespaces. This narrows R8a's served names for v1 (§3, §3.5, §4, §9, §10, §12) |
| Astra P2.1, the exclusive hold has no whole bound | One 8-second deadline over the whole re-check (records, claims with their changed bodies, SQL), then release, commit nothing, 503; the floor and cap reads one 20-second deadline; what other doors and channel publications see is stated; test with several changed claims (§4, §4.3, §10) |
| Astra P2.2, the serial-poll interval is 2 s plus jitter plus the tick's work | Corrected; the worker reads the serial itself on its own goroutine whenever 2 s pass with no observation, whatever leg runs; bound `2 s + g + 2·ceil(N/4)·g`; the extra GETs counted; slow-sweep latency test (§6.3, §10). Rev 6 raises the threshold to 4 s and limits it to boxes with a sign-in target (§19) |
| Astra P2.3, a completed gate issues after a restart into an unsupported mode | Authorize and the watch door check `s.lifetimesOn()` on every issuance; first-request-after-restart test (§3.5 step 6, §4.4, §7, §10) |
| Fable P2-1, the serving set built from the cloud region | As Astra P1.1 (§8) |
| Fable P2-2, the skew rule left one renewal of slack and no retry | Renewal at console start, then 3 minutes after the last successful `published_at`, retried every 15 s on failure or refusal, 4 accounts at a time; the slack restated for zero, one and two failures; tests (§6.1, §10) |

Round 4 P3s taken: Astra P3.1 (lock fixtures with different outcomes,
§4.3, §10); Fable P3-1 (starvation stated, finisher alert, §4.3), P3-2 (32
accounts per pool for static apps, §6.3), P3-3 (the 503 names an edges file
with no heartbeat, §8), P3-4 (`signed_at` read before the transaction,
§6.1), P3-5 (stale 10-minute wording, §6.1), P3-6 (one deadline over the
floor and cap reads, §4), P3-7 (the exclusive re-check's reads counted,
§4), P3-8 (an app with a sidecar record refused; set admitted as a
mutating unit, §4). None left over.

## 19. Round 5 findings and their answers

| Finding | Answer |
|---|---|
| Astra P1.1, a failed touch can certify the previous wait | The touch is reset, bump, stamp: it first writes both evidence fields to 0 (a CAS on the record it read), then makes the clock-floored bump, then stamps `(t, g)` as a CAS on the reset's etag; a stamp is accepted only over a record whose pair is 0. An interrupted re-touch leaves either the old pair with the scope still below it (the reset failed, nothing bumped) or `(0, 0)`; the interleaving with an index recreation between touches is worked through and refused (§4.2, §10) |
| Astra P1.2, a pre-#1760 box outside the current pool keeps a minted static canary | The floor also judges every box whose edges file still lists any name of the app (the record host, a minted canary, the account-name alias, or any entry whose owner or route fields are this app's), from the same edges files; each must have one fresh heartbeat at or above `SigninGateFloor`, pinned at or above v0.52.0 (the first release with #1760). The cap stays on the serving set (§4 item 8, §8, §10) |
| Astra P1.3, a sidecar deleted just before set | The one-record rule counts removals of every family: set also requires that the app's deletion note (`noteRecordDeletion`, made first by every console path that removes an instance or sidecar record, stale bodies included) is before `gate_since - 31`, and the touch lists both families live and stops unless the gated record is the only one. The note is per process, which the existing `onAt` rule already makes sufficient. `settled_at` is kept as ruled; its wording corrected (§4.2, §10) |
| Astra P1.4, a store without cross-process CAS | Refused up front: set (§4 item 14), the finisher's `on` predicate and both issuance doors require `release.HasAtomicConditionalPut(s.cfg.Releases)`, the marker interface `release.AtomicConditionalStore` that only `*S3Store` implements; `DirStore` deliberately does not (§3.5, §4, §5.2, §7, §10) |
| Astra P2.1, the claim-cache mutex inside the exclusive hold | Set reads claims through `s.signinClaims`, a `ClaimCache` of its own used only under `signinFloorMu`, warmed in step 2 outside the shape lock; its mutex is never contended. Every other wait in the hold is a store call or SQL under the deadline's context or a short I/O-free mutex: the hold ends within 8 s plus one SQLite commit. Contention test with a settings read holding the shared cache (§4, §10) |
| Astra P2.2 and Fable, renewal timing against the test | One renewal attempt (slot wait, a cancellable per-account mutex, GET, SQL reserve, sign, PUT) has one 10-second deadline; the slack arithmetic is restated over the whole attempt; three failures *may* close, and what is guaranteed is the admission rule. The test runs on a fake clock against `signed_at`, the edge's observation time and expiry, with failures at worst-case timing in each part of the attempt (§6.1, §10) |
| Astra P2.3, an ambiguous heartbeat join | The floor reuses the lifetime floor's guards: a label two reports claim refuses as ambiguous, and a report dated more than a minute ahead refuses (`lifetimes_floor.go:95-108`, `:119-122`), besides `BoxStale` (§8, §10) |
| Astra P2.4, a retried set restarts the wait | A `PUT on` for a row already `on` returns its state (complete or pending) and changes, touches and checks nothing; clear likewise for `off` (§4, §5.2, §10) |
| Fable P2-1, issuance refused for a minute after every console restart | A lifetimes console still starting (gate `unknown` or `draining`) answers 503 with `Retry-After: 60` and the existing starting sentence at authorize (before the attempt or the single use) and at the watch door; the finisher treats it as transient and sets no `cause`, and runs once the gate turns on; a passing finisher clears `cause` (§3.5, §4.4, §5.2, §7, §10) |
| Fable P2-2, the worker's own serial read fires on almost every tick | It runs only while the box holds a sign-in target, after 4 s with no observation, above the tick's idle gap; the cost is one GET per 4 s per sign-in box while the tick's work runs long; the bound is `4 s + g + 2·ceil(N/4)·g`; the §10 assertion uses the real cadence (§6.3, §10) |

Round 5 P3s taken: Astra P3.1 (a missing `placement` is not an old binary,
§8), P3.2 (conditional GET exists; deferred in the mirror, §15); Fable
P3-1 (`placement` and `served_pools: []`, §8), P3-2 (which removals are
retirement rows, §4.2), P3-3 (the finisher's `off` bump, §4.2), P3-4
(runbook after recreating the index, §4.2), P3-5 (the closed-name page
names the record host; closed name defined, §3, §3.8), P3-6
(`domains.SplitUnderApps`, §3.5), P3-7 (one serial bump after the start-up
round, §6.1), P3-8 (the refusal says the console restarted; runbook, §4.2;
the durable fix in §15), P3-9 (API views hide the evidence fields, §5.1).
None left over.

## 20. Round 6 findings and their answers

| Finding | Answer |
|---|---|
| Astra P1.1, a pre-#1760 box serves a static canary missing from its `hosts` map | The advertising-box rule and its key matching are gone. The floor judges every platform box of the deployment: every edges file's box must have exactly one fresh, not future-dated heartbeat whose release parses at or above `SigninGateFloor` (pinned at or above v0.52.0), by `lifetimesBoxFloor`'s evidence rules; a missing or unparseable release counts as below; an edges file with no fresh heartbeat refuses (409, naming the box); unreadable evidence and a fresh heartbeat with no edges file are a 503. Test: a box serving no pool of the record and listing no name of the app, with a retained canary row the writer skipped, below the floor, refuses by name (§4 item 8, §8, §10) |
| Astra P1.2, a box known to serve no pools satisfies the nonempty-serving-set check | `served_pools: []` no longer counts as serving: the box is known to serve no pool, is not in the cap's serving set, and is never read as the shared pool. So a single such candidate leaves the serving set empty, and an empty set is refused (409, R12.1 kept). The floor no longer depends on the serving set (every box is judged). Test: a single `[]` candidate is not in the set and set refuses (§4 item 12, §8, §10). (Corrected in rev 8, round 7 Astra P3.1, Fable P2-2: rev 7's row said the opposite of its own §4, §8 and §10.) |
| Astra P1.3, recovery overwrites before refusing the store | Every sign-in store writer checks `release.HasAtomicConditionalPut` before its first write: the finisher's new step 0 (also the lifecycle mode, for `on`), `convergeSigninGate` itself, the publish operation behind the drain, renewal and gate-on (step 0), the sign-in serial bumps, and the touch. On failure nothing is written to the store; the finisher sets `cause`; the row stays protected and not issuable; lists lapse, so the apps close. Test: a restart onto a `DirStore` with an `on` or `off` row still finishing makes zero writes to record, list, index and serial (§4 item 14, §4.2, §5.2, §6.1, §10) |
| Astra P2.1, the hold's lifetime queries take no context | Chosen: query inside the hold, under its deadline. After its store reads, set takes the one SQL connection with `s.db.Conn(ctx)` and runs one app-scoped `EXISTS` over pending allocations, retirements and migrations, and its other reads, with `QueryRowContext(ctx)`; the commit runs on that connection with a detached context. Bound restated: 8 s plus one commit whose lock wait is at most `busy_timeout` (5 s), so at most 13 s; a channel publication waits at most 35 s. Test with the connection occupied (§4, §4.3, §8, §10). (Superseded in rev 8: `sqlHandle` has no `Conn`; one `BeginTx` transaction under the deadline instead, §21.) |
| Astra P2.2, the renewal test treats the backstop trigger as a completed read | The arithmetic counts the backstop's ticker (by `E + 30 s`), a coalesced round, and the account last: read by `E + 30 s + 2·ceil(N/4)·g`, at most 16 s more at N = 32 and `g = 1 s`. Slack restated as 54, 29 and 4 s for zero, one and two failures; the ten-minute fail-closed bound unchanged. The test asserts expiry against the account's actual GET completion in that worst case (§6.1, §6.3, §10). (Restated in rev 8: one round, not two, so `E + 38 s` and 62, 37 and 12 s, §21.) |
| Fable P2-1, a box can serve a name of the app without advertising it | As Astra P1.1: every platform box is judged, as the lifetime floor judges every file; the §10 test uses production-written edges files (§8, §10) |
| Fable P2-2, a touch within 31 s of a removal or of activation can never pass | The touch stops before any write when the deletion note, another host's `settled_at` or `onAt` is at or after `t_l - 31 s`, and again before the stamp against `t - 31 s`; set answers 409 with `Retry-After` of at most 32 s instead of a new 65-minute wait; a password door skips the touch. Tests (§4 step 1, §4.2, §10) |

Round 6 P3s taken: Astra P3.1 (browser switching and the 10 minutes from
`begin`'s attempt cookie, §3.6); Fable P3-1 (`retireHostRecord` notes
again after its delete returns, §4.2), P3-2 (set's claim cache starts
cold; a retry gets further, §4), P3-3 (the idle-worker assertion on a fake
clock, §6.3, §10), P3-4 (the repeated-set answer before `lifetimesAdmit`;
clear with no row, §4), P3-5 (the start-up serial bump once, only with a
protected row, §6.1), P3-6 (§8's `hosts` paragraph, gone with the P2-1
fix). None left over.

## 21. Round 7 findings and their fixes (R13)

Applied without another spec round, as R13 ruled. Fault family named per
stopping rule 2.

| Finding | Fix |
|---|---|
| Astra P1.1 / Fable P2-1, a box passes the floor while an unfinished apply can restore a below-floor `carlos.prev` (family: the floor holds for every box, at set and after) | Every box's heartbeat must also satisfy the replica and fleet-size floors' rollback predicate, mirrored exactly (`internal/console/fleetbox.go:135`, `internal/console/fleetsize.go:52-60`): `prev_release == "none"`, or `prev_release` at `SigninGateFloor`, or `apply_finished`; unknown with no `apply_finished` refuses. 409 "box <b> is still finishing an update", clearing by itself. The channel judge's paragraph says why a rollback after set stays at the floor (`decidePrev`), and the hand-rolled-binary case is added to the residuals. Tests: open apply with a below-floor predecessor refuses; finished, `"none"` and at-floor predecessor pass (§4 item 8, §8, §10) |
| Astra P1.2, set succeeds with no box able to serve the record (family: R12.1's nonempty serving set) | Two sets from one predicate, `BoxServesRecord` over the file's placement and pools: **serves** needs placement and pools known and `accepts_inbound` true (the mint path's `CARLOS_INBOUND=none` refusal, `reconcile.go:2180-2184`); **may serve** takes unknowns in the record's favour and sizes the cap. An absent `placement` key on a box at the floor is the known placement `""`, as its reconciler scopes; `null` and unreadable pools are unknown. Set is refused (409, R12.1) unless one box serves. A home-boxed record in placement `ie` with only a no-`CARLOS_REGION` box: neither serves nor counts, refused. Tests for each (§4 item 12, §6.3, §8, §10) |
| Astra P1.3, `s.db.Conn(ctx)` does not compile (family: the hold's bound reaches the database) | One `s.db.BeginTx(holdCtx, nil)` transaction for the final reads and the conditional write, in `signinSetHoldTx`, which takes the `*sql.Tx` and no `*Store` (also Fable P3-2); no raw handle, so `TestClaimSQLSeamCallers` is unchanged; a deadline that passes before `Commit` rolls back, answers 503, and leaves set retryable; no detached context. The bound is restated as 8 s, plus at most `busy_timeout` for a statement in SQLite's busy wait (then rolled back), with a commit begun before the deadline waiting for no lock: at most 13 s; clear's and the finisher's holds the same with 5 s (Fable P3-1). Tests: rollback past the deadline; a write lock held from another connection (§4, §4.3, §10) |
| Astra P1.4, the exact-slack test cannot pass (family: availability measured where the edge obtains the revision) | A round in flight when the backstop fires at `E + 30 s` began after the PUT and reads the new list itself; otherwise the backstop's own round does. So the first GET completes by `E + 30 s + ceil(N/4)·g = E + 38 s`, not `E + 46 s`. Slack restated: 62, 37 and 12 s for zero, one and two failures; three may still close; the ten-minute bound unchanged. The test asserts the first successful GET at or before `E + 38 s` and the slack as a minimum; coalescing is tested separately with a trigger during a round that overlaps the PUT (§6.1, §6.3, §10) |
| Astra P2.1, the renewal deadline ends before `published_at` is recorded | The attempt's one 10-second deadline now covers the `published_at` statement; the PUT's completion time is what is recorded; a PUT whose bookkeeping failed counts as a failed attempt and is retried 15 s later. Test with the SQL connection held after the PUT (§6.1, §10) |
| Astra P2.2, a wrong-mode restart has two predicted outcomes | One outcome, fail closed: in another lifecycle mode the renewal (start-up and scheduled) and gate-on's publish write nothing; only the removal drain still publishes, so revocation stays within seconds; existing passes lapse at the last list's admission limit and the apps close. A console still starting is not another mode. Test with an existing pass (§5.2 step 0, §6.1 step 0, §10) |
| Astra P3.1 / Fable P2-2, §20's empty-set row contradicts R12.1 | The row now says a single `[]` candidate leaves the set empty and set is refused (409); marked as corrected (§20) |

Round 7 P3s taken: Fable P3-1 (clear's and the finisher's holds as one
transaction under a 5-second deadline, §4.3), P3-2 (the hold's SQL in a
function with no `*Store`, §4), P3-3 (a step-3 failure of item 9: roll
back, release, 409; the next set touches, §4), P3-4 (the touch and the
converge as mutating lifetimes units under `recordCtx`, §4), P3-5 ("a
stale box", the freshness rule for a heartbeat with no edges file, and
the `onAt`-unset case, §4.2, §8, §10). None left over.

## 22. Rev 8.1 clarifications (author, from plan review round 2; no ruling changed)

Recorded on #852. Each narrows or names; none loosens a rule.

1. **Demo apps are refused at set (§4).** A demo-marked route reaches
   `serveDemoTraffic` before `admitGate`, so the gate step would never run for
   it. Set refuses with 409 on any app whose record or route is demo-marked;
   the edge also admits nobody on a demo-marked sign-in target (defence in
   depth, plan Task 6).
2. **Set and clear are for people only (§5.3).** `PUT` and `DELETE
   /api/cli/apps/{account}/{app}/signin-gate` refuse every service credential,
   as the watch door does (R6). The member/owner rules of §5.3 apply to people.
3. **`signin_state` (§5.1).** API list and get views report `signin_state`
   (`""`, `"on"`, `"pending"`, `"off"`), read from `signin_gates`, beside
   `gate_kind` (read from the record), so `carlos gate list` can print
   `signin (pending)` (§5.3). An older console omits both; the CLI falls back to
   `gated: true` as today.
4. **Citation.** `AssetsFor` is at `internal/edge/homemap.go:1432`.
5. **Claims consoles (R14).** A console running claims mode (`HostClaim` on)
   is outside v1. Every sign-in door there answers 409 ("sign-in gates need the
   lifetimes record mode") before any app read; this replaces the neutral 403
   of §3.5 step 6 for that one cause and reveals nothing about the app. A
   console switched to claims mode after a gate is on fails closed: the claim
   boundary store carries no atomic-write mark, so renewal and the drain both
   write nothing, the lists expire within 10 minutes and the apps close. §6.1
   step 0's "a member removed in that mode is still published" holds only for
   the cutover state `before`, not for a claims console.
6. **Box writers and the gate pair: fail-safe only, not a tenancy boundary
   (census round 1, finding 1).** Every region host's role may get, put and
   delete any object in the deployment bucket
   (`infra/modules/region-host/main.tf`, `group_iam.tf`). So a box can write
   any record, the gate pair (`gate`, `signin`) and console origin included,
   and any object under `control/`. Bucket records are not a tenancy
   boundary; the real fix is #171. The sign-in gate gives such a writer
   nothing it does not already have:
   - **Forging the console origin** makes the edge redirect the record host's
     visitors to that origin. A box writer can already re-point the same
     record's routing to a backend of its choosing, which serves anything on
     that host. The edge never dials the origin; it only redirects, carrying
     the host and `next` (the begin leg) or the attempt, public key, state
     and voucher (the key leg). The voucher is MACed with the mesh key, which
     every box can already read (`control/edge-mesh-key`). The visitor's
     private key stays in their own tx cookie, so a sealed pass cannot be
     opened anywhere else.
   - **Dropping or changing the gate** equals what a box writer can already
     do to a password gate, or to any host's routing.
   - **Passes cannot be forged.** A pass needs the console's signature under
     the release key, which is not in the bucket. The console issues one only
     from its own `signin_gates` row (`signinIssuableGate`) and only to a
     member of the account, never from what a record says.
   - **Revocation lists:** a box can delete, replace or swell an account's
     signed list. An unsigned, oversized (read at most `MaxListBytes`+1
     bytes, `release.GetLimited`), absent or stale list admits nobody. So a
     box writer can close sign-in apps, never open one.
   - **Deletion:** a forged `signin` field makes the console's and hostops'
     record deletes refuse until the console repairs the record. That keeps
     the gate; a box writer can already re-create any record it likes after
     a delete.

   Census basis text for `RouteFor`, `Edge.serveSignin`,
   `Edge.signinAccounts`, `Reconcile` and the `internal/provision` envelope:
   "fail-safe only, not a tenancy boundary; box writers are trusted at the
   bucket grant (#171)".
