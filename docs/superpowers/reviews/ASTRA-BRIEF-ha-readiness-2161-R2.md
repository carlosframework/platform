# Review brief: branch ha-readiness (HA readiness report, #2161), round 2 of 3

Repo carlos/platform, branch `ha-readiness`. Under review: the diff
`e3aaa348b..HEAD`, plus the command, which is in the working tree and not
committed because its wording is in copy review: `system_hareadiness.go`,
`system_hareadiness_test.go`, and the changes to `system.go`,
`system_incidents.go`, `parity/` and `docs/parity.md`. The missing
`systemHAReadinessCopy` map and the docs section come with that wording: do
not report them.
Authorities, both on main: spec
`docs/superpowers/specs/2026-12-26-ha-conversion-and-moves-design.md` (§5.1,
and what it says HA must keep) and plan
`docs/superpowers/plans/2026-12-26-ha-readiness-report.md`.

You are an independent reviewer. Read the plan, then the diff, then the code
it calls, and check every claim against that code.

## Fixed: do not re-argue

- Paul approved the design and the plan on 2026-12-26. The report is
  information for a person. The conversion (slice 2) makes its own check.
- Rulings made while building:
  1. A record with an outside address reports `address` alone, not
     `always-on` as well.
  2. A heartbeat too large to send drops the readiness file names, then the
     whole readiness block, before anything else. The plan's fixed 256 KiB
     bound could not hold for 1,000 instances with every loss.
  3. Evidence that is stale, from another region or from a customer's own
     fleet contributes nothing, not even reasons. The plan would still have
     listed old losses.
  4. A service credential gets the closed door's 403, as at the other
     `apiSystemRoller` doors.
  5. When one of the platform's own box reports can't be read, no instance is
     `ready`, rather than guessing which hosts that box holds.
  6. A files folder that is itself a link or a file is named alone, without
     the two key files that would be beneath it.
  Report a ruling only if it breaks the spec or misleads the operator.

## Round 2

Round 1: `docs/superpowers/reviews/ASTRA-FINDINGS-ha-readiness-2161-R1.md`,
NOT READY: 2 P1, 7 P2, 1 P3, census rejected. All ten were answered in
7ccaeea98 and 2e25a7bf9. In short: the pass returns at once for effective uid
0 and on a fleet's box (`haReadinessArmed`); its start moved into
`startRegistryReaders`; a box's answers are kept per copy (`haCopy`) and the
console drops whatever predates the record or its last move; an unread, silent
or unplaced platform box keeps an instance from `ready`;
`activator.UnsealableSecrets` checks the three sealed files; listings go in
batches with the context checked; `Coverage.Unread` counts failed reads; an
empty channel or a bad host is `invalid`; the command reads up to 32 MiB; a
console with no bucket answers 503.

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings, in the changed code first. The verdict
covers everything outstanding.

## What to check

The plan's Review Focus:

1. The walk calls a tree clean that a restore would change. Compare
   `hostfiles.SurveyAt` with what `SyncDirAt`, `Commit` and `Restore` do, and
   `surveyInstance`'s `beside` rule with what an HA instance stores and with
   `layout.IsNestedPlatformName`: a platform file missing from that list
   would block every instance.
2. A folder with a million files, or one that hangs: one instance at a time,
   a time limit each, and the status report never held up.
3. An instance that moved region, or a box that stopped reporting: `unknown`,
   never `ready` from old evidence. Look for any path to `ready` without a
   current check from the box that serves the instance, two boxes included.
4. A record that can't be read: counted, and the answer says it is incomplete.
5. A file named with terminal escapes or an instruction: escaped, and in the
   JSON only under `untrusted`.

Also:

6. `provision.HABlockers`: a record shape HA refuses today that it misses.
   Check it against what an HA create, wake and publish refuse.
7. `heartbeatTiers`: an existing tier changed for a box with no readiness
   rows, or a box that would have reported and now doesn't.
8. The public status feed never carries a host or file name from this.
9. The console's cost: how many object reads one request makes, and whether
   anything lists a whole app prefix.

## The census

This branch changes code that root's process contains. Give a verdict,
citing the lines you read, for each unit named in
the card, `docs/superpowers/notes/census-proposal-ha-readiness-2161.md`, and
for the re-pinned envelopes it lists. Reject if the change lets root
open, run, query or follow anything it did not before from a path or input a
tenant, an app or a box agent can create, write or name; if it weakens a
check, refusal, validation, argument or environment root relies on; if a new
disposition (`legacy`, `accepted-legacy`, frozen) is wrong for the unit's
reads; or if the diff cannot settle any of these. Otherwise approve.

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

Findings ranked P1, P2, P3. Each gives the file, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (that is its fault family). Then the
census verdicts. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
