# Review brief: branch audit-govulncheck, round 1 of 3

Repo carlos/platform, branch `audit-govulncheck`, commit 4b961a7b9bee11f61fdb79fdcd1835c82c665cc4.
Under review: the diff `origin/main...4b961a7b9bee11f61fdb79fdcd1835c82c665cc4` (base c4b44c34).
Authorities: AGENTS.md on main ("Build & test", "Stopping rules"),
.amadan/README.md. Context: amadan #1123 batch 2. Outside the census
(scripts/, gate config).

## What to check

1. `scripts/govulncheck-gate`: does it fail on every called finding not
   excepted, on an expired exception and on a stale one, and refuse input
   that is not a symbol-level govulncheck JSON scan? Can a broken or empty
   scan ever pass (network down, db unreachable, wrong mode, crash midway,
   truncated JSON)?
2. The Makefile target: both modules scanned; exit statuses preserved
   through the temp dir and cleanup (dash); pinned version; default caches.
3. `.amadan/govulncheck-exceptions.tsv`: GO-2026-6859 under the 1.26.10 pin
   (read .amadan/go-toolchain.sh); expiry and reason sensible.
4. Scope: linux only on the runner's arch; is leaving darwin/windows out
   acceptable for a first version (the CLI ships for them)?
5. README and AGENTS.md text matches the scripts.
6. Tests: would each fail against a checker that got that case wrong?

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Follow-up list only.

## Output

Findings ranked P1, P2, P3 with file:line, failure scenario and fix. End
with exactly one verdict: READY, READY AFTER FIXES, or NOT READY. Do not
edit files, spawn reviewers or run full suites.
