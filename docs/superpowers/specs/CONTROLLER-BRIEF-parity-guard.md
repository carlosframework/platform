# Controller brief: build slice 3, the parity stock and guard

Coordinator: Paul's platform session (`paseo send 55f1f6a`; if that fails,
write ~/.cache/parity-build/REPORT.md). Paul APPROVED spec rev 3.1 on
2026-11-09 ("yes"); under his programme ruling, plan, build, reviews, Luna
copy, merge and release go ahead without asking. Opus implements; Astra
reviews (Paul, 2026-11-08).

Worktree (all work here; never the base checkout; never prune or remove
worktrees you didn't create):
/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard
(branch design-parity-guard; identity set). Spec (binding):
docs/superpowers/specs/2026-11-09-parity-guard-design.md (rev 3.1). Seed:
docs/superpowers/notes/2026-11-09-parity-inventory.md (a starting point;
check every row against the code). Read AGENTS.md first.

Do: plan (superpowers:writing-plans) -> build
(superpowers:subagent-driven-development, Opus implementers). Per-task
Astra review for the console routeDecls refactor and the rewritten security
scanners (scanCLISource, TestEveryCLIDoorNamesItsRoles,
TestAuthCLIFamilyResolvesOnlyPersons: they must not get weaker, prove it
with mutation checks); the rest one whole-branch Astra review (max 3 rounds;
stopping rule 2: escalate to me). Seed the table, generate docs/parity.md
(make parity-doc), add the AGENTS.md rule, and file one amadan discussion per
work package (instances; small settings forms; schedules and sidecars; email
and storage; CLI verbs for team, activity and rename; fleets and relay; db
query and run; browser terminal; instance import), each linking its rows.
Luna pass on docs/parity.md prose and AGENTS.md text. Census if anything in
root scope moves. CI green, squash-merge (subject < 80 chars). The console
refactor ships in the next console release via the agent manager (`paseo
send 8a3d302a-eac7-407c-b61c-f5ccc66b5544`); docs/test-only parts need no
release. Report with rulings and their cost if wrong.

Environment: Go needs the sandbox disabled (default GOCACHE); touched
packages' tests with -run locally; never git stash; scratch in $TMPDIR,
cleaned; never bind 0.0.0.0.
