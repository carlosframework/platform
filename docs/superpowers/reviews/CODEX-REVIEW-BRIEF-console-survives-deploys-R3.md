# Review brief: console sessions and runs survive deploys (#2090), round 3 of 3

Repo carlos/platform, branch `console-survives-deploys`, the commit named
in your prompt. The branch was rebased onto current main on 2026-12-23.
Under review: the whole diff `origin/main...console-survives-deploys`,
with the last activator commit ("drop the delayed memory shrink") checked
closely. Authorities: discussion #2090; AGENTS.md (including "Stopping
rules"); the round 1 brief (`CODEX-REVIEW-BRIEF-console-survives-deploys.md`:
the change, scope, items 1 to 7 and severity rules still apply) and the
round 2 brief (`-R2.md`).

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim against that code.

## Round 2 and Paul's ruling

Round 2: Astra 1 P1 / 1 P2 / 1 P3 (NOT READY); Fable 0 P1 / 2 P2 / 3 P3.
Both found the same fault: the round 1 fix let the sweep shrink the
instance's parent memory later (`ops.heldTier`, the deferred branch of
`retryParentRestoreLocked`), with `raised` clear, so overlap and release
admission did not wait for it, and its stale write could land under a
later generation. It was the second round in the memory family, so work
stopped and Paul chose (2026-12-23) **option 3: no delayed shrink.**

What changed:

- Removed `opSet.heldTier`, `heldTierOf` and the deferred branch.
  `retryParentRestoreLocked` launches only for a raised parent again, as
  on main; it restores to `restoreTierLocked(e)` as computed at launch.
- Memory behaviour now: at the end of an overlap, `leaveSet` restores the
  parent to `restoreTierLocked`, the larger of the current generation's
  tier and the `keptTier` of any run or session still on an older
  generation. **It stays there when that command ends.** Only the next
  overlap's raise and restore, or the instance's next cold start
  (`cgroup.ensureParent`), sets it again. The cost is memory headroom on
  the box until then, never a squeeze.
- The overlap raise keeps the kept tier as the incumbent's share
  (`swap.go`, `incumbentShare`), unchanged from round 2.
- Round 2 P2s applied: `TestACommandOnARetiredGenerationKeepsItsMemory`
  now runs a second overlap with the session open (expects the raise
  `1 GiB + 512 MiB` from a 512 MiB incumbent and a second restore to
  1 GiB), checks nothing shrinks at the session's end, and that the next
  overlap raises and restores at 512 MiB. It fails if `incumbentShare` is
  mutated to `incumbent.Tier` (checked). The two sweep pin tests no longer
  call `persistGenerations` themselves.
- P3s: comments on `leaveSet`, `interactive.Status`, `supersedeCmdsLocked`.
- Census re-proposed for `leaveSet` and `retryParentRestoreLocked`.

## What to check this round

1. **Memory.** With the delayed shrink gone, can the parent ever be below
   what a running generation or surviving command was admitted with, in
   any order of: overlap raise, `leaveSet`, a failed then retried restore,
   a second overlap, a hold swap, a live resize (`resizing`), the command
   settling? Is `restoring` once again only ever set with `raised`, so the
   existing admission guards (`swap.go`, `rootfsrelease.go`) cover it? Is
   the parent's larger tier ever refused by root's `/parent`, or counted
   against a fleet reservation wrongly?
2. **Nothing left over** from the removed shrink (dead code, tests or
   comments that describe it).
3. **Round 1 items 1 to 7 and the notice gate** still hold after the
   rebase onto main (pins, every stop of the instance ends commands,
   later swaps, wire compatibility).
4. **Census:** a verdict per unit and envelope in the overlay.

Say whether anything you raise is a new kind of fault or a narrower form
of an earlier one.

## Fixed: do not re-argue

- Paul's ruling that a deploy does not cut off sessions or runs.
- Paul's option 3 (no delayed shrink; headroom until the next overlap or
  cold start).
- User-facing strings and docs wording: approved by Paul in copy review.
- #2090 parts 2 (a release waits for a run) and 3 (an agent restart ends
  all commands).

## Severity and output

As in the round 1 brief: P1 blocks merge; P2 is fixed without reopening;
P3 goes on a follow-up list. Each finding gives the evidence (file:line,
verified), the failure scenario, a fix and its fault family. End with
exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the
full test suites (targeted `go test -run` is fine; leave GOCACHE at its
default; scratch only under $TMPDIR, never /tmp or /var/tmp).
