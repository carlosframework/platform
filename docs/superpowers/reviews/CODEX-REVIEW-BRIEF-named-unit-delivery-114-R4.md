# Review brief: named-unit config delivery (#114) on current main, round 4 (Paul-approved, final)

Repo carlos/platform, branch `named-unit-delivery-114`, commit f9ad96e47ae4a22a37f567e8b9fd4b81180eb21c.
Under review: the diff `origin/main...f9ad96e47ae4a22a37f567e8b9fd4b81180eb21c`, and specifically the round-4 commit 975a38fa (`git diff 0db1966b..975a38fa`).
Authorities, rulings and deferrals: as in round 3's brief, `docs/superpowers/reviews/CODEX-REVIEW-BRIEF-named-unit-delivery-114-R3.md`, all still binding.

Paul approved one round 4 after round 3 (amadan discussion #114), **limited to verifying the round-3 fixes**. Each round-3 finding was closed by refusing the case up front. Do not open new areas of the branch that rounds 1 to 3 already passed; report only:
(a) whether each round-3 P1 and P2 (`docs/superpowers/reviews/CODEX-FINDINGS-named-unit-delivery-114-r3.md`) and census E1-E3 (`docs/superpowers/reviews/CODEX-FINDINGS-census-named-unit-delivery-114-R2.md`) is resolved, partly, or not, one line each;
(b) defects the round-4 changes themselves introduced. In particular: the new `rootstate.OpenTrustedDirFrom` / `OpenTrustedFileFrom` (`internal/rootstate/file_linux.go`), which reuse `Open`'s descend walk from a caller-held anchor: is production anchored at `/` with uid 0 so the chain is exactly `OpenTrustedFile`'s, and can any caller pass an anchor or owner that weakens it? `declaredHostRefusal` placement before either writer; `declGuard` at each mutation; the ASCII-only base grammar; the reaper's declared-host retention and its skip when declarations are unreadable or changed.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Part (a), then findings ranked P1, P2, P3, each with section, problem, evidence (file:line, verified), failure scenario, fix and fault family. End with exactly one verdict: **READY**, **READY AFTER FIXES** (no P1; listed P2s fixed without another round), or **NOT READY** (P1s listed, saying whether they share one cause and whether refusing up front or cutting the feature removes them).

Do not edit files. Do not spawn Anthropic-model reviewers or subagents. Do not run the full test suites. Leave GOCACHE unset.
