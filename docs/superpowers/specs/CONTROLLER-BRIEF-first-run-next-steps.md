# Controller brief: build slice 1, first-run next steps

You are the controller for building slice 1 of "agent-first onboarding and
console parity" in carlos/platform. Coordinator: session 55f1f6a
(platform-44), which Paul talks to. Paul APPROVED the spec on 2026-11-08 and
said go ahead with plan and build; under his ruling for this programme,
"plan, build, reviews, Luna copy, merge and console release go ahead without
asking". Escalate only the things below.

Worktree: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-first-run-next-steps
(branch design-first-run-next-steps; git identity already set; build here).
Spec (binding): docs/superpowers/specs/2026-11-08-first-run-next-steps-design.md
(rev 2.1; Astra spec rounds 1-2 done, round 2 READY AFTER FIXES applied).
Read AGENTS.md first: stopping rules, census, local tests vs CI.

## Do, in order

1. Write the plan with superpowers:writing-plans to
   docs/superpowers/plans/2026-11-08-first-run-next-steps.md. Keep it short
   (the spec is small). Commit and push.
2. Build it with superpowers:subagent-driven-development (implementers
   Sonnet, Opus for anything touching auth/CSRF handlers or the deployment
   predicate; per-task reviews sized to risk; whole-branch review by Astra:
   `codex exec -m gpt-6-astra -c model_reasoning_effort="high" -s read-only
   -c 'sandbox_permissions=["disk-full-read-access"]' -o <file> "<prompt>"
   </dev/null`, brief from docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md,
   max 3 rounds, stop at the first round with no P1, apply P2s without
   another round).
3. Mockup fidelity: any UI uses only existing console components (see the
   spec; Paul rejected prototype-looking mockups). Check the page renders at
   390 px and desktop (chromium headless against a test-dumped page is fine).
4. Copy: all strings through a Luna pass under Paul's delegation (memory
   pattern: brief opens "You are the copy-review gate itself for this set...
   do NOT run the copy-review skill or start any server"; `codex exec -m
   gpt-5.6-luna -s workspace-write ... </dev/null`), house rules no em or en
   dashes, brand via {console}, no customer or tenant names. Apply verbatim.
5. Census: `make census-card`; if it moves, census-propose and get the
   cross-family (Astra) verdict, record it on amadan discussion #280.
6. CI green on the branch tip (if a flake bites, fix it on its own branch or
   file it; don't retry blindly), merge main in if it moved (re-seal the
   census overlay last), then `amadan branch merge carlos/platform
   design-first-run-next-steps -squash -expect <full sha> -message ...`
   (subject under 80 chars).
7. Release: message the agent manager (`paseo send 8a3d302a-eac7-407c-b61c-f5ccc66b5544 "..."`)
   for a console-only version, then run it with a release agent exactly like
   v0.34.27 (~/.cache/release-v0.34.27/BRIEF.md is the template; follow the
   manager's per-version brief; dev console first; flagship console under a
   #421 lock; apt only if the manager says so). No boxes, no floors.
8. Report: write ~/.cache/first-run-next-steps/REPORT.md (what shipped,
   SHAs, review rounds, rulings you made with their cost if wrong) and
   `paseo send 55f1f6a "<one paragraph + report path>"`.

## Escalate to 55f1f6a (paseo send) and wait, instead of deciding

- A spec gap that changes what a person sees beyond the spec's calls.
- Stopping rule 2 (same fault family two rounds running).
- Anything touching flagship beyond the console release, spend, or other
  sessions' branches.

## Environment

Go commands need the Bash sandbox disabled (default GOCACHE, read-only in the
sandbox); run only touched packages' tests with -run locally; CI runs the
full suite. Never git stash; scratch in $TMPDIR, cleaned up. Never bind
servers to 0.0.0.0. Never `pkill -f` a pattern matching your own command.
Don't spawn Anthropic-model reviewers from Codex runs.
