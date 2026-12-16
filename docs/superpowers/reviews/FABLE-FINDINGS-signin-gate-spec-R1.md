# Fable findings: sign-in gate spec, round 1

Reviewed: `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 1) at
`3248b5f680054ecdbffc25026e8cafb9d60227f7`, against the code it names on that tip.
Independent read: I did not open the other reviewer's findings file. No tests were run;
every file:line below was read on this tip.

## Summary

The core idea holds. I could not find a way for a visitor, another tenant, a bucket or
fleet reader, or a network observer to obtain a usable pass:

- The pass message `"carlos signin-pass v1\n" || base64url(payload)` cannot collide with
  any other root-key signature. Door keys, app policy, demo and grant records each sign
  under their own prefix (`internal/doorkey/doorkey.go:46`, `:168`;
  `internal/apppolicy/signed.go:45`; `internal/interactive/grant.go:51`), and the bare
  signers sign standard base64 text, which has no space or newline
  (`internal/release/pipeline.go:190`, `grant.go:158`, `production.go:117`).
- The sealed callback only ever goes to a platform name the console parsed, and the
  blob is useless without the `sk` in the starting browser. An attacker who supplies
  their own `pk` still cannot read the victim's callback URL.
- The account-name form resolves to the record's own entry (an ordinary alias row,
  `internal/domains/namespacealiases.go:57`), so `h` = record host matches
  `up.route.Host`, the same host `gate.Admit` is given today (`internal/edge/edge.go:4621`).
- Because a sign-in record always carries a `Gate` hash, every existing
  `Gate != ""` test (the #1760 fold at `internal/edge/platformalias.go:168-170`, the
  page cache, asset catch, `fleetFrontTarget`) fails closed even where `Gated()` is
  missed. A canary platform row of a gated static app is refused by the fold
  (`platformalias.go:117-129`).
- All the spec's code citations are accurate (`doorkey.go:46`/`:155`, `edge.go:6070`,
  `namespacealiases.go:38`/`:57`, `crypto.go:188`/`:375`, `apidoorkeys.go:104-153`/`:357`,
  `doorkeys.go:49`, `storedoor.go:733`, `reconcile.go:425`).

No P1. Seven P2s, all local rules or missing definitions, most of them in revocation
(§6), which is where the spec is thinnest. Eleven P3s.

---

## P1

None.

---

## P2

### P2-1. A pass minted while the removal is committing outlives it (§3.3 step 5, §3.5, §6.2)

**Problem.** The edge voids a pass when the list has `at >= iat`. The spec stamps `at`
inside the removal transaction and `iat` at mint, after the membership re-check. Nothing
orders the two clocks against the commit. The removal reads its time before the commit:
`removeMemberRevokingTx` calls `time.Now()` at `internal/console/store.go:1749`, and the
delete runs after it (`:1765`), then the caller commits. Authorize reads membership
outside that transaction (`Store.RoleContext`, `store.go:1583`).

**Failure scenario.** Removal stamps `at = S` at S.95. An authorize request for the same
member re-checks membership at S+1.00 (the removal has not committed, so the row is
there) and mints with `iat = S+1`. The removal commits at S+1.05. The list says
`at = S < iat`, so the pass is not voided and works for 12 hours. Whole-second stamps
make the window as wide as the gap between the stamp and the commit, which grows under
SQLite write contention. A member who expects to be removed can keep authorize requests
in flight (there is no limiter, and each one mints) to land in it. The watch pass (§7)
has the same hole for 15 minutes.

**Fix.** Two rules, both needed:
1. `iat` is read from the clock before the final membership read, not after.
2. `at` is stamped after the removal commits: the drain sets it when it picks the row up
   for publication (keep the removal's own time as a separate column). Then
   `iat <= check time < commit time <= at` always holds.
Add a test that interleaves the re-check and the commit.

**Fault family.** Revocation ordering (R5); check-then-act across a transaction boundary.

### P2-2. `gen` can repeat and removals can go unqueued once the row is gone (§3.1, §5.2, §6.2)

**Problem.** `gen` is a counter on the `signin_gates` row, and a removal queues a
revocation only "when the account has any `signin_gates` row". The spec never says the
row outlives the app, and it allows trash and purge once the gate is off. The table is
called app-scoped, so the natural implementation deletes the row with the app.

**Failure scenario.** Gate on (`gen` 1); M signs in at T. T+1 h: owner turns the gate off
and purges the app; the row goes. T+2 h: M is removed; the account has no row, so nothing
is queued. T+3 h: the owner recreates the app under the same name and turns the gate on;
a fresh row starts at `gen` 1. M's cookie still matches `a`, `p`, `h` and `gen`, is
unexpired and unrevoked, and is admitted until T+12 h.

**Fix.** Make `gen` unrepeatable: draw it from a console-wide sequence that never resets
(or use a random 128-bit value), so a recreated row can never reissue an old generation.
And queue the revocation on every per-address removal, without the "any row" condition
(publication can still be skipped for an account that has never had a gate, if that is
recorded in a row that is never deleted). State both in §5.2 and §6.2.

**Fault family.** Credential binding; generation reuse.

### P2-3. The list's "absent", "expired" and "never read" cases are undefined, and they decide whether a negative list fails open (§6.1, §6.3)

**Problem.** The rules are copied from the door-key mirror, but that mirror holds positive
records: dropping one closes the door (`internal/edge/doorkeys.go:10-26`). A revocation
list is the opposite, so each "drop" must be restated.
- "A missing object means no revocations only if the account's `signin_gates` projection
  exists." No such projection is defined anywhere in the spec. The edge cannot read the
  console's table.
- The payload has `expires_at`, but §3.5 and §6.3 never say what an expired list does.
  The door-key mirror drops an expired record (`doorkeys.go:154-161`); here a dropped list
  would read as "no revocations".
- Freshness is "not read successfully for 10 minutes". On a fresh edge process the list
  has never been read, and the highest-seen revision is memory only
  (`doorkeys.go:23-25`). The spec does not say a target admits nobody until the first
  good read.

**Failure scenario.** As written, an implementer has to guess. The door-key reading of
each case admits a revoked member: an absent or expired object is treated as empty.

**Fix.** Remove the absent case. The console writes the account's list (empty,
revision 1) as part of turning a gate on, before `done_gen = gen`, and keeps re-signing
it while the account has any `protected` row. Then the edge rule is one line: a sign-in
target admits only while its account's list is present, verified, unexpired, names that
account, and was read successfully within 10 minutes; a process that has not yet read it
admits nobody. Add each case to §10.

**Fault family.** Fail-closed defaults; negative-list semantics.

### P2-4. The tx cookie is not only the visitor's own: a sibling tenant can plant it, and `next` then redirects anywhere (§3.2, §3.4)

**Problem.** §3.2 says the tx cookie needs no MAC because "someone who edits their own tx
cookie can only break their own sign-in". Tenant hosts share the apps domain and it is
not a public suffix, so another tenant's site can set a cookie for the parent domain.
The password gate already records this: `internal/gate/gate.go:116-119`. The callback
then "303s to the tx cookie's `next`", which was sanitized only at start.

**Failure scenario.** A tenant page plants `carlos_signin_tx` with `Domain=<apps-domain>;
Path=/.carlos/signin`, holding its own `sk`, `state`, the target `h` and
`next=https://evil.example/`. It navigates a member to
`<console>/signin/authorize?h=<h>&pk=<its pk>&state=<its state>`. The console mints, the
edge accepts the planted cookie, sets the member's own pass and redirects them to the
attacker's page straight after a real sign-in. The attacker does not get the pass (it
cannot read the callback URL), so this is an open redirect and a phishing aid, not a
credential leak. A planted second `carlos_signin` can also shadow the real one if the
edge reads only the first.

