# Fable findings: sign-in gate spec, round 6

Reviewed: `docs/superpowers/specs/2026-12-07-signin-gate-design.md` (rev 6) at
`1aad2811dffea2727cfc795d331a6c59c7b0f457`, against the code it names on that tip.
Independent read: I did not read the other reviewer's round-6 file. No tests were run.
Every file:line below was read on this tip.

## Disposition of my round-5 P2s

| R5 finding | Rev 6 | Note |
|---|---|---|
| P2-1, issuance refused for a minute after every console restart | **Resolved** | §3.5 step 1 answers 503 with `Retry-After: 60` while the gate is `unknown` or `draining`, before the attempt is read or spent; §7 does the same; §5.2 makes it a transient with no `cause`, runs the finisher when the gate turns on, and clears `cause` on a passing run. The code agrees: `lifetimesGoverned` (`internal/console/lifetimes_cutover.go:286-288`), the states (`:78-81`), `current()` (`:271`), the sentence (`:54`), `started` set at construction (`:125`), the 60 s settle and `onAt` (`:212-231`). A restarted lifetimes console admits no legacy unit while draining (`:150-153`), so the state lasts 60 to 70 s as stated. Tests are in §10. |
| P2-2, the worker's own serial read fires on almost every tick | **Resolved** | §6.3 limits the read to boxes with a sign-in target and raises the threshold to 4 s, above the tick's 2 to 3 s sleep (`internal/host/agent.go:2675`, `:3785`); the bound and the cost are restated; §10 uses the real cadence. One wording point on the idle case is P3-3. |

## Summary of round 6

No P1. Two P2s, both small text changes that reopen no ruling. Six P3s.

P2-1 is fail-open, so I say plainly why it is not a P1 in my rating: it is the
uncovered part of the canary case rev 6 set out to close, it needs a box below
v0.52.0 that also does not serve the shared pool and still holds a leftover minted
row, and the fix is a widening with a precedent in the code, not a new mechanism.
If the coordinator weighs "unsafe at any likelihood" as P1, the fix is the same one
paragraph.

What I checked in rev 6's new parts and found sound:

- **The five-step touch (§4.2).** Every interruption leaves either the old pair with
  nothing bumped, or `(0, 0)`. A stamp needs `before` at `(0, 0)` and the etag the
  reset (or read) left, so a pair in a record was always written after the bump that
  returned its `g`. A box write between the steps carries `(0, 0)` and only costs
  the CAS. A response lost after a write that landed is safe in each step (a landed
  reset leaves `(0, 0)`; a landed stamp is a true pair). I found no interleaving
  that lets set certify an interval the pair does not cover.
- **`noteRecordDeletion` (§4.2).** The call sites are as listed:
  `internal/console/hostclaimops.go:22`, `lifetimes_retire.go:88`, `:256`,
  `remoteinstances.go:889`, `seedfinish.go:143`, `apiinstanceimport.go:1174`,
  `ownership.go:754`, `lifetimes_purge.go:44`, `:281`, `expirypass.go:297`,
  `claim_retire.go:36`, `claim_purge.go:318`. The stale-body deletes do go through
  `deleteRecordIfMatch` (`lifetimes_create.go:420`, `:428`, `:470`,
  `lifetimes_migrate.go:238`, `lifetimes_retire.go:218`). The map is never pruned
  and its mutex is not held across I/O (`remoteinstances.go:873-881`). The per-process
  argument holds with `onAt`. Two consequences the spec misses are P2-2 and P3-1.
- **The atomic-store refusal (§4 item 14).** `HasAtomicConditionalPut`
  (`internal/release/store.go:206-212`), the marker (`:197-199`), `*S3Store`
  (`:1221`), the prefix rule (`:207-209`), `TimeS3Store` returning the same type
  (`internal/console/perfs3.go:21-24`), the `DirStore` branch
  (`cmd/console/main.go:1126-1129`) and the existing use
  (`internal/console/apiconfig.go:461`) are all as cited. `cfg.Releases` is
  `openStore`'s value unwrapped on a lifetimes console (`cmd/console/main.go:568`,
  `:631`), and the guard test already exists (`cmd/console/atomicput_test.go:21`).
- **The private claim cache (§4).** The zero `ClaimCache` is ready, the mutex is
  held across body reads (`internal/domains/claimcache.go:156-157`, `:173`), and
  the shared one is read by a settings page (`internal/console/appsettings.go:791`).
  A cache only set uses, only under `signinFloorMu`, is never contended. Its
  cold cost is P3-2.
