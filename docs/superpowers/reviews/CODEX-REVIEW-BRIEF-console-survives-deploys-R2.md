# Review brief: console sessions and runs survive deploys (#2090), round 2 of 3

Repo carlos/platform, branch `console-survives-deploys`, the commit named
in your prompt. Under review: the whole diff
`origin/main...console-survives-deploys` (base 4885615f3), with the round 1
fix commit (`13937901c`, on top of 44b4f94c4) checked closely.
Authorities: discussion #2090; AGENTS.md (including "Stopping rules");
the round 1 brief `CODEX-REVIEW-BRIEF-console-survives-deploys.md` (the
change, its scope, items 1 to 7 and severity rules all still apply).

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim against that code.

## Round 1 findings and what was done

Astra (NOT READY, 2 P1, 2 P2) and Fable (NOT READY, 1 P1, 3 P2):

- P1 (both): two new `time.Sleep` calls in tests broke the code-health
  gate. Replaced with `askedStop(h)`, which waits on the hold's asked
  state. `CODEHEALTH_GATE=1 go test ./internal/codehealth -run '^TestCodeHealth$'`
  passes.
- P1 (Astra) / P2 (Fable): memory. After the overlap, `leaveSet` restored
  the instance's parent cgroup to the new generation's tier alone, so a
  command still on an older, larger generation could be squeezed.
  Now: `supersedeCmdsLocked` records the retiring tier on each surviving
  hold (`cmdHold.keptTier`); `restoreTierLocked` is the larger of the
  current tier and the kept tier of any hold on another generation;
  `leaveSet` restores to it and remembers a restore above the current tier
  as `ops.heldTier`; `retryParentRestoreLocked` shrinks the parent once
  those holds are proven settled; the overlap raise passes
  `MaxLimit(incumbent tier, restoreTierLocked)` as the incumbent's share.
  (`opset.go`, `swap.go`, `cmd.go`.)
- P2 (Astra): the notice could arrive before the session's Started frame
  or after its End, and the run's line after its end line. Now a
  `supersedeGate` (`internal/host/supersede.go`) holds an early notice
  until start and drops one after end; both workers use it.
- P2 (Astra): pin tests called `persistGenerations` themselves, hiding the
  production republication. They now read the file the code wrote.
- P2 (Fable): a restart or config change gave kept == live and a notice
  naming the same build twice. Separate wording now ("keeps running as it
  started"; `sessionRestartedMsg`, and the kept == live branch of both log
  lines).
- P2 (Fable): missing tests. Added `TestCommandsThroughTwoSwitches`
  (release then restart, an asked hold gets no notice, generation 1 stays
  pinned) and `TestResidentLeaseLossKillsARunOnAnOlderGeneration`.
- P3s (both): stale comments, the callback's goroutine now counted in
  `a.background`, no notice with an empty build or for an asked hold, the
  docs name what still ends a session.

The census was re-proposed for the 7 changed units (now including
`opset.go` `leaveSet` and `retryParentRestoreLocked`).

## What to check this round

1. **The memory fix (newly changed termination/memory behaviour).** Can the
   parent tier ever drop below what a surviving command was admitted with,
   through any order of: overlap raise, `leaveSet`, a failed or retried
   restore, a second swap, a hold swap, the command settling, a failed
   Stop that the sweep retries? Can `heldTier` stick (parent never shrunk
   after the old commands settle), or shrink while one is unproven? Does
   any path hand root's `/parent` a tier it would refuse?
2. **The notice gate.** Exactly one notice per hold; never before Started,
   never after End, never after the run's end line; no deadlock between
   `sendMu`, the gate's lock, `h.mu` and `a.mu`; no leaked goroutine at
   Shutdown.
3. **Round 1 items 1 to 7** still hold after the fixes (pins, every stop of
   the instance ends the commands, later swaps, wire compatibility).
4. **Census:** a verdict per unit and envelope in the overlay.
5. **Tests:** do the new and changed tests prove the fixes, and would they
   fail without them?

Do not re-raise a round 1 finding as fixed-but-different unless the fix is
wrong; say whether anything you raise is a new kind of fault or a narrower
form of a round 1 one.

## Fixed: do not re-argue

- Paul's ruling that a deploy does not cut off sessions or runs.
- User-facing strings and docs wording: in Paul's copy review.
- #2090 parts 2 (release waits for a run) and 3 (agent restart ends all).

## Severity and output

As in the round 1 brief: P1 blocks merge; P2 is fixed without reopening;
P3 goes on a follow-up list. Each finding gives the evidence (file:line,
verified), the failure scenario, a fix and its fault family. End with
exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn reviewers or subagents. Do not run the
full test suites (targeted `go test -run` is fine; leave GOCACHE at its
default; scratch only under $TMPDIR, never /tmp).