**Fix.**
- Run `gate.SafeNext` on the tx cookie's `next` at the callback, and extend it (or wrap
  it) to refuse `/.carlos/signin/` paths as it refuses `LoginPath`
  (`gate.go:238-257`).
- Name both cookies with the `__Host-` prefix (`Path=/`, no `Domain`), which a sibling
  host cannot set. The tx cookie then needs `Path=/` and must be stripped like the pass.
- Say, as `Admit` does, that any cookie of the name that verifies is accepted, for both
  cookies.
- Correct the §3.2 reasoning.

**Fault family.** Open redirect; cross-tenant cookie scope.

### P2-5. The serial trigger as placed does not give "seconds" (§6.3)

**Problem.** The spec puts `RefreshSigninRevocations()` in fastTick's serial branch and
adds up "the agent's 2 s poll, and one GET". That branch is clamped: it runs only when
`now.Sub(d.lastFull) >= fastFullClamp`, 5 s (`internal/host/agent.go:2676`, `:3299`).
Its first act is the whole pass set, synchronously on the tick goroutine
(`d.runFull(ctx)`, `agent.go:3310`); the other legs follow. While a full pass runs, no
tick reads the serial at all. Each removal's own bump also starts a full pass on every
box.

**Failure scenario.** A deploy bumps the serial; a removal lands two seconds later. The
box defers the second move for the rest of the clamp, then runs a full pass before the
refresh. Revocation takes 5 s (scan) + up to 5 s (clamp) + the length of one or two full
passes. On a busy deployment that is not seconds, and nothing bounds it short of the 30 s
backstop.

**Fix.** Make the refresh its own leg with its own last-seen serial, called on every tick
ahead of the clamp and of `runFull`, the way the managed-ready leg is
(`agent.go:3262-3268`), and run it on its own goroutine with a bound so a slow GET never
holds the tick. Restate the latency sum with the real terms, and say that an edge with no
agent hook (standalone `carlos edge`, devbox) relies on the 30 s poll.

**Fault family.** Revocation latency (R5).

