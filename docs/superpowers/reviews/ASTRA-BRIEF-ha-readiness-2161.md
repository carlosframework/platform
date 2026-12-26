# Review brief: branch ha-readiness (HA readiness report, #2161), round 1 of 3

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
  Report a ruling only if it breaks the spec or misleads the operator.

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
`docs/superpowers/notes/census-ha-readiness-2161-claims.tsv` and for the
re-pinned envelopes `internal/host`, `internal/hostfiles`,
`internal/provision` and `internal/status`. Reject if the change lets root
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
