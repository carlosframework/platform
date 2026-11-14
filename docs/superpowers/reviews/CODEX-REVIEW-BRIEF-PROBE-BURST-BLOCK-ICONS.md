# Review brief: branch probe-burst-block-491, icon exclusion and census, round 2 of 3

Repo carlos/platform, branch `probe-burst-block-491`, commit 4cdfed7fe23e05d8d049bda2e6e6e641787a59a1.
Under review: commit 7065330f4 (the icon exclusion) and the census card
`docs/superpowers/notes/census-proposal-probe-burst-block.md` for the whole
branch against amadan's main (`git diff amadan/main...4cdfed7fe` touches
internal/edge, internal/edgeguard, internal/console and docs; the merge commit
4cdfed7fe only brings main in).
Authorities, merged on main: `docs/superpowers/specs/2026-10-31-probe-burst-limit-design.md`,
`docs/superpowers/specs/2026-10-24-edge-request-protection-design.md` §5.5.

Round 1 (`docs/superpowers/reviews/CODEX-FINDINGS-PROBE-BURST-BLOCK-R1.md`)
found one P2 (stale snapshot pruning a new peer), fixed in 1cc2ca0f2 with the
test added in f2e5c4e81. Give one line on it: resolved, partly or not.

## Fixed: do not re-argue

- Paul approved promotion to block and the icon exclusion (2026-11-14,
  recorded on amadan discussion #1004). Whether to exclude icons is decided;
  check only that the mechanism is right.

## What to check

1. `burstIconPath` and its call in `Edge.noteBurst` (internal/edge/guard.go):
   does it exclude only plain not-founds for favicon.ico/.png/.svg,
   favicon-*.png and apple-touch-icon*.png? Can a scanner use it to make
   catalogue probes uncounted (a hard or probe match must still count), or
   to avoid a refusal during a cool-down? Is the path it reads the one the
   catalogue matched (escaping, `//`, query, trailing slash)? Any panic on
   an empty or odd path?
2. `TestBurstIconMissesNeverCount`: does it test what it says?
3. Census: a verdict for the unit `internal/edge/guard.go` `Edge.noteBurst`
   (claim in `docs/superpowers/notes/census-claims-probe-burst-block.tsv`)
   and for each re-pinned envelope (`internal/edge`, `internal/edgeguard`),
   per AGENTS.md "The census", citing the lines read.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

## Output

Findings ranked P1, P2, P3 with evidence (file:line), failure scenario,
fix and fault family. Then the census verdicts. End with exactly one of
READY, READY AFTER FIXES, NOT READY.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