### P2-6. The edge and console preconditions for signing are not stated (§3.1, §4, §6)

**Problem.**
- The edge parses CARLOS_RELEASE_PUBKEY only inside `enableStaticFromEnv`, and only when
  a bucket or directory is also configured (`internal/edge/edge.go:6070-6074`). The spec
  does not say what a sign-in target does on an edge with no key or no store.
- A console may hold no signing key or no bucket: the door-key code checks both
  (`internal/console/apidoorkeys.go:185`, `:358`). The set door's refusals (§4) do not
  include either.
- "Cleared only by a serial bump that returned no error" and "marks the rows done only
  after both succeed" cannot use `s.bumpSerial`, which returns nothing and only logs
  (`internal/console/serialbump.go:32-41`).

**Failure scenario.** A gate set on a console without the key shows `signin (pending)`
or mints nothing, with no cause shown. An implementer who reuses `bumpSerial` marks rows
done after a failed announcement, and the edge then waits for the 30 s poll with nothing
retrying.

**Fix.** Add: a sign-in target admits nobody on an edge with no verifying key or no
store for the mirror. Add a seventh set refusal: the console has no signing key or no
deployment bucket. Say the drain and the converge call `release.BumpSerial` directly and
act on its error.

**Fault family.** Fail-closed defaults; announcement ordering.

### P2-7. The subject is called a keyed hash but has no key (§3.1, §6.1)

**Problem.** `subject = hex(SHA-256("carlos signin-sub v1\n" || sqid || "\n" || address))`
is a plain hash over public inputs. The spec relies on it so that "the pass, the
revocation list and the edge's logs carry no email address".

**Failure scenario.** Anyone who can read `control/signin/revocations/<sqid>.json` or an
edge log can test candidate addresses and learn who was removed from which account, and
when.

**Fix.** Use HMAC-SHA-256 under a console-held secret (a dedicated one, or one derived
from the signing key with its own label). The edge only compares subjects and never
computes one, so nothing else changes. Compute it from the address exactly as the
`memberships` row stores it, at mint and at removal, so the two cannot differ by
normalisation.

**Fault family.** Privacy claim; pseudonym reversal.

---

## P3

1. **§3.5 cross-reference.** "`gen` equals the row's sign-in generation (§4.2)" should be
   §5.2. There is no §4.2.
2. **§3.3 step 6 AAD.** Say which `h`: it must be the request's `h` (the name the visitor
   used), since the callback opens with the request host, while the pass carries the
   record host. Step 5 uses `h` for the other one two lines earlier.
3. **§3.3 step 2 parse.** `splitUnderApps` returns a multi-label prefix
   (`namespacealiases.go:38-51`: `c1.shop`). State that the prefix must equal the app
   name exactly, that `h` is lower-case with no port, trailing dot or userinfo, and that
   the redirect is built from the parsed parts, never from the raw parameter.
4. **§3.5 lifetime bound.** Refuse a pass with `exp - iat` over 12 h, as door keys bound
   their lifetime (`doorkey.go:138-140`). `sid` has no stated use; say what it is for.
5. **Password login path on a sign-in target.** `POST /.carlos/gate` is special-cased
   before the gate (`edge.go:2686`, `:2736`) and would reach a bcrypt compare against the
   unknowable hash. Say it gets the 401 Sign-in page with no compare and no limiter token.
6. **Membership means a `memberships` row.** Pin authorize and the watch door to
   `Store.Role` (`store.go:1578`). Any other route to an account (operator or platform
   delegation) is not revoked by §6.2.
7. **Account-wide deletes.** `ownership.go:1062` and `store.go:2021` remove every
   membership with no revocation. Either refuse account deletion and reaping while an app
   is `protected`, or say why the app cannot still be serving afterwards.
8. **List contents.** Say each publication rebuilds the entries from the
   `signin_revocations` rows younger than 12 h 5 min (done or not), never from the bucket
   object, and keeps the latest `at` per subject.
9. **`signinShapeMu` hold time.** Go's RWMutex blocks new shared holders once an exclusive
   one waits. State the longest a shared hold may last (no waits beyond the door's own
   write), and have completion do its bucket reads before taking the lock exclusively.
10. **§9 stripping on every ungated dispatch.** Today the strip runs only for a
    prefix-selected local target (`edge.go:4626`). Widening it adds a cookie parse and a
    possible 400 to every ungated request on the platform. Give the reason, since the
    cookies are host-only, or keep today's scope. "Resolved by exact key" in the `Direct`
    rule should say it includes the account-name alias entry.
11. **Request cost.** One GET per sign-in account per box every 30 s, plus one per serial
    move. Use a conditional GET on the ETag, and consider a longer backstop given the
    10-minute freshness bound. Two tabs starting at once overwrite the single tx cookie;
    the first callback fails to the Sign-in page, which is acceptable but worth a line.

---

## Verdict

**READY AFTER FIXES**: no P1. P2-1 to P2-7 are fixed without another round.
