# CLI and console parity: the stock and its guard (slice 3)

Status: rev 3.1, 2026-11-09. Astra round 1:
`CODEX-FINDINGS-parity-guard.md` (all accepted, **(codex N)**); round 2:
`CODEX-FINDINGS-parity-guard-R2.md` (all accepted, **(codex R2-N)**); round
3, the last: `CODEX-FINDINGS-parity-guard-R3.md` (NOT READY: one P1, the CLI
registry's missing argument model). Paul chose the cut Astra named: this
slice lands the stock, the generated page and the console guard; the CLI
command registry, with an argument model, moves to slice 4 (MCP connector).
Round-3 P2s that apply to the kept scope are applied, marked
**(codex R3-N)**; R3-1 to R3-3 are removed by the cut. No further review
round. Slice 3 of "agent-first onboarding and console parity".

## Why

Paul (2026-11-08/09): "everything that the CLI can do, the console can do",
both directions; "We don't need to do all of this at once. Keeping the stock
is the most important part." The first stock-take
(`docs/superpowers/notes/2026-11-09-parity-inventory.md`, from main
04dc1dc0) found 118 customer-facing CLI rows: 42 with a console
equivalent, 9 partial, 52 gaps, 15 rightly CLI-only; plus 10 console actions
the CLI lacks and 18 console-only by design; and box-local and operator rows
listed apart.

## What

1. **The stock:** one checked-in table, `parity/parity.tsv` (or the
   builder's choice of a simple line-based format), one row per capability:
   CLI command (as typed, e.g. `carlos secrets set`), console action (the
   browser route and a few words, e.g. `POST /a/{sqid}/apps/{app}/settings/env`),
   status, and a note. Status is exactly one of:
   - `both` (each side names its counterpart),
   - `partial` (both exist but one does less; note says what),
   - `gap` (one side missing; note names the work package),
   - `cli-only` / `console-only` (by design; note gives the one-line reason),
   - `box-local` / `operator` (outside customer parity; listed so the guard
     sees them).
   A column is reserved for the MCP tool (slice 4), empty for now.
2. **The guard:** Go tests that fail when the table and the code disagree:
   - console: a route the console registers has no row (except the
     `/api/cli/*` doors, the CLI's own API), or a row names a route the
     console does not declare; routes come from the declaration list
     production registers from (B), checked for equality with what is
     registered under every configuration;
   - CLI: the table's structure, and every top-level command main.go
     dispatches has a row (C5). Full verb-path enumeration is not in this
     slice (see Non-goals);
   - any row whose status, members or note break the rules (C3, C4).
   The failure message says exactly which row to add or fix.
3. **A readable view:** `docs/parity.md`, generated from the table
   (`make parity-doc`), grouped by area, with counts per status at the top;
   the test fails if it is stale. This is where Paul and agents look.
4. **Work packages as tracking:** one amadan discussion per work package
   from the inventory (instances; small settings forms; schedules and
   sidecars; email and storage; CLI verbs for team, activity and rename;
   fleets and relay; db query and run; later the browser terminal and
   instance import). Each `gap` row names its package ID; the discussion
   links back to its rows in `docs/parity.md`. No per-row discussions.
5. **Seed:** the table starts from the inventory, every row checked against
   the code at build time (the inventory is a starting point, not truth).

## Goals

- Drift becomes a failing test, not a surprise: a new console route or a
  new top-level CLI command cannot land without its row (CLI subcommands
  by the AGENTS.md rule until slice 4's registry makes them a test too).
- Anyone can see the state of parity in one page, with counts.
- Closing a gap is visible: the row moves from `gap` to `both` in the same
  branch that builds the missing side.

## Non-goals

Closing any gap (each package is its own later design); the MCP connector
(slice 4). **Full CLI verb enumeration and the CLI command registry** are
slice 4's, not this slice's: a registry the CLI dispatches from needs an
argument model first (consumed positionals delivered to handlers, verbs
after flags, interspersed flags; R3-1), and its legacy adapter's coverage
and conformance problems (R3-2, R3-3) go with it. Rev 3's section A
(commit `2ad9b6e4`) and `CODEX-FINDINGS-parity-guard-R3.md` are slice 4's
starting point. Until then CLI rows below the top level are kept by hand
and checked for structure only;
judging whether a console page is good (only whether the capability exists);
API-door parity (`/api/cli/*` vs CLI is already one-to-one by construction).

## Anti-goals

- A second hand-maintained list of commands or routes that can itself drift.
- A guard so noisy people learn to rubber-stamp rows: statuses and reasons
  must stay few and meaningful.

## Constraints

AGENTS.md: amadan discussions not GitHub; touched-package tests locally, CI
full. Census: none expected. `internal/console` is outside census scope;
the table parser and page generator live in a new `internal/parity`
package that the root binary does not import; `internal/docsite` stays
unlinked; nothing in package main changes. The builder runs `make
census-card` to confirm. The console security scanners change (B5): that
part gets the repository's security review. Add a short AGENTS.md rule: a
new CLI command or subcommand, and a new console route declaration, add
their `parity/parity.tsv` row in the same branch.

## Calls (rev 3.1)

### A. (Moved to slice 4) The CLI command registry

Rev 3's section A is withdrawn from this slice (see Non-goals). The CLI
stays as it is: main.go's switch and each command's own dispatcher.

### B. Console route declarations **(codex R2-3, R2-4)**

1. **One declaration list production registers from.** `internal/console`
   gains `routeDecls []routeDecl`: `Method`, `Pattern` (string literals,
   exactly as registered; methodless keeps an empty method), `Kind`
   (`plain` | `cli` | `cli-journaled` | `cli-scoped`, which picks today's
   helper: `registerRoute`, `cliRoute`, `cliRouteJournaled`,
   `cliScopedRoute`, with their `allow`, `refused` and `target` as fields),
   `Gate` (a named predicate over `Config`, nil = always; e.g. `gateDemo` =
   today's `Demo.Enabled || Demo.BoxMode()`), and the handler as exactly
   one of `Method` (a method expression, `(*Server).handleHome`) or `Build`
   (a function literal `func(s *Server) http.HandlerFunc` returning a
   function literal, for handlers that close over state). `s.routes()` is
   a loop: for each declaration whose gate holds, call its helper. The
   helpers stay the only wrappers and now get their pattern only from a
   declaration, so the forwarding-helper boundary is the declaration
   itself (R2-4).
2. **One registrar.** `TestClaimConsoleMuxHasOneRegistrar` is extended: in
   non-test code the only call sites of `registerRoute`, `cliRoute`,
   `cliRouteJournaled` and `cliScopedRoute` are the declaration loop and
   the helpers forwarding to `registerRoute`, and the only `mux`
   registration is `registerRoute`'s; anything else fails with its
   location. So a route cannot be registered outside the list.
3. **Static/runtime equality across configurations (R2-3).** The test
   builds the server under a matrix of configurations (every named gate on
   and off at least once; a gate the matrix never flips fails). For each
   configuration the runtime register (`claimEntries`, kind `route`) must
   EQUAL the declarations whose gate holds; across the matrix every
   declaration is registered at least once (an unexercised declaration
   fails); a non-empty list is checked first. Negative fixtures: a
   declaration whose gate is never true; a group function kept but its
   gate or loop entry disconnected (R2-3's `registerDemoRoutes` case); a
   direct registration outside the loop.
4. **CLI doors.** Declarations of kind `cli*` are the `/api/cli/*` doors:
   in the equality check, out of parity coverage. The exclusion comes from
   `Kind`, not a prefix.
5. **The console security scanners move with the registrations**
   **(codex R3-5).** `scanCLISource` (`svcroutes_test.go`) today reads
   literal patterns at registration calls; after B1 those calls pass
   declaration fields, so it is rewritten, in the same branch, to read the
   `routeDecls` composite literal instead: each element's `Pattern`,
   `Kind`, and handler (`Method` resolved to its `FuncDecl` by name,
   `Build` to its function-literal bodies). Every check it feeds keeps its
   strength:
   - **Bypass detection:** the package-wide pass still fails on any
     `/api/cli/` pattern that is not a `cli*` declaration, and on any
     registration or mux call outside B2's allowed sites (the "only
     exemption" comment moves to the loop and the helpers).
   - **`TestEveryCLIDoorNamesItsRoles`:** every `cli*` declaration names
     its roles; the doors absent from `cliRoles` in the default
     configuration are exactly those whose gate is off there, read from
     `Gate` (the hand lists `hostClaimDoors` and `regionHADoors` become a
     check that those doors' declarations carry the expected gates).
   - **`TestAuthCLIFamilyResolvesOnlyPersons`:** runs over every `plain`
     declaration's handler body as today; a handler that is neither a
     method expression nor a function literal still fails ("this test
     cannot see inside it"); the named presence checks of the `/auth/cli/`
     family stay.
   - **Non-vacuity:** each test keeps its own minimum and named-presence
     assertions, and a scan that finds no declarations fails first.
   This part gets the repository's security review (Constraints).
6. **Migration:** one mechanical branch, one commit per source file
   (`server.go`, `authcli.go`, `apidemo.go`, `teamdoors.go`, then the
   rest), with B5's scanner rewrite and B3's equality test in the commit
   that removes the last direct call. `registerDemoRoutes` and the other
   group functions become gated declarations.

### C. The table, the page and the CLI check

1. **Rows are capabilities; coverage is separate from reference**
   **(codex 3)**. A row lists zero or more CLI members (a command path as
   typed, e.g. `apps set`) and zero or more console members (a
   declaration's method and pattern). Every non-`cli*` declaration
   appears in at least one row. Duplicate row IDs and duplicate members
   within a row are invalid.
2. **Shared members with qualifiers (codex R2-2, R3-4).** A member may
   carry a qualifier naming the part of the command or page the row is
   about: flags (`apps set [--swap,--swap-concurrency]`, `apps set
   [--interactive]`) or a mode in words (`env set [--environment,
   existing bundle]` as `both`, `env set [--environment, new bundle]` as
   `gap`). A member that appears in more than one row carries a qualifier
   in every one, and the qualifiers of one member are pairwise distinct (as
   written; the guard does not interpret them). An unqualified member owns
   the whole command or route and appears in one row only. A console route
   may also be shared without qualifiers (one GET page serving several
   settings sections), since a route's capabilities are its rows.
3. **Statuses, and the table classifies, not a prefix list.** `both`,
   `partial`, `gap`, `cli-only`, `console-only`, `operator`, `box-local`,
   and for non-customer routes and CLI plumbing `auth`, `demo`, `asset`,
   `internal`. Counts in `docs/parity.md` cover customer rows only.
4. **Structural rules per status** **(codex 4)**, each with a negative
   fixture: every row non-empty; `both`/`partial` list at least one member
   on each side, `partial` with a note saying what is missing; `gap` lists
   members on exactly one side and names its work package; `cli-only` only
   CLI members, `console-only` only routes, both with a reason;
   `auth`/`demo`/`asset`/`internal`/`operator`/`box-local` have a reason.
   Also negative fixtures for C2: a shared member left unqualified in one
   row, and two equal qualifiers on one member.
5. **The CLI check is light and exact.** It reuses
   `docsite.TopLevelCommands` (the main.go switch scan, with its existing
   non-vacuity test) unchanged. Every word it returns is the first word of
   at least one CLI member, and every CLI member's first word is one it
   returns, except members whose first word starts with `__` (the
   plumbing words dispatched before the switch, e.g. `__demo-snapshot`
   and `internal/cgroup`'s shim words), which are checked for shape only.
   Words below the top level are checked for shape (lower-case words and
   hyphens) and not against the code: they are kept by hand until slice
   4's registry, and the page says so in one line above the CLI counts.
6. **The page.** `docs/parity.md` is generated from the table (`make
   parity-doc`), grouped by area, counts per status at the top (customer
   rows only); the stale check regenerates and diffs.
7. **Where the tests live.** `internal/parity` holds the table parser, the
   rules of C1-C4, the page generator and their fixtures, plus the CLI
   check (C5) and the stale-page check. The console's coverage test (C1
   against `routeDecls`) lives in package console and calls
   `internal/parity` for the table. Both read `parity/parity.tsv`. Failure
   messages name the row to add or fix.
8. **Seed.** The table starts from the inventory, every console row
   checked against the declarations and every CLI row's command read
   against its dispatcher at build time (the inventory is a starting
   point, not truth).

## Review findings, where they went

- **R1 (all), R2-2, R2-3, R2-4:** applied (B, C).
- **R2-1, R3-1, R3-2, R3-3 (CLI enumeration, registry):** moved to slice 4
  with the registry; this slice checks top-level coverage only (C5).
- **R3-4 (mode qualifiers):** applied (C2).
- **R3-5 (console security scanners):** applied (B5).
- **R2 census/docsite note:** no root-binary change in this slice;
  `docsite`'s scanner is reused unchanged (C5).
- **Build review, Task 2 (rounds T2, T2-R2, T2-R3):** the registrar
  guard (`registrarViolations`, `TestClaimConsoleMuxHasOneRegistrar`) was
  widened each round: any Handle or HandleFunc outside `registerRoute`,
  any reference to the console's mux outside `registerRoute` and the
  middleware wrap, a mux at construction that is exactly
  `http.NewServeMux()`, one assignment of the served handler, the wrap
  through the imported `perf` package, and no embedded routing field. Its
  scope is stated in its doc comment: it catches a route added outside
  `routeDecls` by any ordinary means; it does not defend against code
  inside the package written to evade it (shadowing, reflection, unsafe),
  which code review covers. R3's two P1s are parked with this ruling
  (stopping rule 2).

## Left to the builder

The table format details, the docs page layout, the exact work-package
IDs, the gate names and the configuration matrix.
