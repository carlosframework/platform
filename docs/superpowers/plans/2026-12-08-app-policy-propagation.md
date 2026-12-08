# App-policy propagation to fleet boxes (#1357) — plan

Date: 2026-12-08. Discussion: carlos/platform #1357 (Paul's decision post,
2026-12-08). Handoff: `.superpowers/sdd/2026-12-08/HANDOFF.md`. No separate
spec: the decision post and this plan's Design section are the authority.

## Problem, as of main baf94e4d1

`carlos apps set --egress-allow` or `--size` reaches a fleet box only at the
box's policy backstop. #1717 (f7ff0def0) made that backstop an exact 5
minutes on fleet boxes, so a change lands usually within about 6 minutes and
at most about 11 (docs/site/cli.md:272). Fleet boxes have no change index, so
nothing tells them a policy moved. Revokes wait the same.

## Design

**The signal.** `control/serial` (internal/release/serial.go) is the object
every box, fleet boxes included, already GETs every 2 s (fastTick,
internal/host/agent.go:3277; the fleet store door grants it,
internal/edge/storedoor.go:737). It gains one field:

    app_policy_rev string, omitempty

an opaque token. The console sets it to a fresh random value (16 bytes,
crypto/rand, hex) in the same compare-and-swap that bumps the serial, after
every write or delete of a `control/app-policy/` object. Every other bump
(`BumpSerial`) copies the field forward unchanged, so an unrelated console
edit never hides a policy change from a box that missed it.

**Why deployment-wide, not per account or per app.** `control/serial` is
unsigned and every fleet box of every account reads it. A per-account or
per-app map would publish other accounts' ids and activity to every tenant's
box. One opaque token says only "some app policy changed". Cost: one LIST of
`control/app-policy/` per fleet box per policy edit anywhere in the
deployment, bounded by the clamp below. Policy edits are rare, human actions.

**Why a random token, not a counter.** A binary that predates this field
(an older console, or a platform box's agent: movespass, relocatepass and
the replica coordinator call `BumpSerial`) drops the field on its bump. With
a counter, drop-to-zero then a new edit back to the old number could look
unchanged to a box that missed the middle read. A random token never
repeats, so any drop or edit is a change, and a drop costs at most one
spurious listing.

**The box.** On a fleet box only (the same test as policyBackstop,
`shouldSkipPublisherElection`), each successful serial read hands
`doc.AppPolicyRev` to the process's PolicyCache (`NoteRevision`). The first
call seeds and forces nothing (boot already lists: the first pass's backstop
is due). A later call with a different value marks a listing pending. A
pending listing makes the backstop due for the next full pass, through the
existing `backstop()` (ETag listing, GETs only for changed ETags, signature
and expiry checks unchanged). The console bumps the serial in the same CAS,
so the same tick's serial move runs that full pass.

A bare serial move (token unchanged) changes nothing: the full pass lists
only if the 5-minute backstop is already due, exactly as today.

**The clamp.** A pending listing is honoured at most once per
`PolicyRevisionClamp` (1 minute) after the last completed listing. Inside the
window it stays pending, and the next full pass past the window lists (the
fleet floor runs one every 5 to 6 minutes; the backstop is the outer bound).
This bounds what one account scripting policy edits can cost every other
fleet box: at most one extra LIST a minute.

