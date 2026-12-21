# Review brief: pq-cert-keys whole branch, round 1 of 3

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

## Deferred minor findings and controller rulings (from the per-task reviews)

- | T2 → T3 | T2 edits edge.go:6211 (pass exactFor); T3 moves 6160-6271 incl. that line | order matters: T3 moves T2's edited line; line numbers shift after T2. Ruling below. |
- Ruling: T2's edge.go edit is made at its current line; T3 implementers locate the block by content (the `m := &autocert.Manager{` literal through `tlsCfg.GetCertificate = getCert`), not by line number — line numbers drift after T1/T2 — costs a re-locate if wrong.
- Ruling: Go commands run with `. .amadan/go-toolchain.sh` and the sandbox off when Go reports read-only FS — AGENTS.md + plan Global Constraints — costs nothing.
- Ruling: no T1 change — T2's selection layer (SupportsCertificate fast path, exact fallback) and the spec's stated wildcard-only boundary cover it — costs a T2 test gap if wrong; T2 reviewer told.
- Ruling: keep certCache as the brief says — Get is a local read-through — cost: clarity only.
- Ruling: fix Minor 1 too: pass localCerts not certCache to exactFor — certMirror.local comment (certsync.go:544-547) says serving reads use the raw handle; plan text said certCache but spec is silent — cost if wrong: one-line revert.
- Task 2: minor (deferred): parse CPU per unsuited hello (no-memo ruling); Step 4 pattern misses TestImportUnderAWildcardThroughTheWholeChain; future-wildcard test edits w.certs directly.
- Ruling (T3 interface): edgeServerTLSConfig gains a localCerts param: (certCache, localCerts autocert.Cache, mirror *certMirror, perHostClient *acme.Client) — T2 fix round passes raw localCerts to exactFor, which the moved block needs and the plan signature lacks; explicit param beats deriving it from mirror.local (mirror is nil without a store) — cost if wrong: T4 call sites change. T4 dispatch must carry this signature.
- Task 4: minor (deferred): child exec has no deadline (use CommandContext ~60s); child failure message should hint go1.26.12+ tlsauth; comment which path the no-order-per-handshake assertion guards; get() mutates c.Leaf on served cert; Hybrid order count is aggregate.
- Task 5: minor (deferred): WalkDir does not follow symlinked dirs (none today). Follow-up: console sgIgnoredFiles has the same any-depth vendor rule.
- Task 5: minor (deferred): replaced module listing zero packages passes silently; GOOS="$ exemption any var; real-tree guard now 5-15 s (6 go lists).
- T6 review (opus): Approved, 5 Minor. Ruling: fix Minor 1 (test cost: skip go list for literal fixtures; parallel per-target lists) and comment Minor 2 now — CI time is a standing concern (#291) — cost: one small polish round.
- Task 6: minor (deferred): target tracking single-name rules only; inherited GOFLAGS passes through EnvFor (Task 5 too); duplicate Makefile message.
- Task 7: complete (commit e111dc2, reviewed by controller reading the 112-line benchmark-only diff). Ruling: controller read instead of a dispatched reviewer — test-only benchmark, no production code, every hygiene point visible in the diff — cost if wrong: final whole-branch review catches it.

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
