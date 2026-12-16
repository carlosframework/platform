# Fable findings: sign-in gate spec, round 4 (final)

Reviewed: `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 4) at
`3a0c04381aa70e136160a800b67718f7b522219c`, against the code it names on that tip.
Independent read: I did not read the other reviewer's round-4 file. No tests were run.
Every file:line below was read on this tip.

## Disposition of my round-3 P1 and P2s

| R3 finding | Rev 4 | Note |
|---|---|---|
| P1-1, `carlos_gate` stripped before tunnel and fleet dispatch | **Resolved** | §9 now has one rule per verifier. Only the two sign-in cookies are stripped before a reverse-channel, link or share dispatch; `carlos_gate` keeps `admitGate`'s rule (`internal/edge/edge.go:4612-4626`, the `!up.viaTunnel` exclusion at `:4626`). The three tests named still describe the behaviour (`internal/edge/fleetforward_test.go:669`, `:720`, `:873`; `internal/edge/tunnel_login_test.go:149`), and §10 adds the three-cookie case. |
| P2-1, a waiting exclusive holder stalls every door | **Resolved** | `TryLock` with a 2-second bounded retry, then 503; the finisher retries on its next run; the import upload takes its shared hold after `spoolImport` (`internal/console/apiinstanceimport.go:547-562`). The stall is gone. What is left is the opposite risk, starvation of the exclusive side, which is the ruled mechanism's cost (P3-1). |
| P2-2, refusals written for one of three lifecycle modes | **Refused up front** | Set answers 409 outside the lifetimes mode (§4 item 10, §4.4). The three modes are as the spec says (`internal/console/hostclaimops.go:16-44`, `internal/console/lifetimes.go:159-162`), a mutating unit is refused while legacy units drain (`internal/console/lifetimes_cutover.go:150-153`), and the direct-delete count is now three (`hostclaimops.go:73`, `seedfinish.go:155`, `apiinstanceimport.go:1181`), which matches a grep of `internal/console`. |

## Summary of round 4

No P1. Two P2s, both one-paragraph text fixes that reopen no ruling and add no
mechanism. Eight P3s.

What I checked in rev 4's new parts and found sound:

- **Cookie scope split (R11.1).** As above. A sign-in target is never on a reverse
  channel (§4.1), so nothing that verifies a sign-in cookie sits behind one.
- **Change-index confirmation (R11.3).** The argument holds against the code.
  `bumpAfterMutation` logs and swallows (`internal/release/changeindex.go:192-207`);
  `BumpChangeIndex` returns the error (`:212`) and a record key has a scope
  (`ChangeScope`, `:56-67`), so the call cannot fail on shape. A pass takes its start
  before the refresh (`internal/host/reconcile_filter.go:64`, `:80`, reported at
  `:153`). `Refresh` polls every time (`internal/provision/recordview.go:129-158`), and
  each poll makes its own conditional GET after taking the semaphore
  (`internal/release/changewatch.go:75-94`), so a pass that starts after `T_b` cannot
  be handed an index read from before it. A refresh that fails leaves the snapshot
  not complete and the pass walks the bucket (`internal/host/changeindex.go:136-154`).
  So every public block has `at < T_b`, and 65 minutes follows as in round 3.
  `BumpChangeIndex` already has one caller of this kind
  (`internal/console/demo_claim_moved.go:176`).
- **Lifetimes only, no expiry (R11.4).** The only statements that set a non-zero
  `expires_at` on a live app move an existing one (`internal/console/tempstore.go:157`)
  or act on a trashed row (`tempstore.go:166`, `claim_app_identity.go:127`). The worker
  takes the app lock first at `internal/console/expirypass.go:179` and `:238`, so
  "shape lock shared, before `lockApp`" is the right place. No record-key delete
  exists on a box or in `hostops` beyond the ones §4 lists.
- **Skew rule (R11.5).** The arithmetic is right: the edge stops at its own
  `valid_until - 5 min`, which is console time `signed_at + 5 min + s`. The door-key
  verifier does compare expiry with no allowance (`internal/doorkey/doorkey.go:204`;
  `MaxClockSkew` at `:217`). The rule cuts the working life of a list from 10 minutes
  to 5, which is what P2-2 below is about.
- **Key-loss cutoff (R11.6).** The ordering closes the case. Old passes have `iat`
  before the stamp; no gate is issuable until its finisher's publish, which the
  unstamped cutoff refuses; a member removed after the restart is covered by the
  account-wide entry whatever key made their subject.
- **Revision reservation (R11.7).** Reserved and committed before the PUT, under the
  per-account mutex (the door-key publisher's pattern,
  `internal/console/apidoorkeys.go:63-96`). A stamp that commits and a PUT that then
  fails is safe: the rows are stamped, so any later publish includes them.
- **`TryLock` (R11.8).** `sync.RWMutex.TryLock` is available (`go.mod`: go 1.26) and
  the console already uses the pattern (`internal/console/replicaplacement.go:559`).
  The no-deadlock argument holds: no blocking acquisition waits on a goroutine that
  can wait on it.
- **Serving set, the mechanism.** `BoxServesRecord` is the reconciler's own predicate
  (`internal/provision/reconcile.go:613-616`), `everywhereClass` returns true for a
  static record (`:445`), and the inventory, join and completeness rules are as cited
  (`internal/edgesfile/snapshot.go:168`, `:250`, `:259`;
  `internal/status/fleet.go:138`). The field it is fed is wrong (P2-1).
- **Fleet ACL.** `aclRead` grants no `control/` prefix
  (`internal/edge/storedoor.go:732-745`), so `control/signin/` is denied.
- **#1760.** Merged at `8ac7bca78`; a canary row of a gated app is refused
  (`internal/edge/platformalias.go:39-58`), and a sign-in record's `Gate` is never
  empty.

---

## P2

### P2-1. The serving set is built from the edges file's cloud region, not its placement (§8 (b), §6.3 cap)

**Section.** §8, "The set": `BoxServesRecord(BoxScope{Region: f.Region, Pools:
<f.ServedPools>}, rec)`. §4 items 8 and 12 and §6.3's cap use the same set.

**Problem.** An edges file carries two region fields. `Region` is the AWS region (from
IMDS or `CARLOS_AWS_REGION`). `Placement` is `CARLOS_REGION`, "the same env the
reconcile pass scopes by". A record's `Region` is a placement code, and the
reconciler compares it with `CARLOS_REGION`. The spec names the wrong field.

**Evidence.**
- `internal/host/edgesfile.go:1402-1410`: `Region: region` (the cloud region) and
  `Placement: strings.TrimSpace(os.Getenv("CARLOS_REGION"))`, with the comment that
  the two vocabularies travel in one file.
- `internal/host/agent.go:3914-3917`: `BoxScopeFromEnv` sets `BoxScope.Region` from
  `CARLOS_REGION`.
- `internal/edge/wakeplacement.go:207`: the existing reader compares
  `rt.Region != f.Placement`.
- `internal/provision/reconcile.go:557-568`: `inScope` returns true on
  `region == cfg.Region`, and otherwise only for an everywhere-class record.

**Failure scenario.** A sign-in gate is set on an app with a process (not static, so
home-boxed). Its record's region is a placement code, for example `ie`; every edges
file's `Region` is `eu-west-1`. `inScope` is false for every box, so the serving set
is empty. The box half of the floor passes with nothing checked, and so does the
32-account cap. A box in the record's own region that is below the floor (stale, or
not yet rolled, with every channel pointer at the floor) then serves the gated app
with the old password page and admits a `v1` cookie minted from the record's hash,
which is the residual §8 says the floor keeps out. A static record is not affected in
that direction: `everywhereClass` is true, so every pool-matching box still counts,
and the handbook case works. A box whose placement is a fleet placement would be
counted when it should not be, which only refuses more.

**Fix.** In §8 write `BoxScope{Region: f.Placement, Pools: <f.ServedPools>}`. Add one
sentence that an empty serving set is a refusal (503), since a record that no box
serves cannot be judged. Add the missing test to §10's floor list: a home-boxed
record whose region's box is below the floor refuses, with a fixture whose `Region`
and `Placement` differ.

**Why P2, not P1.** The mechanism R11.2 ruled is the right one and the paragraph
states its intent ("the reconciler's own question", "a home-boxed record's is its
region's"). One identifier is wrong. The fix needs no review.

**Fault family.** A guard fed the wrong input; two vocabularies for one word.

### P2-2. The skew rule leaves one renewal of slack, and the renewal has no retry (§6.1, §6.3)

**Section.** §6.1 "Renewal"; §6.3 "The bound, with skew".

**Problem.** Before R11.5 a list admitted for 10 minutes and was re-signed every 3,
so two renewals could fail in a row. Now an accurate edge admits on a list for 5
minutes. With a 3-minute renewal and the 30-second backstop read, the spec counts
about 1.5 minutes of slack. That is less than one renewal period. §6.1 says the
scheduler "publishes every 3 minutes ... whenever the publish is allowed" and says
nothing about a renewal that fails, or about the first one after a restart.

**Evidence.** §6.1: a renewal does not bump the serial, so the edge sees it only at
the 30 s backstop. §6.3: admission needs `now + 5 min < valid_until`. The publish it
copies returns the conflict after a fixed number of lost CAS attempts
(`internal/console/apidoorkeys.go:63-83`). The scheduler it sits beside runs its work
at start and then on a ticker, serially (`apidoorkeys.go:357-376`), but §6.1 does not
say the renewal does the same.

**Failure scenario.** A list is signed at `t`. The renewal at `t + 3 min` fails once:
a store 5xx or timeout on the PUT, a busy database, or a lost CAS. The next tick is
`t + 6 min`. Every edge stops admitting at `t + 5 min` and gets the new list at about
`t + 6:30`. Every member of the account sees the Sign-in page for a minute or more,
and signing in again does not help, because the edge refuses the list, not the pass.
With 480 renewals per account per day, an ordinary transient store error does this
every few days. The same happens when a console restart lands just before a tick and
the scheduler waits a full period before its first publish, and when a serial loop
over many accounts is held up by slow store calls.

**Fix.** The 3-minute schedule stays (R10, R11). Add to §6.1:
- a renewal that fails or is refused is retried every 15 seconds until it succeeds;
- the scheduler publishes once at console start, before its first wait, as
  `StartDoorKeyResign` does;
- the next renewal is due 3 minutes after the account's last successful
  `published_at`, not on a free-running tick, and accounts are published with bounded
  concurrency so one slow account does not delay the rest.

Add a test: one failed PUT at a renewal, and a console restart just before a tick,
each leave an accurate edge admitting throughout.

**Fault family.** A fail-closed bound tightened without re-doing the availability
arithmetic.

---

## P3

1. **The exclusive side can starve (§4.3).** `TryLock` fails whenever any shared
   holder exists. A door that runs long after its body is read (an import's box and
   bucket work, a purge), or one tenant running two overlapping loops of any door in
   §4's list, keeps set, clear and every finisher at "busy" for as long as it lasts,
   for every account. It fails closed: a gate that cannot finish is not issuable.
   This is the cost of the mechanism R11.8 ruled, and §15 already lists the per-app
   lock. Say it in §4.3, and have the finisher alert when a row has been unfinished
   for more than a few minutes.
2. **32 accounts per box is 32 per pool for static apps (§6.3, §4 item 12).** A static
   record's serving set is every pool-matching platform box, so each such box counts
   every static sign-in app. In the shared pool the cap is therefore 32 accounts with
   a static sign-in app on the whole deployment. State that plainly.
3. **A retired box's edges file turns a 409 into a 503 after a day (§8).** A stale
   heartbeat in the set gives a 409 naming the box. After 24 hours the status listing
   drops the report (`statusListingHorizon`, `internal/status/fleet.go:258`), the edges
   file then has no heartbeat at all, and `JoinLive` marks the evidence incomplete
   (`internal/edgesfile/snapshot.go:194-205`), so the refusal becomes a 503 that names
   nothing. Have the 503 name the edges file with no heartbeat, so the operator knows
   which one to remove.
4. **`signed_at` should be read before the publish transaction begins (§6.1 step 2).**
   "The time of that read" could be a clock reading taken after the snapshot. Reading
   it first keeps `signed_at <= removal` exact for any removal the read missed.
5. **Stale 10-minute wording.** §6.1 "After reap" says the list "expires 10 minutes
   later and any such record closes". With the skew rule an accurate edge closes at 5.
   Use "at its admission limit (§6.3)" as §5.2 does.
6. **The cap's reads have no total bound (§6.3).** One GET per protected row on the
   console, each with a 5-second deadline, under `signinFloorMu`, which every channel
   publication waits on. Give the whole floor and cap read one deadline (say 20
   seconds), then 503.
7. **Set's exclusive re-check reads more than "one LIST, one GET and SQL" (§4).** Items
   4 and 7 need the claim cache and the mesh key. Say the re-check uses the values
   read in step 1 for those two, or count the reads.
8. **Existing sidecars (§4).** Sidecar create is refused while protected, but §4 item 1
   does not say whether set refuses an app that already has a sidecar record. Sidecar
   hosts are not public names, so either answer is safe; pick one. Also say set is
   admitted as a mutating unit, since a plain read is admitted as `cutoverOn` while
   legacy units still drain (`internal/console/lifetimes_cutover.go:150-155`).

---

## Verdict

**READY AFTER FIXES**: no P1. The P2s to fix without another round:

- **P2-1.** §8 builds the serving set from `f.Region` (the cloud region); it must be
  `f.Placement`, with an empty set refused and a home-boxed test added.
- **P2-2.** §6.1 gives the renewal no retry and no publish at start, and the skew rule
  left it 1.5 minutes of slack; add the retry, the start-up publish and the
  `published_at`-based schedule.