**Kept.** The 5-minute fleet backstop (#1717) and the 30-to-33-minute
backstop elsewhere. Platform boxes ignore the field (their change index
already moves the app's generation on a policy write). Old fleet boxes
ignore the field. Old consoles never set it, and their boxes behave as
today.

**Re-signs.** The console re-signs every policy each 12 hours
(doorKeyResignEvery) without changing it. Those writes do not move the
token; boxes take the new ETag at their backstop, as today. A re-sign that
publishes the recorded revision over a different one in the bucket (the
repair branch, `!bytes.Equal(r.wire, row.Wire)` in internal/console/
apipolicy.go) is a content change and does move it.

## Global constraints

- Zero added storage requests when no policy changed. A bare serial move
  never triggers a listing. Tests prove it by counting store requests.
- A revoke (an entry removed, or the policy deleted) reaches a fleet box
  within one signal cycle: the tick that sees the serial move lists and
  applies it.
- A box that missed an update (token A, then B, then C; the box read A then
  C) still lists.
- Field name on the wire: `app_policy_rev`. Clamp: `PolicyRevisionClamp = 1
  * time.Minute` in internal/provision. Token: 16 random bytes, lower-case
  hex (32 characters).
- No change to the store door, root, the change index, or the signature
  and expiry rules. No new store object.
- Subagents: never run git worktree, git stash or git config commands, and
  never delete by glob. Scratch goes in `mktemp -d`, removed by exact path.
  Targeted `go test ./internal/<pkg>/ -run '<Name>'` runs only. Do not set
  GOCACHE, GOMODCACHE or GOTMPDIR. No tenant names in code, tests or text.
  Never dispatch subagents.

## Task 1: the serial field (internal/release)

Files: internal/release/serial.go, internal/release/serial_test.go (create
or extend).

- `SerialDoc` gains `AppPolicyRev string \`json:"app_policy_rev,omitempty"\``.
- `BumpSerial` copies `doc.AppPolicyRev` into the next doc.
- New `BumpSerialAppPolicy(ctx, s, now) error`: the same CAS loop (share
  it: one unexported helper taking a function that builds the next doc), but
  the next doc carries a fresh token from `newAppPolicyRev()` (16 bytes from
  crypto/rand, hex). A fresh token per attempt is fine. Failure handling and
  the context check before the Put are exactly BumpSerial's.
- Update the package-file doc comment to say what the field is and why it is
  a random token (see Design).

Tests:
- BumpSerial on a doc holding a token keeps it and increments the serial.
- BumpSerialAppPolicy increments the serial and sets a 32-character hex
  token different from the previous one (call it twice; tokens differ).
- A doc written without the field (old shape) reads with an empty token;
  BumpSerial writes no `app_policy_rev` key (omitempty), byte-checked.
- A CAS conflict on the first attempt retries and still sets a token.

## Task 2: the console announces policy writes (internal/console)

Files: internal/console/serialbump.go, internal/console/apipolicy.go,
internal/console/server.go, tests beside them.

- Add `(s *Server) bumpSerialAppPolicy(ctx)`: bumpSerial's exact shape
  (nil-bucket return, WithoutCancel plus 2 s, log-only failure, jobFailed)
  calling `release.BumpSerialAppPolicy`.
- Call it instead of `bumpSerial` after a successful policy write in the
  `apps set` handler (apipolicy.go, the `s.bumpSerial(ctx)` after the write
  around line 611). Read the handler first: if the bump also runs on paths
  where nothing was written (a no-op set, a refusal), keep plain bumpSerial
  there; the token moves only when a policy object was written or deleted.
- The re-sign path (apipolicy.go ~975-1045): after a successful PutWire on
  the repair branch only (the recorded wire differed from the bucket's), call
  bumpSerialAppPolicy. An ordinary re-sign does not.
- clearAppPolicy (server.go ~5598): after a successful delete, call
  bumpSerialAppPolicy.
- Any other `apppolicy.PutWire` or `apppolicy.Delete` call in
  internal/console (grep at the start; today there are the three above):
  same rule.
- Guard test (source scan, like the #1717 write-path guard): every function
  in internal/console's non-test files that calls `apppolicy.PutWire` or
  `apppolicy.Delete` also calls `bumpSerialAppPolicy`, or is in an explicit
  allow-list with a one-line reason. Today the list is empty.

Tests (behaviour, against the console test server and its store):
- `apps set --egress-allow` (grant), then a revoke: each moves the
  serial's token, and each token differs.
- An `apps set` that writes nothing does not move the token.
- clearAppPolicy on a present object moves the token; on an absent one it
  does not.
- An ordinary re-sign does not move the token; the repair re-sign does.

## Task 3: the cache reacts to the token (internal/provision)

Files: internal/provision/apppolicy_cache.go,
internal/provision/apppolicy_cache_test.go.

- `PolicyCache` gains: `rev string`, `revSeen bool`, `revPending bool`,
  `lastList time.Time` (set whenever a listing completes:
  `completeBackstop`).
- `PolicyRevisionClamp = time.Minute` with a doc comment (the clamp in
  Design).
- `func (c *PolicyCache) NoteRevision(rev string)`: under `c.mu`. First call
  seeds `rev` and sets `revSeen`, no pending. Later, a different value sets
  `rev` and `revPending`. Equal value: nothing. (It must not take a context
  or touch the store.)
- `backstopDue(now)` is also true when `revPending &&
  (lastList.IsZero() || now.Sub(lastList) >= PolicyRevisionClamp)`.
- `completeBackstop` clears `revPending` and sets `lastList = now`. A failed
  listing leaves `revPending` as it is (c.failed already retries).
- Update the PolicyCache doc comment's rule 1 and the fleet-box paragraph:
  a fleet box also lists when the serial's app-policy token moved, at most
  once per PolicyRevisionClamp; steady state adds nothing.

Tests (a counting store: count LIST of `control/app-policy/` and GETs of
policy keys; reuse the existing test store helpers in
apppolicy_cache_test.go if one counts already):
- Seed, then 20 full passes over 4 minutes of fake clock with the token
  unchanged: zero listings and zero GETs after the first backstop.
- Token changes once: the next full pass lists exactly once and GETs only
  the changed policy; a revoke (policy deleted, or an egress entry removed
  and re-signed) is what that pass returns.
- Missed update: seed A; NoteRevision(C) without ever seeing B: lists.
- Clamp: two token changes 10 s apart: one listing at the first, the second
  stays pending; a full pass 10 s later does not list; a full pass after the
  minute lists once.
- A failed listing with the token pending: the next pass retries (one more
  listing), then the pending flag clears.
- Scoped passes (readScope.backstop false) never list, even when pending.

## Task 4: the box feeds the token (internal/host) and the docs

Files: internal/host/agent.go (fastTick), internal/host/policybackstop.go,
a new internal/host/policyrev_test.go, docs/site/cli.md:272.

- In fastTick, after a successful serial read (`!held && err == nil`) and
  before the serial switch, on a fleet box only, call
  `armedPolicyCache.Load().NoteRevision(doc.AppPolicyRev)` (nil-safe). Put
  the fleet test in one place: a `fastDeps` field `policyRev func(string)`
  set where fastDeps is built, only when `shouldSkipPublisherElection`
  holds, so tests can drive it and platform boxes never call it.
- The seed case must also note the token (the first read seeds the cache's
  token too).
- Host test, with the fake fleet store the #1717 tests use
  (policycache_wiring_test.go and policybackstop_test.go show the pattern):
  1. Fleet box armed, first backstop done. A bare serial bump: fastTick runs
     the full pass and the store sees zero `control/app-policy/` listings
     and zero policy GETs.
  2. A policy revoke written to the store plus `BumpSerialAppPolicy`: one
     fastTick later the box's registry row carries the revoked egress allow
     (or size), with one listing.
  3. Missed update: two policy writes with two announcements, the box's
     tick reads only the second: it lists and applies the latest.
  4. A platform box (not fleet): the token is never noted.
- docs/site/cli.md:272: a fleet box now picks up a change within a few
  seconds when the console can announce it, and otherwise within the
  5-minute backstop as before. Draft the sentence; the controller runs the
  copy review before it lands.

## Gates (controller)

- Astra per task (max three rounds), Fable on the whole branch.
- Census: `make census-card` after Task 4; card and Astra verdict on #280 if
  it reports scope.
- CI, then squash-merge on amadan with -expect and -message. Post on #1357.
