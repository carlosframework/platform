# Review brief: DPA acceptance (slice 1) branch, round 2 of 3 (scoped to the fix wave)

Repo carlos/platform, branch `dpa-and-retention`, commit 9490007c.
Under review: the diff `edaed836..b65435b8` (merge base with main to tip),
excluding `docs/superpowers/specs/`, `docs/superpowers/reviews/` and
`docs/superpowers/plans/` except the copy deck
`docs/superpowers/plans/2026-11-25-dpa-acceptance-copy.md`.
Authorities: the spec `docs/superpowers/specs/2026-11-25-dpa-and-retention-design.md`
rev 5 (§3.1 to §3.7 only; later sections are later slices) and the plan
`docs/superpowers/plans/2026-11-25-dpa-acceptance.md`, both on this branch
and reviewed (spec through four Astra rounds, closed by Paul). AGENTS.md.

You are an independent reviewer. Read the plan, the spec sections, then the
code, and check every claim against the code.

## Fixed: do not re-argue

- Paul's rulings in the spec's review history and §1: no approval step;
  owner-only acceptance; letterhead as operator data; the agreement text is
  fetched once, must already be canonical, and is stored byte for byte.
- Approved copy: every user-facing string is in the copy deck, approved by
  Paul. Report only a string that differs from its deck row, or a
  user-facing string that is not in the deck.
- Controller rulings and deferred minors from the per-task reviews:
  `docs/superpowers/reviews/dpa-acceptance-deferred.md`. Some deferred
  items have since been fixed; say which are still open, and which of the
  open ones should be fixed before merge.

## What to check

1. Security boundaries, end to end across tasks: the operator fetch
   (`internal/console/legalfetch.go`, `oplegal.go`) as an SSRF boundary; the
   agreement body rendered unescaped into account settings
   (`dpapane.go`, `templates/account_settings.html`) as an XSS boundary,
   checked by `canonicalAgreement`; the SVG logo check; gate order on every
   new route (customer: session → CSRF → owner → allowWrite →
   requireFreshAuth; operator: operatorOnly first, as alertOperatorForm).
2. What was accepted is what is recorded: the id/digest/letterhead binding
   through step-up replay, the record page reading the acceptance's own ids,
   `dpaInForce`/`dpaPending` (`dpainforce.go`).
3. Account deletion paths end the live acceptance (`ownership.go`,
   `store.go` ReapAccount).
4. Census, parity and route lists edited by these tasks: additive, and
   nothing weakened.
5. Anything that would fail CI (the full console package was never run
   locally, by design; CI runs it).

## Round 2: scoped

Round 1: `docs/superpowers/reviews/CODEX-FINDINGS-dpa-acceptance-branch.md`
(NOT READY: P1 code-health ratchet; P1 acceptance after account deletion;
P1 concurrent first publications; P2 two "newest" orders; P2 pane lacks
processor, link and summary; P2 unique errors by message text; P2 rate-limit
copy). The fix wave is `57605869..9490007c`; the fixer's report is
`.superpowers/sdd/2026-11-25-dpa-acceptance/branch-fix-report.md` (git-ignored
scratch; read it from the worktree path).

Controller rulings in the fix wave, fixed scope: document ID is the single
"newest" order; the pane shows the processor with the approved record strings
(DPA-C35..C37) and the version link (DPA-C23) and the operator's summary; the
rate-limit sentence is "Too many requests. Wait a minute and try again."
(DPA-C98, pending Paul's copy approval); acceptance checks account, ownership,
document and letterhead inside its transaction because foreign keys are off.

First give one line per round 1 P1 and P2: resolved, partly, or not. Then
inspect the fix diff for new problems it introduced. Also judge two things the
fixer flagged: moving `accountSettingsPage` into dpapane.go to get server.go
under its code-health allowance (is that a fair move or gaming the ratchet?),
and the new hidden `mode` field guarding stale baseline submissions. Do not
re-review code the fix did not touch. Run `make code-health` if you can.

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

Findings ranked P1, P2, P3. Each gives the area, the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks (its fault family). Then the deferred
list triage. End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another
  round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites (the console package takes over
30 minutes); a targeted `go test ./internal/console -run '<name>' -count=1`
is fine for a specific doubt.
