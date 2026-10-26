# Review brief: branch alias-wake-338, round 3 of 3 (final)

Repo carlos/platform, branch `alias-wake-338`, commit 4d364319244579efca26f3ca3e8c86bda578b0d7.
Under review: the diff `d3c5601be33f99fb64f293dc6d308b9301567c08..4d364319244579efca26f3ca3e8c86bda578b0d7` (`git diff origin/main...HEAD`),
especially the round-2 fixes `76af20e0274f925ee521e1d7667eec388eed024b..4d364319244579efca26f3ca3e8c86bda578b0d7`.
Authorities and fixed points: as in round 1,
docs/superpowers/reviews/CODEX-REVIEW-BRIEF-alias-wake-338.md; its
"Fixed", "What to check" and "Census" sections apply unchanged.

## Round 3

Earlier rounds: docs/superpowers/reviews/CODEX-FINDINGS-alias-wake-338.md
(round 1) and CODEX-FINDINGS-alias-wake-338-R2.md (round 2: NOT READY,
P1 inherited prefixes escape the door's app scope; P2 attached hostnames
miss platform-alias asset resolution, carried from round 1).

Round 2's two findings were answered by cuts, as stopping rule 2 offers,
not by more resolution: a platform alias keeps only its own prefix map
(never the instance's), and a hostname attached to a platform alias is
refused an asset block. Both restore what main does today for those
cases. Do not ask for the cut features back; judge whether the cuts
close the findings and whether they break anything.

First give one line per P1 and P2 from rounds 1 and 2: resolved, partly,
or not. Carry every unresolved finding forward, then add new findings.
Census: verdicts for every unit on
docs/superpowers/notes/census-proposal-alias-wake-338.md.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open. Name each finding's fault
family.

## Output

The disposition table, census verdicts, then findings P1, P2, P3, each
with evidence (file:line, verified), scenario and fix. End with exactly
one verdict: READY, READY AFTER FIXES, or NOT READY. This is round 3: a
NOT READY also says whether the P1s share one cause, and whether
refusing the case up front or cutting the feature would remove them.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
