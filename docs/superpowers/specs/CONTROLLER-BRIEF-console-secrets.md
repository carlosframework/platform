# Controller brief: build slice 2, settings and secrets in the console

Coordinator: session 55f1f6a (platform-44). Paul APPROVED the spec on
2026-11-08 ("Go ahead"); under his programme ruling, plan, build, reviews,
Luna copy, merge and console release go ahead without asking. Paul
2026-11-08: Opus implements; Astra (and/or Fable) reviews.

Worktree (all work here; never the base checkout):
/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-console-secrets
(branch design-console-secrets; identity set). Spec (binding):
docs/superpowers/specs/2026-11-08-console-secrets-design.md (rev 3.1; Astra
spec rounds 1-3 done). Approved mockup: the newest settings-secrets-v3.html
in the visual companion dir named in ~/.cache/console-secrets-mockup/screen_dir
(copy it into docs/superpowers/specs/ for reference). Read AGENTS.md first.

Do, in order: plan (superpowers:writing-plans) -> build
(superpowers:subagent-driven-development; Opus implementers; per-task review
sized to risk: the browser sealing + interop vectors, the shared validation
extraction, the save handler (CSRF, membership, CAS), and the route
classifier get their own Astra review; the rest one branch review) ->
UI from the mockup using existing components, plus the mockup's one new
style block moved into the console stylesheet AND documented in
docs/console-styleguide.md (the drift test must pass) -> Luna copy pass
under Paul's delegation (no em/en dashes, brand via {console}) -> census
(cross-family Astra verdict on #280) -> Astra branch review (max 3 rounds;
stopping rule 2: escalate to me) -> CI green -> squash-merge (subject < 80
chars) -> release via the agent manager (`paseo send
8a3d302a-eac7-407c-b61c-f5ccc66b5544`), console-only unless the box status
field from the spec's builder gap requires a box release (then say so and
let 8a3d302 schedule it). Report to me with `paseo send 55f1f6a`, including
rulings you made and their cost if wrong. Escalate instead of deciding: a
spec gap that changes what a person sees, stopping rule 2, anything on
flagship beyond the release, spend.

Environment: Go commands need the sandbox disabled (default GOCACHE); only
touched packages' tests with -run locally; never git stash; scratch in
$TMPDIR, cleaned; never bind 0.0.0.0; don't spawn Anthropic reviewers from
Codex.
