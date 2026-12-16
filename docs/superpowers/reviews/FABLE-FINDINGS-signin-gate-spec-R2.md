# Fable findings: sign-in gate spec, round 2

Reviewed: `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 2) at
`6b5fda03081ab5e87c20aef6801834c6ef18733a`, against the code it names on that tip.
Independent read: I did not open the other reviewer's round-2 file. No tests were run.
Every file:line below was read on this tip.

## Disposition of my round-1 P2s

| R1 finding | Rev 2 | Note |
|---|---|---|
| P2-1, pass minted while the removal commits | **Resolved** | `iat` is read before the final `Store.Role` check (§3.5 step 8, §7) and `at` is stamped by the drain after commit (§6.2). `iat <= check < commit <= at` holds in whole seconds. One assumption is unstated (P3-6). |
| P2-2, `gen` repeats, removals unqueued | **Resolved** | Random `gid` per generation, compared by the edge (§3.1, §3.7); queueing is unconditional (§6.2). |
| P2-3, absent, expired and never-read lists | **Resolved** | One admission rule; every case admits nobody; the initial snapshot is published before the gate is issuable (§5.2 step 2, §6.3). |
| P2-4, planted tx cookie and `next` | **Resolved** | `__Host-` cookies, any verifying cookie accepted, `SafeNext` at key and again at callback, `/.carlos/` refused (§3.4, §3.6). |
| P2-5, serial trigger behind the clamp | **Resolved** | The worker is fed on every tick ahead of the clamp and reads the serial itself during a full pass (§6.3). The cited lines are right (`internal/host/agent.go:2675-2676`, `:3266`, `:3299`, `:3310`). |
| P2-6, signing preconditions | **Resolved** | Edge without pubkey or store admits nobody; set refusal 7; `release.BumpSerial` called directly and its error acted on (`internal/release/serial.go:51` returns an error; `internal/console/serialbump.go:32-41` does not). |
| P2-7, unkeyed subject | **Resolved** | HMAC under `signin_subject_key` (§3.1). One wording slip (P3-9). |

Nothing is carried forward.

## Summary of round 2

The credential argument still holds, and the rev 2 changes close the round-1 holes
without opening a new way to obtain a pass:

- The two new separators cannot collide with each other or with the door-key one
  (`"carlos signin-pass v1\n"`, `"carlos signin-revocations v1\n"`,
  `"carlos door-keys v1\n"` at `internal/doorkey/doorkey.go:46`).
- The three-leg start binds the minting request to the browser that began it. I tried
  each substitution: an attacker's `pk` with the victim's session needs the victim to
  carry the attacker's attempt cookie, which a `__Host-` cookie on the console origin
  rules out. An attempt begun for an attacker's host is bound to that host by the row's
  `h` and cannot be spent on another. A `begin` aimed at any host under the apps domain
  lands on an edge path that answers 404 off a sign-in target, so the attempt id never
  reaches tenant code.
- The store door still denies `control/signin/` to a fleet: `aclRead` grants exact
  control keys and three prefixes, none of them `control/`
  (`internal/edge/storedoor.go:732-745`).
- A sign-in record always has a non-empty `Gate`, so every existing `Gate != ""` test
  (41 sites outside tests) keeps failing closed where `Gated()` is missed.

No P1. Four P2s. Two are about the console's record writers, where the spec describes
the existing code wrongly (§4.1, §4.3). One is the floor (§8). One is the new
unauthenticated write (§3.3). Twelve P3s.

---

## P1

None.

---

## P2

### P2-1. `signinShapeMu` cannot be both "taken first" and taken inside `s.putAppRecord` (§4.3, §4.1, §5.2)

**Problem.** §4.3 says the lock is "taken first, before any app, host, regional or SQL
lock", and that "`s.putAppRecord` and the doors above take it shared from their check
through their commit". §4.1 makes `s.putAppRecord` a wrapper around the record
primitives. Those calls sit inside the app lock today, by rule: "Every console write of
an instance or sidecar record holds the same lock" (`internal/console/recordlock.go:8-21`;
the call is the body of `withRecordLock`, for example
`internal/console/appsettings.go:1247`). The recovery replay writes "under the app lock
it holds" (`internal/console/lifetimes_create.go:495-513`). The documented order is
account lock, then app lock, then hostname (`internal/console/applocks.go:80-82`). §5.2
adds that `convergeSigninGate` "runs under the app's record lock" and writes through
the helper. So the helper takes the shape lock after the app lock, and a door takes it
before. A door that also writes takes it twice.

**Failure scenario.** Go's `RWMutex` blocks new shared holders once an exclusive one
waits, and forbids recursive read locking for that reason.
1. One request: a password door takes the lock shared at its check, then the app lock,
   then calls `s.putAppRecord`, which asks for it shared again. If a set, clear or
   completion asked for it exclusive in between, the second shared request waits behind
   the exclusive one, which waits on the first. The console stops writing records until
   it is restarted. Completion runs after every door write and every 5 minutes for a
   pending row, so an exclusive waiter is routine.
2. Three goroutines: the converge for app X holds the app lock and waits shared; a set
   for app Y waits exclusive; a door for app X holds shared and waits for X's app lock.

**Fix.** State one rule: the shape lock is taken once per operation, at entry, before
the account and app locks, by the door or by the background pass (lifetime recovery,
the converge, the sweeps). `s.putAppRecord` never takes it. It requires proof that the
caller holds it (a token argument that only the acquiring function can produce), and
the guard test checks every caller passes one. Say that the converge takes the shape
lock shared before the app lock. Add a hooked test with an exclusive waiter queued
between a door's check and its write.

**Fault family.** Lock order; writers racing activation.

### P2-2. `s.putAppRecord` and its guard test cover about a quarter of the console's record writes, and none of the box's (§4.1, §4.2, §13)

**Problem.** §4.1 says the helper "wraps every console call of `provision.WriteRecord`,
`UpdateRecord` and `CreateRecord`" and a guard test "fails on any other call of them in
`internal/console`". Those three names have 14 call sites in `internal/console`.
The console writes records through other exported functions that the test, as defined,
never sees:
- the narrow setters over `updateRecord` (`internal/provision/provision.go:1132`, which
  decodes, mutates and calls `WriteRecord` at `:1212`): 39 console call sites of
  `provision.SetRecord*`. They include exactly the fields `signinShapeOK` is about:
  `SetRecordFirstFleetBox` (`internal/console/instancelabel.go:255`),
  `SetRecordFleetBox` (`internal/console/fleetrelabel.go:307`),
  `SetRecordReplicaAssignment` (`internal/console/replicaplacement.go:310`),
  `SetRecordCoordinator` (`internal/console/replicacoordinator.go:120`),
  `SetRecordMove` and `SetRecordRegion`;
- `provision.DeleteRecord`, `CreateRecordReplica`, `CreateSidecarRecord`
  (`internal/provision/provision.go:2993`, `replica.go:83`, `sidecar.go:331`);
- `internal/hostops`, which the console imports in 52 files and which calls
  `WriteRecord` itself (`internal/hostops/create_effects.go:103`,
  `console_move_grant.go:205`, `record_sequence.go:49`).

Boxes write records too: `internal/host` has more than 30 call sites of
`SetRecordMove`, `SetRecordRun`, `SetRecordSeed`, `SetRecordCoordinator` and
`SetRecordReplicaRelease`. No console helper sees those. §13's row "one shape check in
the record-write helper" and the §4.1 title ("across every writer") overstate it.

**Failure scenario.** The implementer builds the helper and the guard as written. The
guard passes. The fleet-placement, replica, coordinator, move and region writes of a
protected app do not go through `signinShapeOK`, so the only thing stopping them is
each door's own refusal in §4. That is the single layer #1750 lost rounds to, and the
spec claims a second one that is not there. `password_gate_since` is also "maintained
on every write" only for the wrapped quarter (harmless today, since the narrow setters
do not change `Gate`, but nothing pins that).

**Fix.** Put the check where every writer passes: a hook in `provision.WriteRecord`
(it already refuses runtime and kind changes for every writer, `record_sequence.go:113-124`)
that compares the before and after bodies and refuses a write that removes or changes
`signin`, or changes `Gate`, host, `Addr`, `Addrs`, fleet box, tunnel, link or replica
fields while the before body carries `signin`, unless the context carries the converge
flag. That needs no SQL and covers the console, hostops and boxes at the floor. Keep the
console helper for what needs SQL (the second-record refusal and `password_gate_since`),
and widen the guard test to every exported record writer in `internal/provision` and
`internal/hostops`. Correct §4.1 and §13 to say which layer covers which writer.

**Fault family.** Writers racing activation; a guard narrower than its claim.

### P2-3. The floor judges one "effective system channel", which the code does not define, and only fresh boxes (§8, §4 item 8)

**Problem.** "The effective system channel" appears six times in the spec and nowhere in
the code. A deployment has several router channels, and a box follows its own. The
fleet floor, which §8 cites as its pattern, learned this in review and says so: "The
barrier judges the published pointers themselves, every channel's, not the channels the
heartbeats say are followed (Task 9 R1 P1): a box whose heartbeat is stale or missing
still follows its channel" (`internal/console/fleetfloor.go:150-153`; the loop over
every channel pointer is `:185-210`). §8 does the opposite on both counts: one channel,
and "every fresh box".

**Failure scenario.** The handbook's box follows `canary`. Set passes: the box is fresh
and at the floor, and the default channel is at the floor. Later a `canary` pointer
below the floor is published (a rollback, routine on dev). The channel judge looks only
at the "effective" channel and allows it. The box downgrades and, per §8's own residual
list, either admits a `v1` cookie that the account's fleet can mint from the record's
hash, or serves a canary row open. The second path: the box is not fresh at set (a stale
heartbeat) and is on an old release, so the preflight never counts it.

**Fix.** Judge as `fleetCreateFloorRefusal` does: every router channel pointer, two
segment channels included, at set and in the channel judge, with the override per
pointer. In the preflight, require the box that holds the record to be fresh and at the
floor, and refuse (503) when it is not, in place of "every fresh box". Define or drop
"effective system channel".

**Fault family.** Older binaries (R6 mechanism); a check scoped narrower than what
boxes follow.

### P2-4. `GET /signin/begin` is an unauthenticated SQL insert with no limiter and no cap (§3.3)

**Problem.** Begin "needs no session" and inserts a `signin_attempts` row on every
request. The spec gives it no rate limit, no per-address or global cap, and a sweep
that removes rows only after 10 minutes. The console is one SQLite writer.

**Failure scenario.** A client requests `/signin/begin?h=a.b.<apps-domain>` in a loop.
At 500 requests a second the table holds 300,000 rows and the console's write lock is
contended by anonymous traffic. The writes that suffer are the ones this design makes
time-critical: the removal transaction, the drain's stamp, and the attempt consumption
at authorize. R5's "within seconds" then depends on an endpoint anyone can call.

**Fix.** Make begin write nothing. Set the cookie to 16 random bytes and put in the URL
an attempt token the console can check without a row: `exp` and
`HMAC(signin_subject_key-derived key, cookie value || "\n" || h || "\n" || exp)`.
Authorize, which has a session, recomputes the HMAC from the cookie it received, and
records single use by inserting the token id then (`INSERT` that must succeed). The
binding to the browser and to `h` is unchanged, and the only writer is a signed-in
person. Failing that, put begin behind a per-address limiter and a global row cap that
answers 503.

**Fault family.** Request budget; anonymous write amplification.

---

## P3

1. **Script on the app's own origin is outside the confinement claim (§2, §3.6).** The
   edge answers `/.carlos/signin/key` and `/callback`, but a service worker registered
   by the app at scope `/` sees those navigations, with `attempt` and `s` in the URL. It
   can send the browser to authorize with its own `pk` and read the sealed callback. So
   whoever could deploy to the app (a member since removed), or an XSS in it, can
   collect current members' passes from their browsers. The same script can already
   read the gated pages through the victim's browser, so this is not a new class, but
   §2's "only that browser holds the private half" should name the limit. A namespace
   name that changes hands carries the old holder's service worker with it.
2. **§3.3 and §3.5 disagree** on the two-tab case: §3.3 says the earlier tab "shows a
   fresh start link (§3.5)"; §3.5 step 2 says the 400 has no link.
3. **`signin_attempts.next` is never read.** The key leg takes `next` from the query.
   Drop the column or say what uses it.
4. **Sign-in in another browser.** After an email sign-in the console lands on
   `/?next=...` (`internal/console/emailsignin.go:288-296`), which resolves an account
   and mints a personal one for a new person (`internal/console/server.go:3079-3085`).
   So a stranger who clicks Sign in on a gated site gets a console account before the
   neutral refusal. A link opened in another browser, or a first sign-in slower than 10
   minutes, ends at the 400 with no way back. Say both are accepted, or give the 400 a
   plain "go back" hint.
5. **Turning the gate off makes the app public** (`Gate = ""`, §5.2), and the password
   that was there before is gone. There is no path from sign-in back to a password
   without a public window. The confirmation copy must say so; a later slice could
   offer "replace with a password".
6. **The stamp ordering assumes one clock that does not step back.** `iat` and `at` are
   both the console host's wall clock. Say so, and say `cmd/console member` runs on the
   same host.
7. **Revision comes from the bucket object** ("one above the object read"). If the
   object is ever deleted, the console recreates it at revision 1 and every running
   edge ignores it as lower than the highest seen (§6.3), so the account's apps close
   at `valid_until` and stay closed until each edge restarts. Keep the revision counter
   in SQL.
8. **No steady-state repair.** The converge runs for rows with `done_gen < gen`,
   `announce_pending` or `cause` (§5.2). A record rewritten by a binary that predates
   the field loses `signin` and keeps `Gate`: the typed decode and re-marshal drops
   unknown fields (`internal/provision/provision.go:1166-1212`,
   `internal/provision/maintenance.go:38-77`). The app then shows a dead password page,
   `v1` cookies are accepted from hash readers, and the console still says `on`. Have
   the 5-minute renewal also verify each `on` row's record and reopen the converge on a
   mismatch. P2-2's hook stops current writers; this covers the rest.
9. **"The key is never in a bucket object" (§10)** should say the deployment bucket.
   The console database is replicated to object storage.
10. **`ReapAccount` deletes the account's app rows** (`internal/console/store.go:2018-2025`).
    Say whether `signin_gates` rows go with them. If they do, the account-wide cutoff is
    never published (no protected row) and the app closes at `valid_until`, up to 15
    minutes, not seconds. Publish the cutoff before the rows go, or keep them.
11. **Smaller statements to add.** Renewals stamp unstamped rows first, as the drain
    does, and do not bump the serial. The edge normalises the request host (lower case,
    no port) before it puts it in `h`. Set holds `signinShapeMu` exclusive across bucket
    reads (claims, box releases, the pointer), so give those reads a deadline. How the
    console evaluates the `free` test of step 7, since `byHost` and `deploymentRoutes`
    are box-side data (`internal/domains/namespacealiases.go:136-142`).
12. **The brief's "10-minute fail-closed bound"** is rev 1's number. Rev 2's bound is
    the 15-minute `valid_until` with a 5-minute renewal, and it is consistent through
    §6 and §10.

---

## Verdict

**READY AFTER FIXES**: no P1. P2-1 to P2-4 are fixed without another round.
