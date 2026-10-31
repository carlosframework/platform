# Review brief: fleet alerts Plan 1 (engine, connectors, fleet rules) and its spec, round 2 of 3

Repo carlos/platform, branch `design-fleet-alerts`, commit: this brief's parent (plan rev 2).

Under review:
- `docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md`, the plan
- `docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md`, the spec, insofar as Plan 1 builds it

Authorities: the spec above (APPROVED by Paul 2026-10-30; it lives on this branch), main's code at the branch base c24e7a04, and AGENTS.md (census, request budget, stopping rules, production-wired witnesses).

You are an independent reviewer. Read the spec, then the plan, then the code each task names, and check every claim against that code (file:line).

## Fixed: do not re-argue

These are recorded in spec §2. Report only mechanisms that fail to honour them.

- Paul's rulings:
  - warn before it breaks, with the disk forecast as the reference case
  - Slack first
  - the same alert at 3am by default
  - one engine at three levels
  - ready-made alerts for end users
  - traffic page layout A
  - noise is the anti-goal
  - plan order: engine, then traffic, then account and app alerts
- Plan-time calls already folded into the spec. Argue one only if it is unsafe or does not work:
  - the connector seal key lives in its own file beside console.db
  - the disk forecast keeps its own ring and is silent for 2 h after a restart
  - SMS, quiet hours and "also send to" move to Plan 3
  - operators are seeded with confirmed email connectors
  - box sinks carry incident rules only
  - app thresholds are fleet-wide (Plan 3)

## What to check

1. **Interfaces and names.** Does every signature, file:line and registry the plan names exist as described on main? Would a task as written compile against the code? Pay special attention to:
   - `alertTick`'s parameters and `readDiskFrac`
   - `GetIfChanged` and the `condGet` pattern
   - the `claimSQLTables` classification
   - the claim worker and route registries, and the record-write census re-pin
   - `s.limits`
   - `operatorOnly`
2. **Outbound URL guard (Task 5).** Can a Slack or webhook connector reach loopback, private, link-local, CGNAT, metadata or a fleet box address by any path? Consider:
   - DNS rebinding
   - IPv4-mapped IPv6 addresses
   - an HTTP proxy taken from the environment (`http.ProxyFromEnvironment` in the transport)
   - redirects
   - a non-443 port reached through a URL that passes validation

   Is checking in `Dialer.Control` sufficient?
3. **Secrets.** Can a sealed target leak through:
   - a page, the job status line or a log
   - an error string from `postAlert` (the URL inside `*url.Error`)
   - the console.db replica

   Is the "key file lost" path safe?
4. **Public token doors (Task 10).** Can confirm, snooze or unsubscribe be guessed, replayed or used across scopes? Can confirm-link sends be used to mail arbitrary addresses beyond the rate limit? Does a rate limit held in memory reset on restart in a way that matters?
5. **Engine correctness (Task 7).** Do the noise rules as specified hold across:
   - a restart (state persisted before messages are sent? an at-least-once versus at-most-once gap?)
   - a pass that fails halfway
   - two consoles in claim mode (is the worker single-runner?)
6. **Retiring the watcher (Task 8).**
   - Does anything still depend on `alertPass` or `StartAlertWatcher`?
   - Do `claim_runtime.go:328` and `storenotify.go:64` keep working?
   - Does the dashboard's `alertsNow` keep working?
   - Is there a window during the roll where operators get nothing, or get everything twice?
7. **Request budget (spec §9).** Does any task add an unconditional GET, a new object or a timer? Is the test in Task 8 strong enough?
8. **Root census.** Tasks 1-3 touch `internal/host`, `internal/metrics` and `internal/alerting`. Is the `engine_silent` root read of an env-named path safe? Does `os.Stat` follow a symlink placed by the console's user? Is the census step in the right place?
9. **Order (AGENTS.md stopping rule 6).** Is there a visible first merge, and are any tasks mis-ordered against their dependencies?

## Round 2

Earlier rounds:
- R1 on 84997183: `docs/superpowers/reviews/CODEX-FINDINGS-fleet-alerts-1-plan-R1.md`, NOT READY, 14 P1s and 6 P2s.
- The plan's dispositions are in its "R1 dispositions" table.
- Spec amendments after R1, all in the spec:
  - §5.2: editable thresholds cut to console-evaluated rules; one console runs the engine; HostClaim refused
  - §5.3: no proxy; URL-free errors; box addresses dropped
  - §6.1: at-least-once delivery
  - §6.2: the first message waits 5 min
  - §7.1: a no-growth trend clears the forecast

First give one line per R1 P1 and P2: resolved, partly, or not. Carry every unresolved or partly resolved finding forward at its current severity, then add new findings. The verdict covers everything outstanding.

Two R1 findings were resolved by cutting or refusing rather than adding mechanism: #7 (single runner, refused on HostClaim) and #12 (box thresholds, cut to read-only). Judge those as cuts. Raise them again only if the cut itself is unsafe or leaves a control that appears to work but doesn't.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives:
- the section or task
- the problem
- the evidence (file:line, verified)
- the failure scenario
- a concrete fix
- the invariant or trust boundary it breaks (that is its fault family)

End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
