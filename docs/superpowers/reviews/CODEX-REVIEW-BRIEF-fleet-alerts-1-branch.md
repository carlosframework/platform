# Review brief: fleet alerts Plan 1, whole branch and census, round 1 of 3

Repo carlos/platform, branch `design-fleet-alerts`. Diff: `c24e7a04b16ebafe305f662bdd19fd915e5ff8c5..<this brief's parent>`.

Authorities:
- the spec `docs/superpowers/specs/2026-10-30-fleet-alerts-and-traffic-design.md` (APPROVED by Paul 2026-10-30, amended through plan review R1-R3)
- the plan `docs/superpowers/plans/2026-10-30-fleet-alerts-1-engine-connectors.md` (rev 4)
- main's code at c24e7a04
- AGENTS.md: the census, the request budget, the stopping rules and production-wired witnesses

You are an independent reviewer. Read the spec, then the branch diff, and check every claim against the code (file:line).

## Fixed: do not re-argue

- **Paul's rulings** in spec §2, his plan-time rulings recorded in the plan header and disposition tables, and the copy approved by delegation (Luna pass, `docs/superpowers/notes/LUNA-COPY-RESULT-fleet-alerts-1.md`).
- **Controller rulings R-1 to R-35** made during the build. They are listed with their reasons in the build ledger, `.superpowers/sdd/2026-10-30-fleet-alerts-1-engine-connectors/progress.md`, a git-ignored file in this worktree that you can read on disk. Report only rulings that are unsafe, or that leave a control appearing to work when it does not.
- **Every task had its own review,** with fix rounds where needed; see the ledger. Task 7's noise rules are also covered by a 500-seed invariant simulation.

## What to check

1. **Outbound security.** Can any connector, operator- or later tenant-supplied, reach a refused address, leak its URL, token or key, or be used to send to someone who didn't confirm?
   - Files: `internal/console/alertdial.go`, `alertnotify.go` and `alertpages.go`.
   - Consider DNS rebinding, proxies, redirects, IPv6 forms, error strings, logs, job notes and templates.
2. **Public token doors.** Do GETs ever act? Can a token be used for another action, scope or connector? Is confirm atomic? Are POST bodies capped, and is there any open redirect?
3. **Root.** Can `internal/host` reach the engine beat path when euid is 0? Do the box sinks still deliver incident rules? Is the census proposal (`fleet-alerts-1`) accurate per unit? For each class, say approve, or what to change. Per AGENTS.md the reviewer decides census classes.
4. **Engine correctness.** Check `alertengine.go`, `alertengine_pass.go`, `alertsignals.go` and `alertstore.go`:
   - one transaction for incident, fires and outbox
   - at-least-once delivery
   - no duplicate fire across restarts
   - a failed read never closes an incident
   - Gone only for sources read this pass
   - the cutover is once only and per recipient
   - seeding is once per address
   - HostClaim refused with zero store calls
3a. **Request budget, spec §9.** Is every engine GET conditional? Are LISTs limited to `alerts/boxes/` every pass and `status/boxes/` every 5th? Are there no new bucket objects? Is the five-cycle test exact?
5. **Removing the old watcher.** Do `claim_runtime.go`'s and `storenotify.go`'s remaining uses of the legacy helpers still work? Does the dashboard read `firingMembers()`?
6. **Deferred minors.** Each `minor (deferred)` line in the ledger was parked by a task review. For each, say "must fix before merge" or "follow-up".

## Severity

- **P1:** unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2:** wrong or missing. Fixed without reopening this review. (The census, and review of any newly changed security, root, termination or production-storage behaviour, still check the fix; see AGENTS.md, "Stopping rules".)
- **P3:** clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Rank findings P1, then P2, then P3. Each finding gives:
- the section or task
- the problem
- the evidence (file:line, verified)
- the failure scenario
- a concrete fix
- the invariant or trust boundary it breaks (its fault family)

Then give the census verdict per class, and the deferred-minor triage.

End with exactly one verdict:
- **READY:** no P1 and no P2.
- **READY AFTER FIXES:** no P1. The listed P2s are fixed without another round.
- **NOT READY:** one or more P1s, listed.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of your own. Do not run the full test suites.
