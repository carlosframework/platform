# Review brief: branch retire-join-units-on-adopt (census + whole branch), round 1 of 3

Repo carlos/platform, branch `retire-join-units-on-adopt`, commit named in
the prompt that hands you this brief.
Under review: the diff `origin/main...HEAD` (merge base 6c4dccc3).
Authorities, all MERGED on main: AGENTS.md ("Stopping rules", "The census:
the reviewer decides"); `internal/host/retiredunits.go` and its bootstrap
call (region HA P1a, fd93024a); `internal/host/systemunits.go`
(`ensureSystemUnits`, spec §7 "second belt"); `internal/host/systemapply.go`
`installUnits` (the apply's own retirement of units the replaced build
shipped). Do not review against unmerged branches; if this work needs one,
say so as a P1 and stop.

You are an independent reviewer. Read the diff, then the code it names,
and check every claim against that code.

## What the change is

Region HA 2b installed `carlos-system-join.path` (watching
`/data/system-join-requested`) and `carlos-system-join.service` (root
oneshot `carlos system join`). P1a deleted both and the verb, and added
`retireUnits`, which only bootstrap runs. `system apply` retires units only
when the build it replaces (`carlos.prev`) shipped them. A box that left
the join-era build by another road (a hand roll with
update-platform-binary.sh, which only installs units, or a self-hosted
box) keeps the units until a re-bootstrap. The branch makes the hourly
root adopt pass (`ensureSystemUnits`) retire the same exact-named list,
under the apply lock, before its already-armed early return. `retireUnits`
is split into a wrapper and `retireUnitsIn(unitDir, units, systemctl)` so
the adopt pass can pass its own systemctl seam. Discussion #454.

## Part A: the census card

Card: `docs/superpowers/notes/census-proposal-retire-join-units-on-adopt.md`;
claims: `docs/superpowers/notes/census-retire-join-units-on-adopt-claims.md`;
overlay: `internal/provision/testdata/plan14-root-reads-retire-join-units-on-adopt.tsv`.
Give APPROVE or REJECT for every unit and every re-pinned envelope on the
card (`ensureSystemUnits` body, `retireUnitsIn` new, `retireUnits` quiet,
envelope `internal/host`), citing the lines you read. Reject, as a finding,
if the change lets root open, run, query or follow anything it did not
before from a path or input a tenant, an app or a box agent can create,
write or name; if it weakens a check, refusal, validation, argument or
environment root relies on; if a new disposition is wrong for the unit's
reads; if the quiet unit's reads moved somewhere the card does not show;
or if the diff cannot settle any of these.

## Part B: what to check in the branch

1. Exactness: only names in the compiled-in `retiredUnits` list are ever
   disabled or removed. No pattern can match a unit this build ships or a
   tenant's unit (`carlos-instance*@`, app units). The Globs only find
   links named exactly after a retired unit. Removal never follows a link.
2. The adopt pass on a real (fully armed) box actually reaches the retire
   call; an armed box with nothing to retire makes no extra systemctl call.
3. Concurrency with `carlos system apply`: retirement only happens under
   the apply's lock; a held lock retires nothing.
4. Failure: a failed `disable --now` leaves the unit on disk for the next
   pass and does not stop the arming; nothing here can make the adopt pass
   fatal or stop it converging releases.
5. Bootstrap behaviour is unchanged: `retireUnits` still uses the live
   systemctl only for root "/", and staging-tree bootstraps (system
   apply's stagePlan) still only remove files.
6. Tests (`internal/host/systemunits_test.go`, the three new
   `TestEnsureSystemUnits*Retire*` / `*Retired*` tests): do they fail
   without the change and pin the behaviour above?
7. Cross-compile: `internal/host` links into the CLI on darwin and
   windows; nothing new is Linux-only.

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

First the census verdict table (Part A): unit, change, APPROVE or REJECT,
lines read. Then findings ranked P1, P2, P3. Each gives the section or
task, the problem, the evidence (file:line, verified), the failure
scenario, a concrete fix and the invariant or trust boundary it breaks
(that is its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
