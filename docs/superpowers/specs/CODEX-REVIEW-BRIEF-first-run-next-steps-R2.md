# Review brief: spec "First-run next steps", round 2 of 3

Repo carlos/platform, branch `design-first-run-next-steps`, commit: the
commit that adds this file. Under review:
`docs/superpowers/specs/2026-11-08-first-run-next-steps-design.md`.
Authorities: main's code (internal/console: apps.html, server.go apps render
and summarize, authstore.go CLITokens, appsettings.go, apiconfig handlers,
view.go AppView.Domains, the role checks on create-app/settings/domains).

You are an independent reviewer. Read the spec, then the code it names, and
check every claim against that code.

Fixed, do not re-argue: Paul chose the checklist layout and the four steps
(2026-11-08); the "Calls made after the builder check" are the author's and
open to challenge on correctness, not taste.

Check:
1. Can each step's done-fact really be computed without new S3 reads per
   page view, as specified? Name any read the spec misses.
2. Wrong-tick risks (anti-goal): any case where a step shows done but isn't,
   including expired tokens, retired versions, platform hosts counted as
   custom domains, multi-environment apps.
3. The "has saved settings" bit: every console write path that can save
   env vars or secrets for an app, so none is missed; races; what happens on
   account or app deletion.
4. Role handling: viewers without permission must not get links that 403;
   Hide/Skip handlers need CSRF and must be per person per account.
5. Anything else that would make it not work or slow the apps page.

Severity: P1 unsafe/would not work (blocks approval); P2 wrong or missing
(fixed without another round); P3 polish (follow-up). End with exactly one
verdict: READY, READY AFTER FIXES, or NOT READY. Do not edit files. No
subagents. No full test suites.

## Round 2

Round 1: `CODEX-FINDINGS-first-run-next-steps.md` (P1 domain detection;
P2 settings fact, writer inventory, verdict ok, completion persistence,
handler contract, "set here"). The author cut detection of steps 3 and 4
(person-ticked now) instead of building derived facts. First give one line
per round-1 finding: resolved, partly, or not; then new findings. Item 3 of
"Check" (the settings bit) no longer applies.