- **The repeated set (§4).** Returning the row's state for `on`, before any
  precondition, cannot restart a wait or bump `gen`. Item 13 still refuses a set
  over an unfinished `off`.
- **The heartbeat guards (§8).** `lifetimesBoxFloor` does refuse a label two reports
  claim (`internal/console/lifetimes_floor.go:95-108`) and a report dated over a
  minute ahead (`:119-122`); `BoxStale` accepts any future time
  (`internal/status/fleet.go:138-140`).
- **Renewal arithmetic (§6.1).** Re-done over one 10-second attempt: 70, 45 and
  20 s for zero, one and two failures. `signed_at` is read inside the attempt, so
  the attempt ends within 10 s of it.

---

## P2

### P2-1. A box can serve a name of the app without advertising it: the floor still misses half the canary case (§8, §4 item 8, §10)

**Section.** §8 "Every box that still advertises a name of the app": the `hosts` map
is "written from every served registry row and alias". §8's closing claim: "The
floor, over the serving set and every box that advertises a name of the app, is
what keeps such a box out."

**Problem.** The edges file is narrower than what the box's edge serves. The writer
leaves out every row whose pool the box does not serve. The edge has no such
filter. A minted row carries no pool, so it counts as the shared pool. A box that
does not serve the shared pool therefore answers its minted canary row and never
lists it.

**Evidence.**
- `internal/host/edgesfile.go:723`, `:762-764`: `pools :=
  provisionTickConfig(os.Getenv).ServedPools()`, then `if !platformAlias &&
  !r.IsForward() && !pools.Serves(r.Pool) { continue }`. The row never reaches
  `hosts[r.Host] = h` (`:809`), and an alias is published only with its primary
  (`:970`).
- `internal/domains/reconcile.go:1359-1378`: `mintedRoute` sets host, kind, socket,
  addr, backing, app, status, platform, account and region. It sets no `Pool`, so
  a minted canary row (`:493-495`) has `Pool == ""`.
- `internal/provision/reconcile.go:3767-3779`: a box with `CARLOS_POOLS` set serves
  only the pools listed; `""` is served only when unconfigured or listed.
  `PoolEvidence.Serves` is a plain membership test
  (`internal/edgesfile/servedpools.go:42-45`).
- The edge does not test a route's pool before serving it: the only pool rule in
  `internal/edge` is `localPoolEligible` (`internal/edge/haingress.go:37-42`), used
  for HA and wake decisions, not for a static row.
