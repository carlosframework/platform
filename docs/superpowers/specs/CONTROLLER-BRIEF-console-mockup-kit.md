# Controller brief: console mockup kit and styleguide

Coordinator: session 55f1f6a (platform-44). Paul approved this on
2026-11-08. Build it end to end and merge; no release (docs + tooling).

Worktree (do ALL work here, never the base checkout):
/home/paulca/amadan.net/carlos/platform/.claude/worktrees/console-mockup-kit
(branch console-mockup-kit; git identity set). Spec (binding):
docs/superpowers/specs/2026-11-08-console-mockup-kit-design.md. Read
AGENTS.md first.

Steps: build it yourself or with one Sonnet implementer (it is small);
render the shell at 390 px and desktop with chromium headless to check it
looks like the real console; one Astra whole-branch review
(`codex exec -m gpt-6-astra -c model_reasoning_effort="high" -s read-only
-c 'sandbox_permissions=["disk-full-read-access"]' -o <file> "<prompt>"
</dev/null`, brief from docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md);
apply P2s; `make census-card` (if it moves, get Astra's census verdict and
record it on amadan #280); CI green on the tip; merge with
`amadan branch merge carlos/platform console-mockup-kit -squash -expect
<full sha> -message ...` (subject under 80 chars). Another controller
(1251bb3, first-run next steps) runs in parallel on a different branch:
don't touch its worktree. Report: `paseo send 55f1f6a "<one paragraph>"`.

Environment: Go commands need the Bash sandbox disabled (default GOCACHE);
run only touched packages' tests with -run; never git stash; scratch in
$TMPDIR, cleaned up; never bind servers to 0.0.0.0.
