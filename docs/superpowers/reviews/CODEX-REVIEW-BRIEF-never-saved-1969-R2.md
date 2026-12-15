# Review brief: saved copy for every fleet instance (#1969), design, round 2 of 3

Repo carlos/platform, branch `never-saved-start-1969`, the commit that adds
this file. Under review:
`docs/superpowers/specs/2026-12-14-never-saved-empty-start.md`.
Nothing is built yet.

You are an independent reviewer. Read the document, then the code it names,
and check every claim against that code. Look for ways to LOSE DATA, or to
break an app that works today.

## Fixed: do not re-argue

- Paul, ruling 42: let an instance that never had a saved copy start, and show
  the owner the reason when a start is refused. The bar is data safety.
- The start rule (`startrule.go`) is not changed by this design. A weakness
  it already has for instances WITH a database (for example, starting from
  the last saved copy after a failed upload) is not a finding unless this
  design makes it worse for some instance. Say which instance and how.
- The two items under "Decisions for Paul" are his. Report a wrong fact or a
  missing consequence in them, not a preference.

## Round 2

Round 1: `docs/superpowers/reviews/CODEX-FINDINGS-never-saved-1969-R1.md`. The
evidence chain is cut. Give one line per round 1 finding: gone with the cut,
still applies, or replaced by something new.

## What to check

1. The placement point in `doWakeOnce` (`internal/activator/activator.go`,
   after the start, before `retain`): is `fresh` still true to its meaning
   there? Can a placed file ever replace, shadow or out-rank real data: a
   replica that appeared, a set-aside copy, a file the app is creating at
   that moment, its `-wal`, a seed's output, a generation swap?
2. `placeEmptyDB` with the app RUNNING (rootfs and demos place before the
   start): races with the app opening, creating, deleting or renaming its
   database; uid, mode, the tenant-writable directory, the private build of
   the empty file.
3. `lease.Replicate` on it: continuity (`ProtectStart` ran while the file was
   absent), first sync, the full image, upload failure. Does a successful
   wake really leave a restorable replica? Does a failed upload now fail a
   wake that works today, and is that right?
4. Which wake paths skip step 5 or reach `awake` some other way (planned and
   pinned starts, holds, claims, workers, probes, runs, release commands), so
   that INV-S does not hold?
5. Does an existing instance with no database that was not moved always get a
   fresh wake, and so a copy? Are there rows today's rule lets start empty
   where placing a copy turns a later correct refusal into a start over lost
   data? In particular an unlabelled row on a fleet of two or more boxes.
6. Decision 1(a): opening an instance once without a visitor. What breaks
   (missing config or release, wake slots, admission, holds, seeds, idle
   stop, a loop on failure, two boxes carrying one unlabelled row)?
7. Does shipping `--stateless` really bring a refused instance back, given
   the refusal comes from `Restore`? Name the path.
8. The owner-visible reason modelled on `ConfigRefusal`: caps, staleness,
   copies, joins by hostname.

## Severity

- **P1**: unsafe (data can be lost that would not be lost today), breaks a
  common app, or would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish.

A P1 states its failure scenario step by step and the evidence (file:line).
Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the invariant
it breaks. End with exactly one verdict: **READY**, **READY AFTER FIXES** or
**NOT READY** with the P1s listed.

Do not edit files. Do not spawn subagents. Do not run test suites.
