# Fable findings: sign-in gate spec, round 3

Reviewed: `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 3) at
`3cc0bd8b100fd97a9d1b214097a942b08cc02bcf`, against the code it names on that tip.
Independent read: I did not read the other reviewer's round-3 file. No tests were run.
Every file:line below was read on this tip.

## Disposition of my round-2 P2s

| R2 finding | Rev 3 | Note |
|---|---|---|
| P2-1, shape lock taken twice | **Resolved** | Taken once at operation entry, never inside a write, with a `signinHold` token and a total order (§4.3). The deadlock is gone. The same rule creates a stall, which is new (P2-1 below). |
| P2-2, helper covers a quarter of writers | **Partly** | Resolved for writes: the rule is in `provision.WriteRecord`, which the census pins as the only record-key Put (`internal/provision/record_sequence.go:125`, `internal/provision/plan9_b8_census_test.go:320-326`). Not resolved for deletes, which I listed in round 2 (`provision.DeleteRecord`): the delete backstop still covers one of three console modes (P2-2 below). |
| P2-3, "effective channel"; only fresh boxes | **Resolved** | Every router channel pointer, read as `fleetCreateFloorRefusal` reads them (`internal/console/fleetfloor.go:179-210`, `:224`), override not honoured, plus the serving boxes fresh and at the floor (§8). |
| P2-4, unauthenticated insert at begin | **Resolved** | Begin writes nothing; the one write is single use at authorize, after membership, policy and destination (§3.3, §3.5 step 8). |

## Summary of round 3

R10 is implemented as ruled, with one exception that is a wording overreach, not a
design fault (P1-1). What I checked and found sound:

- **Credential.** The three separators cannot collide with each other, with the
  door-key one (`internal/doorkey/doorkey.go:46`) or with a bare base64 payload (they
  contain a space and a newline). The voucher label cannot collide with the
  forwarded-for proof (`internal/edgeproof/edgeproof.go:68`) or the hop MAC
  (`internal/edge/mesh.go:329`: a host cannot contain a newline). A fleet cannot read
  the mesh key (`internal/edge/storedoor.go:732-745`; `storedoor_test.go:699`, keys at
  `:717-718`).
- **Flow.** I tried each substitution against rev 3. `T` binds `A`, `h` and `next` in a
  console `__Host-` cookie; `V` binds `pk` and `state` to that `A` and `h`. A begin
  aimed at an attacker's host (a tenant app, a customer fleet, an old edge that
  proxies the path) yields an `A` whose `T` names that host, and authorize step 7
  refuses it. The console session and both new cookies are `SameSite=Lax`
  (`internal/console/server.go:3038`), so the redirect chain carries them. The
  console's `safeNext` accepts a path with a query
  (`internal/console/emailsignin.go:251-260`), so step 1 of begin can return.
- **Revocation.** The three membership deletes are the only ones
  (`internal/console/store.go:1765`, `:2021`, `internal/console/ownership.go:1062`);
  the only `UPDATE memberships` statements change `role`
  (`ownership.go:967`, `:974`), so a subject never changes under a pass. Both
  account-wide deletes are transactional. The "last list expires within 10 minutes of
  the commit" argument holds: any publish whose read follows the commit sees
  `at IS NULL` and signs nothing.
- **Floor.** Matches the fleet floor's reads and lock pattern
  (`fleetfloor.go:109`, `:240`).

**The two choices the author flagged.**

1. *`gate_since` in the record, kept by `WriteRecord`.* Sound, and better than SQL
   evidence: every failure direction is conservative. An older typed writer drops the
   field, which reads as 0 and restarts the clock. The 65-minute argument checks out
   against the code: a pass whose gate write fails sets `applied = false`
   (`internal/provision/reconcile.go:2353-2361`), and the authority clock moves only on
   a pass that applied, to that pass's start (`internal/host/assetauthority.go:11-26`),
   so no block carries an `at` after `T_w`. The far edge's test is `age > 1 h`
   (`internal/edge/homemap.go:1448`). The console's `now - since` is two readings of
   one clock, so no cross-clock term is missing. One implementation note in P3-3.
2. *The §3.5 residual.* Accept as stated. Reading the key URL is not within reach of
   any party in the trust statement: the path is answered by a platform edge over TLS,
   is not logged and never appears in a Referer. The attacker also has to win a race
   against one redirect and then read a second URL. Script on the app's origin is
   already excluded in §2.

One P1, two P2s, nine P3s.

---

## P1

### P1-1. §9 strips `carlos_gate` before tunnel and customer-fleet dispatch, which breaks the password gate there

**Section.** §9, second and third bullets; §10 "the three cookies never reach tenant
code on any dispatch".

**Problem.** §9 extends `gate.StripCookie` to three names, `carlos_gate` among them,
calls it "on every ungated route", and says that before any tunnel, customer-fleet,
link or share dispatch "the edge strips all three cookies". R10.6 ruled only that
*sign-in* cookies go only to platform edges. For `carlos_gate` the reverse channel is
where the verifier lives: a forward row is ungated at the hub and the fleet edge
enforces the gate, and an ungated `-tunnel` front row's gate is its box's.

**Evidence.**
- `internal/edge/edge.go:4612-4618`: "A target reached over a reverse channel keeps it
  for the gate on the far edge", and the strip at `:4626` excludes `up.viaTunnel` on
  purpose.
- `internal/edge/fleetforward_test.go:873` (`TestForwardLoginThroughTheRealFleetGate`),
  `:920-935`: "The hub passes the cookie through untouched, and the fleet edge admits
  it", asserting 200 from the app.
- `internal/edge/tunnel_login_test.go:149`, the control case at `:173-183`: a login for
  the front row goes down the tunnel to the box that holds the gate.

**Failure scenario.** Built as written, the hub removes `carlos_gate` from every
request to a password-gated app on a customer fleet or behind a tunnel. The visitor
logs in, the far edge sets the cookie, the next request arrives without it, and the
login page shows again, for ever. `TestForwardLoginThroughTheRealFleetGate` fails. The
§10 test as specified asserts the broken behaviour.

**Fix.** One sentence in §9 and one in §10: before a reverse-channel, link or share
dispatch the edge strips the two sign-in names (`__Host-carlos_signin`,
`__Host-carlos_signin_tx`); `carlos_gate` keeps today's rule (`edge.go:4619-4631`).
On an ungated local route, stripping all three is fine.

**Fault family.** A cookie rule scoped wider than its ruling; regression of a shipped
gate.

---

## P2

### P2-1. A waiting exclusive holder of `signinShapeMu` stalls every door on the console for as long as the slowest door in flight (§4.3)

**Problem.** Every door in §4's protected list holds the lock shared "from operation
entry until the operation ends". Set, clear and the finisher's third step take it
exclusive, and the finisher runs after every door write and every 5 minutes for a
pending row. §4.3 notes that Go's `RWMutex` blocks new shared holders once an exclusive
one waits, and argues only that this cannot deadlock. It can still stall. The lock is
console-wide, so the wait crosses accounts.

**Evidence.** The doors in the list include ones whose length a client or a box sets:
the import upload copies the request body under the door
(`internal/console/apiinstanceimport.go:547-562`), and create, move, delete and purge
make box and bucket calls. `internal/console` has 121 `lockApp`/`lockAccount` sites
that would now sit inside a shared hold.

**Failure scenario.** Account A starts an import upload and sends the body slowly. Any
member of any account turns a sign-in gate on (On is open to every member), or a
pending row's finisher fires. That exclusive request waits for A's upload. From then
on every instance create, delete, move, PATCH, domain attach, path-map write, share
create, rename, trash and password change, for every account, waits behind it. One
tenant can do this on purpose.

**Fix.** Either of:
- the exclusive side never queues: set and clear take it with `TryLock` in a short
  bounded retry and answer 503 "busy" on failure; the finisher tries again on its next
  run. Add the rule that a shared hold is taken after a client-paced body has been
  read; or
- key the lock by account and app, with the few doors that name another app (path
  maps, account move) taking each key in sorted order.

Add a test: a door held open, an exclusive request arriving, and a second door for
another account that still completes.

**Fault family.** Lock design; cross-tenant availability.

### P2-2. The pending-work refusal and the delete backstop are written for one of the console's three record-lifecycle modes (§4 item 3, §4 "Deletion and retirement paths", §4.1)

**Problem.** The console retires and creates records three ways
(`internal/console/hostclaimops.go:16-44`): the claim chain when `CARLOS_HOST_CLAIM`
is set (`:23-31`), lifetimes when the unit was admitted with the cutover on (`:32-36`,
`internal/console/lifetimes.go:159-162`), and legacy otherwise (`:41-44`). The spec
names only the lifetimes tables and `s.deleteRecordIfMatch`, and says "every console
physical delete of a record goes through `s.deleteRecordIfMatch`". That is not so:
- legacy: `retireLegacyInstanceRecord` calls `release.DeleteIfMatch` on a
  `provision.RecordKey` directly (`hostclaimops.go:72-73`). It is a third direct call;
  §4 lists two (`seedfinish.go:155`, `apiinstanceimport.go:1181`). Sidecars go through
  `provision.RetireRecord` to `provision.DeleteRecord`, an unconditional `s.Delete`
  (`internal/provision/retirement.go:64-70`, `internal/provision/provision.go:2993-2994`);
- claim: retirement runs through `hostops`, which deletes with `RemoveOrphan`
  (`internal/hostops/retirement.go:12-37`, `internal/hostops/record.go:121`). Neither
  is a `release.DeleteIfMatch` in `internal/console`, so the guard test never sees it;
- claim: pending work lives in the app's admission object, not in the lifetimes
  tables, and is resumed by recovery (`internal/console/claim_runtime.go:277-296`:
  app mutations and restores, placing, purging, deleting). §4 item 3 and the finisher's
  predicate read only `PendingLifetimesForApp`, `PendingRetirements` and
  `PendingMigrations`. §4.3's list of background passes that take the shape lock omits
  claim recovery.

**Failure scenario.** On a claim console, a delete or purge of the app is interrupted
before set. Set passes item 3, because no lifetimes row exists. Recovery then resumes
the operation and removes the protected record. The app closes (that direction is
safe), but the row stays `on` with a cause and the create door refuses, so the owner is
stuck. A resumed restore or app mutation that writes a second record carrying no
`signin` lands after activation, which is the hole item 3 exists to close.

**Fix.** Refuse up front. Set answers 409 unless the console runs the lifetimes mode
(not `CARLOS_HOST_CLAIM`, cutover on), and §4 says so. That removes the claim and
legacy cases from v1 in one line. If claim consoles must be supported instead: set and
the finisher also refuse while the app's admission has an `Op`; claim recovery takes
the shape lock shared and refuses a protected app; and the delete guard test covers
`provision.DeleteRecord`, `provision.RetireRecord` and `hostclaimops.go:73` as well.
Either way, correct the count of direct deletes.

**Fault family.** Writers racing activation; a guard narrower than its claim.

---

## P3

1. **Set takes the app lock after all.** §4.3 says set takes "no app lock", but §4.2
   has set make the `gate_since` touch, a record write, and every console record write
   holds the app lock, checked by a witness (`internal/console/recordlock.go:8-21`).
   The order (1, then 4) is legal; correct the sentence.
2. **Which mesh key signs V.** §3.4 says the "current" key. An edge signs with `.next`
   the instant it exists (`internal/edge/mesh.go:167-171`). The console accepts both,
   so it works; say "the edge's signing key".
3. **`gate_since` means `WriteRecord` rewrites the body.** Today it leaves the bytes
   alone unless it sequences, and a nested call must present bytes equal to the
   prepared ones (`record_sequence.go:113-116`, `:155-159`, `:167-172`). The new field
   has to go through the same prepared-body update as `record_seq`, and be applied
   before the `exact` comparison used by `checkKindUnchanged` (`:152`, `:184-187`).
4. **N ≤ 32 is stated, not enforced (§6.3).** Past it, the seconds bound degrades
   silently. Have the edge log and alert when a box holds sign-in targets for more
   than 32 accounts.
5. **Revocation rows for accounts that never publish are never deleted.** Old rows are
   removed by the publish (§6.1), and queueing is unconditional (§6.2), so every
   removal on the platform leaves a row for good. Add a sweep at 12 h + 5 min.
6. **"In their own transaction" (§6.2)** reads as a separate transaction. Say the
   account-wide row is inserted in the same transaction as the delete; both functions
   already have one (`store.go:2013`, `ownership.go:1015`).
7. **`validSignInShape`'s host form.** `provision` does not know the apps domain, so a
   label count cannot work. Check that the host begins with `<App>.<Account>.` and let
   the set door check the rest.
8. **Reserved paths on an edge that does not hold the row.** §9 says a route that is
   not a sign-in target answers 404. A far edge has to hand start, key and callback to
   the home box, as it does every other request for the host, and not answer 404 from
   its own lack of a row. One sentence, and a case in the backhaul test.
9. **How the set door lists "the boxes of the record's region" (§8).**
   `managedHeartbeat` reads one box by fleet and label
   (`internal/console/managedready.go:39`). Name the listing.

---

## Verdict

**NOT READY**: one P1, P1-1.

- **One cause.** A single sentence in §9 applies the sign-in cookie rule to
  `carlos_gate`. It is not a fault in the R10 mechanisms.
- **Refusing up front** does not apply to P1-1; it is the fix for P2-2.
- **Smallest change to READY.** In §9 and §10, strip only `__Host-carlos_signin` and
  `__Host-carlos_signin_tx` before a tunnel, customer-fleet, link or share dispatch,
  and leave `carlos_gate` under today's rule. Then P2-1 (the exclusive side never
  queues) and P2-2 (set refused outside the lifetimes mode). All three are text
  changes of a few lines; none reopens a ruling or needs a new mechanism reviewed.
