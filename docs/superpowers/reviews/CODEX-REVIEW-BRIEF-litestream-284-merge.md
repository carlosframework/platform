# Review brief: litestream-oom-284 merge of main, round 1 of 1

Repo carlos/platform, branch `litestream-oom-284`, tip
bfb7367bf74a865ae581f4e80213b6a10896d191 (this brief is the commit after it).
Under review: **only what changed since fa63c1ea**, the tip that passed five
Astra rounds and was MERGE-READY on 2026-10-14. Since then the branch merged
main twice (7560a5de against 16b2a0ce, 709e6d5a against 56940c87) and added
copy and census commits. `origin` is amadan.net.

Do not re-review the slice as a whole. Compare the branch's net change then
and now:

    git diff d2f58fd3...fa63c1ea -- internal/      # reviewed, against its old base
    git diff origin/main...bfb7367b -- internal/   # now, against today's main
    git log --oneline fa63c1ea..bfb7367b

and review the difference between them, plus how the branch's code meets
what main added.

Authorities on main: AGENTS.md ("Stopping rules", "The census"), and main's
fleet alerts engine as built (`internal/console/alertengine*.go`,
`alertsignals.go`, `alertnotify.go`, `alertpages.go`, `internal/alerting`).

## Fixed: do not re-argue

- The slice's design and everything in it that is unchanged since
  fa63c1ea (five rounds; findings in the branch history).
- The census: ruling ls284 approved by Astra in round 2 at 7120ca15
  (`docs/superpowers/reviews/CODEX-REVIEW-FINDINGS-census-ls284-R2.md`).
- The copy: approved by delegation, Luna pass
  (`docs/superpowers/notes/copy-litestream-284.md`). Words are not in scope;
  a string that states something false is.

## What to check

1. **The console port.** Main replaced the alert watcher (whose mail the
   branch had extended) with the alert engine. The branch now keeps a box's
   `restarts@<unit>` rule as its own engine incident per unit, with boxes as
   members, and resolves level, copy, value text, settings
   (`alertEmitRows`) and the Rules-page noise count by kind
   (`alertRuleKind`). Does any engine path still key by the raw rule where
   it needs the kind, or by the kind where it needs the raw rule (snooze
   keys, history, `withGone`, cutover, `feedAlertsNow`, the rule-save
   handler)? Can a restarts incident fail to clear or close?
2. **`internal/metrics/alert.go` Evaluate.** main's `disk_eta` and
   `engine_silent` sit beside the per-unit restarts block. Note that main's
   engine_silent deletes its key on disarm while restarts keeps a quiet key;
   is that a problem for the engine (which reads box objects, not the old
   watcher's alert_seen)?
3. **`internal/host/metrics_loop.go`.** `alertTick` now takes both the
   restart readings and main's disk trend and engine beat. The startup tick
   passes `beat` and a nil trend. Check it cannot clear a restored
   `engine_silent` fire or add a bogus forecast point.
4. **`internal/host/alertsink.go`.** Box rule text is looked up by kind
   (`alertRuleKind`), and `alertRuleName` names a per-unit rule as
   "Restart loop (<unit>)". Check the SNS subject stays ASCII and under 100
   characters for a long unit name, or that main's existing truncation
   covers it.
5. **The root gate** (`restartWatchFile`, from census round 1). Does it
   change alert behaviour for a non-root agent?
6. Anything the merge dropped from either side.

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
raise a P2 to P1 to keep the review open. This review has one round, with
at most one fix round after it.

## Output

Findings ranked P1, P2, P3. Each gives the section, the problem, the
evidence (file:line, verified), the failure scenario, a concrete fix and
the invariant or trust boundary it breaks (that is its fault family). End
with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
