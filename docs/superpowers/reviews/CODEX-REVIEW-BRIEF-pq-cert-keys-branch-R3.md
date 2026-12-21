# Review brief: pq-cert-keys whole branch, round 3 of 3

Repo carlos/platform, branch `pq-cert-keys`, commit named in your prompt.
Under review: the diff `08386e72d..<tip>` (merge-base with main to tip).
Authorities: the spec `docs/superpowers/specs/2026-12-21-pq-cert-keys-design.md`
and the plan `docs/superpowers/plans/2026-12-21-pq-cert-keys.md`, both approved
by Paul on 2026-12-21 and carried on this branch (review against them).

You are an independent reviewer. Read the diff, then the code it names, and
check every claim against that code. Production code changes are in
`internal/edge/{wildcard.go,wildcardfit.go,edgetls.go,edge.go,precert.go}`,
`internal/sourceguardtest/sourceguardtest.go` and `Makefile`; the rest is tests,
fixtures, census files and docs.

## Fixed: do not re-argue

- Approach A (spec status line): wildcard and new DNS-01 account keys P-384
  now; per-host and pre-issued exact names stay P-256 until upstream autocert
  (golang/go#83663) lands.
- Spec §1 selection ruling (after spec round 3): wildcard only if usable and
  `SupportsCertificate` accepts it; else the first existing exact entry the
  hello accepts (`<host>`, then `<host>+rsa`); never order; else the wildcard.
- Spec §2 ruling (after spec round 2): the guard covers source plus the
  effective built-in GODEBUG for the six shipped targets with GOWORK=off;
  run-time overrides (process env, host.env, devbox env, decoded TLS config)
  are operator territory.
- Plan round 2 ruling: no memo or cache in `exactFor`.
- Task 2 was already reviewed by Astra (findings
  `docs/superpowers/reviews/CODEX-FINDINGS-pq-cert-keys-task2.md`, fixed).
- The census is reviewed separately (`REVIEW-BRIEF-pq-cert-keys-CENSUS.md`).
- Report only mechanisms that fail to honour these.

## What to check

1. Correctness and safety of certificate selection end to end: no path orders
   from a handshake that did not before; ALPN-01 and import precedence intact;
   no cross-name certificate served; client-controlled SNI cannot reach other
   cache keys.
2. The key-curve change: wildcard and new account keys P-384, stored keys kept,
   pre-issue P-256; renewal behaviour of an existing P-256 wildcard (does it
   re-key to P-384 at renewal, and is anything served in between wrong?).
3. The guards (`internal/edge/tlskex_guard_test.go`): false negatives first. Can
   shipped code set `CurvePreferences`, cap `MaxVersion` below TLS 1.3, or carry
   a TLS GODEBUG default on any shipped target and still pass? Do they fail
   closed on tool errors?
4. The end-to-end tests (`edgetls_e2e_test.go`) prove what spec §3 claims,
   through the real `edgeServerTLSConfig` chain.
5. The refactor (`edgeServerTLSConfig`) is behaviour-preserving.
6. CI cost and flakiness of the new tests on hosted CI (go1.26.12, race on).
7. The deferred minor findings below: say which, if any, must be fixed before
   merge.

- Paul's rulings after round 2 (stopping rule 2), recorded in
  `docs/superpowers/reviews/pq-cert-keys-branch-R2-rulings.md`: one covered-name
  selection function for both layers; repository GODEBUG and non-exact GOWORK
  refused up front, no shell parsing; the handshake ACME transport rejects every
  request. Report only mechanisms that fail to honour these. The Makefile
  release recipes were rewritten to meet the exact-prefix ruling (GOOS, GOARCH
  and GOTOOLCHAIN now reach `go build` as exported target variables): check that
  the built artefacts' target, toolchain and flags are unchanged.

## Round 3

Earlier rounds: `CODEX-FINDINGS-pq-cert-keys-branch-R1.md`,
`CODEX-FINDINGS-pq-cert-keys-branch-R2.md` (both in docs/superpowers/reviews/).
Fix waves: `pq-cert-keys-fix-wave-R1-report.md` (commits `1339abed9..bd26a7f6e`)
and `pq-cert-keys-fix-wave-R2-report.md` (commits `71a370970..<tip>`). Verify,
do not trust.

First give one line per P1 and P2 from round 2: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings in the round-2 fix diff. The verdict covers
everything outstanding, earlier rounds included.

## Census re-verdict (separate output section)

The fix wave changed `internal/edge` production code again; the seal moved to
`771cce1f…`. Your earlier verdicts: `CODEX-FINDINGS-pq-cert-keys-CENSUS.md` and the
census section of `CODEX-FINDINGS-pq-cert-keys-branch-R2.md`. Re-judge the card
`docs/superpowers/notes/census-proposal-pq-cert-keys.md` and the record-write
layer at this tip. Output a verdict table and one line: CENSUS APPROVED or
CENSUS REJECTED.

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

In round 3, a NOT READY also says whether the P1s share one cause, and
whether refusing the case up front or cutting the feature would remove
them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
