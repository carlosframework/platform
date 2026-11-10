# Review brief: branch health-check-no-redirects-845 census, round 1 of 3

Repo carlos/platform, branch `health-check-no-redirects-845`, the commit
that adds this brief (`git log -1 -- docs/superpowers/reviews/CODEX-REVIEW-BRIEF-health-check-845-census.md`).
Under review: the diff `origin/main...HEAD`, and the census card
`docs/superpowers/notes/census-proposal-health-check-no-redirects-845.md`.
Authorities: AGENTS.md, "The census" and "Getting a change approved".

You are an independent reviewer. Read the card, then every changed
function in the re-pinned envelopes and what it reaches.

## Fixed: do not re-argue

- The behaviour change itself (discussion #845): health probes stop at a
  redirect and send X-Forwarded-Proto: https; reasonWord ignores paths and
  dotted names. A correctness review already ran (two rounds, clean).

## What to check

1. The card re-pins three envelopes and changes no unit: `.`
   (ship_check_probe.go: runRootfsCheckProbe, checkProbeGet),
   `internal/activator` (backend_exec.go: waitHealthy, healthClient,
   probeHealth; backend_unit.go: waitHealthyAddr), `internal/rollout`
   (events.go: reasonWord, pathName, dottedName). For each envelope, give
   a verdict: does the change let root open, run, query or follow
   anything it did not before from a path or input a tenant, an app or a
   box agent can create, write or name, or weaken a check, refusal,
   validation, argument or environment root relies on? Note in
   particular: the probes now do NOT follow a redirect an app answers
   with (fewer follows than before), and add one fixed request header.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for
  another round.

## Output

A verdict per envelope (approve or reject, citing the lines read), then
findings ranked P1, P2, P3, each with file:line, failure scenario and fix.
End with exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
