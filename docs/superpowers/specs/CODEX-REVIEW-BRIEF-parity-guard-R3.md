# Review brief: spec "CLI and console parity: the stock and its guard", round 3 of 3 (the last)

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
1. Can the guard really enumerate ALL CLI verb paths and ALL console routes (now from the CLI registry and the console declaration list, section A and B)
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

## Round 3 (the last)

Round 2: `CODEX-FINDINGS-parity-guard-R2.md` (NOT READY, stopping rule 2).
Paul ruled after it: a command registry the CLI dispatches from, and one
console route declaration list production registers from, with
static/runtime equality across configurations; the registry carries what
the slice-4 MCP connector will need; the registry may land with an adapter
so dispatchers move incrementally, if the guard is complete at each step.
Rev 3 marks its changes **(codex R2-N)**. Also check census and the
migration plan (steps 0-7) for reviewability and completeness at each step.

First one line per round-2 finding (R2-1..R2-4, and the census/docsite
closing note): resolved, partly, or not. Then say for each recurring family
(CLI enumeration, console enumeration, capability granularity) whether it
is now closed. Then new findings with their fault family.

If NOT READY: say whether the P1s share one cause, and whether refusing the
case up front or cutting scope would remove them (name the cut).
