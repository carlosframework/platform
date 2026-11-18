# Scoped check: race-helpers, after round 1 (not a review round)

Repo carlos/platform, branch `race-helpers` (tip in the prompt). Round 1
(`docs/superpowers/reviews/FINDINGS-race-helpers-R1.md`) found one P1: the
gitleaks census allowance suppressed real hex credentials. The fix is
commit d944ac57. Scope: `git show d944ac57` and `.gitleaks.toml` only.

Check:
1. The P1: resolved, partly, not. Each digest allowlist now matches the
   whole line (`regexTarget = "line"`): census tests a complete five-field
   entry; always-awake-consumers.json a .go path and a 64-hex digest; one
   chunk-boundary pattern for plan9_b8_census_test.go. Can a real
   credential still pass any of these (including the chunk-boundary
   pattern, which checks only the last line of a chunk)?
2. Every other allowlist entry: exact, anchored values only?
3. Does the file still fail closed if gitleaks' config fails to parse?

Answer each: OK, or a finding with file:line, failure scenario and fix,
marked P1 or P2. End with exactly one line: CHECK PASSED, or CHECK FAILED
with the P1s. Do not edit files, spawn reviewers or run full suites.
