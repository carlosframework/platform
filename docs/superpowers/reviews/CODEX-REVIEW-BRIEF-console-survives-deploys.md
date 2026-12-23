# Review brief: console sessions and runs survive deploys (#2090), round 1 of 3

Repo carlos/platform, branch `console-survives-deploys`, the commit named
in your prompt. Under review: the diff `origin/main...console-survives-deploys`
(base 4885615f3).
Authorities: discussion #2090 (the issue and its design); AGENTS.md;
`internal/activator/cmd.go`, `swap.go`, `generations_file.go` as on main.

You are an independent reviewer. Read the diff, then the code it reaches,
and check every claim against that code.

## The change

Until now an overlap swap's switch (`swapOverlap`, step 5) stopped every
run and interactive session admitted against the retiring generation
(`interruptCmdsLocked`, merge ruling M2). Paul (CARLOS owner, 2026-12-22)
asked that a deploy no longer cut off console sessions: like a one-off
dyno, an open command keeps the build it started on until it ends, and the
deploy does not wait for it. The switch now calls `supersedeCmdsLocked`,
which stops nothing and calls the hold's new `CmdSpec.OnSuperseded(kept,
live)` once, on a goroutine. The box's session worker sends one Status
frame (`superseded`, with both builds) and logs one member event; the runs
worker logs one member event; the CLI prints one line in the raw terminal.

Out of scope, by design (#2090 parts 2 and 3): a rootfs release command
still waits for an open `carlos run` (they share the cmd unit), and an
agent restart still ends every command (`BindsTo=carlos-edge.service`).

## Fixed: do not re-argue

- Paul's ruling above reverses merge ruling M2's "a command never outlives
  the build it was started from as that build retires". Report only
  mechanisms that make survival unsafe or wrong, not the decision itself.
- User-facing strings (the CLI line, the two log lines, the docs
  paragraphs) are drafts awaiting Paul's copy review. Do not review wording.

## What to check

1. **Safety of a command outliving its generation.** With the retiring
   generation's process gone, can the surviving cmd/tty unit lose anything
   it relies on: the build's bytes (generations file pin,
   `entryGenerationsLocked`, `onProven`'s republication), its image or exe
   link (merge ruling M4, root's per-role links), its environment
   (`genEnv`, key layer), the database lease and the kill at its loss
   (`stopOneShotsAtLeaseLocked`, C7), the instance slice's memory once the
   overlap raise is undone (`leaveSet`), the fleet overlap reservation, the
   schedule write fence, held edge legs, rootfs worker handover?
2. **Every stop of the instance itself still ends them.** `beginStopLocked`
   (hibernation, Bounce, convergence, hold swap, move freeze, retire),
   lease loss, agent Shutdown, `settleCmds` before replication closes.
   Nothing may now release an entry, a lease or replication while a hold
   on an older generation is unproven.
3. **Later swaps.** A hold on generation N survives N→N+1; then N+1→N+2.
   Is anything confused by a hold whose gen is neither current nor a
   member (admission, `cmdStartInFlightLocked`, `holdBusyLocked`,
   `releaseAdmitLocked`, `switchPendingLocked`, page-cache/noteCurrent)?
   Is OnSuperseded called exactly once per hold?
4. **Races.** `supersedeCmdsLocked` reads `h.asked` under `h.mu` with
   `a.mu` held: lock order. A stop asked just after the check; the callback
   arriving after the session's End (`sessionRun.send` now refuses frames
   after End); the run's event after its end line.
5. **Wire compatibility.** `interactive.Status` gains `build`/`live` and a
   state. An older CLI, an older console hub (`interactivehub.go` forwards
   box Status frames), a newer box with an older console: nothing breaks.
6. **Census.** `docs/superpowers/notes/census-proposal-console-survives-deploys.md`
   and the overlay: give a verdict per unit and envelope as the card asks.
7. **Tests.** Do the changed tests in `internal/activator/cmd_swap_test.go`
   prove the new behaviour and still cover the sweep retry and the pin, and
   is there a gap (for example a rootfs row, or a hold swap)?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The
  census, and review of any newly changed security, root, termination
  or production-storage behaviour, still check the fix; see AGENTS.md,
  "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section or task, the problem,
the evidence (file:line, verified), the failure scenario, a concrete
fix and the invariant or trust boundary it breaks (that is its fault
family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn reviewers or subagents of your own. Do not
run the full test suites (targeted `go test -run` is fine; leave GOCACHE
at its default; scratch only under $TMPDIR, never /tmp).
