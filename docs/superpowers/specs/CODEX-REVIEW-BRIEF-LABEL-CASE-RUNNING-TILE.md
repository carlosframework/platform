# Review brief: branch label-case-running-tile, round 1 of 3

Repo carlos/platform, branch `label-case-running-tile`, commit named in
the reviewer's prompt.
Under review: the diff `origin/main...HEAD` (merge base with main).
Authorities: `docs/superpowers/specs/2026-10-25-region-labels-design.md`
§3 and §4 (region labels, merged b1d00ca7);
`docs/superpowers/notes/console-remote-instances.md` and
`internal/console/remoteinstances.go` (instances on other boxes, merged
93425891). Do not review against unmerged branches; if this work needs
one, say so as a P1 and stop.

You are an independent reviewer. Read the diff, then the code it touches,
and check every claim against that code.

## The change

Two fixes Paul asked for on 2026-10-26.

1. **Region label case.** `regionlabel.ForCode` now renders
   `<place> (<CODE>)`: "London (UK)", not "London (uk)". `Label.Code`
   and every value field keep the lower-case code (`--region uk`, JSON
   `region`, `from`, `to`, stored data). The rest of the diff is test
   expectations, comments, `docs/site/cli.md` and copy records updated
   to match. A code with no known place still renders as the bare
   lower-case code (spec §3.1 table, last row).
2. **The overview's Running tile showed "?" for an app whose instances
   are all on other boxes.** Root cause: `appResourceMetrics`
   (`internal/console/server.go`) skips every remote row, so with no
   local instance it asks `ownerAppMetricsFrom` for no hosts, which
   returns `nil, nil`. `assembleOverview` read any nil metrics as a
   failed sweep (`MetricsUnavailable`), and the template and
   `healthVerdict` turn that into "?", "no data right now" and "Can't
   tell right now". The per-row counts were already right: remote rows
   count from `RouteView.boxAwake`, set only from the one report
   `appFacts.host` accepts. The fix: `MetricsUnavailable` is now true
   only when metrics are nil AND the account has an instance on the
   console's own box. A new `ResourcesUnavailable` (metrics nil) keeps
   the Resources tile's wording exactly as before.

## Fixed: do not re-argue

- Paul's ruling (2026-10-26): the bracketed code is upper case; the code
  as a value stays lower case. Recorded in
  `docs/superpowers/plans/LUNA-COPY-REVIEW-REGION-LABELS-{1,2}.md`. No
  new copy pass is needed for the case alone.
- Remote metrics stay cut (console-remote-instances round 6): no remote
  CPU, memory or graph sample may reach any page. The Resources tile is
  out of scope.
- The tenant rule for remote facts: only through `remoteFacts` /
  `appFacts.host` (record plus a report entry naming the same account
  and app, generated after the record's creation).

## What to check

1. Does any remote row's awake or asleep state reach the Running tile or
   the verdict from anything other than the report `appFacts.host`
   accepted? In particular: another account's report for the same host,
   a report naming no tenant, a report older than the record, and a
   same-named app in another account (Assemble groups by app name).
2. Is "?" still shown wherever state is genuinely unknown: a failed sweep
   with any local instance, every remote instance unknown, an incomplete
   box-report read?
3. Does the change let any remote metrics sample (CPU, memory, sparkline)
   onto any page? The Resources tile must render as before for every
   case.
4. Region labels: is any value (a flag the CLI prints for the user to
   type, a JSON code field, a stored region, a comparison) now upper
   case? Is there a label built outside `regionlabel.ForCode` that still
   renders a lower-case bracketed code?
5. Tests: do `internal/console/runningtile_test.go`'s tests fail without
   the fix and exercise the two-box path through real wiring?

## Census approval (AGENTS.md, "The census: an approval, not a decision")

You are also the census reviewer for this branch. The card is
`docs/superpowers/notes/census-proposal-label-case-running-tile.md`.
Give a verdict, approve or escalate, for the one unit on it and for each
re-pinned envelope (`.`, `internal/console`, `internal/console/templates`,
`internal/dbdoor`, `internal/regionlabel`), citing the lines you read.
Escalate if the change lets root open, run, query or follow anything it
did not before from a path or input a tenant, an app or a box agent can
create, write or name; if it weakens a check, refusal, validation,
argument or environment the basis relies on; or if the diff cannot
settle either. Otherwise approve.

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

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
