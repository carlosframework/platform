# Review brief: spec "CLI and console parity: the stock and its guard", round 2 of 3

Repo carlos/platform, branch `design-parity-guard`, commit: the commit that
adds this file. Under review:
`docs/superpowers/specs/2026-11-09-parity-guard-design.md`, seeded from
`docs/superpowers/notes/2026-11-09-parity-inventory.md`. Authorities: main's
code (main.go and the CLI dispatchers; internal/console route registration,
claim_routes.go, server.go registerRoute and the cliRoute family).

Fixed, do not re-argue: Paul's direction (parity both ways; keep the stock;
gaps closed over time, not now). The builder-check calls are the author's;
challenge them on correctness and robustness.

Check:
1. Can the guard really enumerate ALL CLI verb paths and ALL console routes
   from code (no second hand list), including config-gated route groups and
   commands dispatched into other packages? Name anything it would miss.
2. Would it fail on every kind of drift the spec promises, and not pass
   vacuously (e.g. an enumeration that silently returns nothing)?
3. Is the row model (capability rows listing exact members, statuses) sound
   and not so noisy that people rubber-stamp rows?
4. Census or other repo gates the build would trip.

Severity P1/P2/P3; end with exactly one verdict: READY, READY AFTER FIXES,
NOT READY. Do not edit files. No subagents. No full test suites.

## Round 2

Round 1: `CODEX-FINDINGS-parity-guard.md` (P1 CLI enumeration; P2 console
gated routes, exclusive route membership, status structure), all accepted.
First one line per round-1 finding: resolved, partly, or not; then new
findings with their fault family; say whether any family recurs.
