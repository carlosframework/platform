# Review brief: branch alias-wake-338, round 2 of 3

Repo carlos/platform, branch `alias-wake-338`, commit 1eb4340ffabc6a312b874c6867f3015e8a1ff610.
Under review: the diff `d3c5601be33f99fb64f293dc6d308b9301567c08..1eb4340ffabc6a312b874c6867f3015e8a1ff610` (`git diff origin/main...HEAD`),
especially the round-1 fixes `e06f553b312a4e7f71dfb4e09443861bf13e9eb7..1eb4340ffabc6a312b874c6867f3015e8a1ff610`.
Authorities and fixed points: as in round 1,
docs/superpowers/reviews/CODEX-REVIEW-BRIEF-alias-wake-338.md (read it;
its "Fixed", "What to check" and "Census" sections apply unchanged).

## Round 2

Earlier rounds: round 1, docs/superpowers/reviews/CODEX-FINDINGS-alias-wake-338.md
(NOT READY: P1 1 non-ready sources restore the direct proxy; P1 2 an
alias's own prefix map disables the fix; P2 3 asset policy primary; P2 4
refused aliases still advertised).

First give one line per P1 and P2 from round 1: resolved, partly, or not.
Carry every unresolved or partly resolved finding forward at its current
severity, then add new findings. The verdict covers everything
outstanding, earlier rounds included.

The fix: `edge.PlatformAliasFold` (internal/edge/platformalias.go) is the
one rule, read by `Edge.Reload`, `edgesFileWriteClaims` and the asset
policy (`newAssetInputs`, `assetInputs.primary`). Census: verdicts for
every unit on docs/superpowers/notes/census-proposal-alias-wake-338.md.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open. Name each finding's fault
family (the invariant it breaks).

## Output

The round-1 disposition table, census verdicts, then findings P1, P2, P3,
each with evidence (file:line, verified), scenario and fix. End with
exactly one verdict: READY, READY AFTER FIXES, or NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