- The filter is the same before #1760 (`git show
  8ac7bca78^:internal/host/edgesfile.go`, line 762), where
  `PlatformAliasFold` judged only socket rows, so `platformAlias` is false for a
  minted static row. A pre-#1760 box serves that row open
  (`internal/edge/platformalias.go:39-41`).

**Failure scenario.** A static app's record is in pool `p`. Box B serves only `p`,
was the housekeeper, and minted `<channel>.<app>.<sqid>.<apps-domain>` while it
held the app's route. The record then leaves `p` (or B's pools change). B drops the
instance route and keeps the canary row, since the domains pass removes one only
when its pointer is gone (`internal/domains/reconcile.go:510-525`). B runs a
release below v0.52.0. At set: `BoxServesRecord` is false for B, and B's edges file
does not list the canary name, because its pool `""` is not one B serves. Neither
rule judges B. Set passes, and B answers the canary's bytes to anyone who reaches
it by that name. This is the round-5 canary case with the box outside the shared
pool; rev 6 closes it only for boxes that serve the shared pool. The §10 test
writes the fixture's edges file by hand, so it cannot see the gap.

**Fix.** Do not infer "may answer a name of the app" from the file's `hosts`. Judge
every platform box in the inventory: every edges file's box must have exactly one
fresh, not future-dated heartbeat whose release is at or above `SigninGateFloor`,
whatever it serves or lists. `lifetimesBoxFloor` already judges every file this way
(`internal/console/lifetimes_floor.go:86-90`, `:103-111`). The advertising rule and
its key matching can then go; the cap stays on the serving set. It costs little:
every channel pointer must already be at the floor, and a static record in the
shared pool already puts every shared-pool box in the set. Replace the §10
advertising cases with one: a box that serves no pool of the record and lists no
name of the app, below the floor, refuses by name.

**Fault family.** Evidence about what a box publishes standing in for what it
serves.

### P2-2. A touch made within 31 seconds of a removal or of activation can never pass, and set says otherwise (§4 step 1, §4.2)

**Section.** §4 step 1: when item 9's evidence fails, set "makes the §4.2 touch ...
and refuses, saying when to try again". §4.2: set requires the deletion note, every
other host's `settled_at`, and `onAt` to be before `gate_since - 31`.

**Problem.** The touch stamps `gate_since = t` with no look at those three times.
If any of them is within 31 seconds before `t`, the stamp is already invalid: the
next set will find the same evidence failing against the new `gate_since`, touch
again and restart the wait. The most natural order of work produces exactly that.

**Evidence.** The rule is `note < gate_since - 31` (§4.2, "Set requires"). The
touch's steps (1) to (5) read none of the three. A removal notes the app at its
start (`internal/console/hostclaimops.go:22`, `lifetimes_retire.go:88`, `:256`).
`onAt` is set at activation (`internal/console/lifetimes_cutover.go:230`).

**Failure scenario.** An owner asks for the gate and is refused: the app has a
sidecar (item 1). They delete the sidecar at `n` and ask again ten seconds later.
The record's old `gate_since` fails the note rule, so set touches at `t = n + 10`
and answers "try again in 65 minutes". They come back: `n >= t - 31`, the note rule
fails again, set touches again and says the wait has restarted. The gate takes 130
minutes and the first answer was false. The same happens after retiring a second
instance (the row settles, the owner retries at once) and for a set or a password
change in the first 31 seconds after the console's lifetimes turn on. Nothing is
unsafe; it fails closed.

**Fix.** One sentence in the touch, and one in step 1. In step (4), also stop,
stamping nothing, if the app's deletion note, any other host's `settled_at`, or
`onAt` is at or after `t - 31` (the comparison set makes). Set then answers "try
again in N seconds" (N at most 32) and not the 65-minute message; a password door
skips the touch, as it does on any failed step. Add to §10: delete a sidecar, set
at once, and the answer is the short retry; a set after it starts a wait that
passes at 65 minutes.

**Fault family.** A stamp written without checking the conditions it will be
judged by.

---

## P3

1. **The note can precede the record it is meant to cover (§4.2).** "Every console
   removal notes the app first, at a time at or after R's creation" is not given by
   the code for a sidecar: the delete door takes no existence check and notes
   before an unconditional delete (`internal/console/apisidecars.go:535-555`,
   `hostclaimops.go:22`, `:44`, `internal/provision/sidecar.go:447-448`) that may
   land up to 15 s later (`internal/console/apiinstances.go:60`). A sidecar created
   in between is removed under a note older than its creation. It needs a touch
   that runs over 16 s at the same moment, and a sidecar publishes no asset block,
   so nothing is exposed. Note again after the delete returns, and the sentence is
   true without the timing.
2. **The private claim cache starts cold at every console restart (§4).** Its first
   read is one GET per claim, one after another (`claimcache.go:173`), inside step
   2's 20-second deadline with the floor reads. With some hundreds of claims the
   first set after a restart can answer 503. Entries read before the deadline are
   kept (`:200`), so a retry gets further. Say so, or warm `s.signinClaims` at
   start.
3. **The idle-agent assertion can flake (§6.3, §10).** The gap between two tick
   observations is the sleep plus all of the tick's work on both sides of the read
   (`agent.go:3253-3259`, `:3785-3790`), not "a 3 s sleep plus the tick's own
   read". With the serial held at boot the tick reads nothing (`:3255-3259`).
   Assert "no worker read while tick observations arrive under 4 s apart" on a
   fake clock, not "an idle agent makes none" on the real one.
4. **Where the repeated-set answer sits (§4).** "After authorization and before any
   of the above" does not say whether it comes before `lifetimesAdmit`. It reads
   only SQL, so answer it first, also while the console is starting; say what a
   clear answers when the app has no row.
5. **The start-up serial bump (§6.1).** §6.1 reads as "after a long outage" and
   §10 as "at every start". Each bump costs every box a full pass. Make it once
   per start, and only when at least one account has a protected row.
6. **§8's description of `hosts`.** "Written from every served registry row and
   alias" should name the filters: not ready, sidecar, a pool the box does not
   serve, withheld and refused rows (`internal/host/edgesfile.go:737-773`). With
   the P2-1 fix the paragraph goes away.

---

## Verdict

**READY AFTER FIXES**: no P1. The P2s to fix without another round:

- **P2-1.** The floor's "advertising boxes" rule misses a box that serves a minted
  name without listing it (the edges file drops rows of pools the box does not
  serve; a minted row has no pool): judge every platform box's heartbeat against
  `SigninGateFloor`, as the lifetime floor does.
- **P2-2.** A touch within 31 seconds of a removal or of activation stamps a
  `gate_since` that can never pass, so the owner waits 65 minutes for a second
  refusal: have the touch stop and set answer a short retry.
