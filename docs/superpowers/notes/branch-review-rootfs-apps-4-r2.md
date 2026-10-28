- **R1 P1 — Laravel startup: resolved.** All three `artisan` processes declare `/app` in [laravel-and-django.md:34](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4/docs/site/laravel-and-django.md:34). Both launch paths honor `working_dir`; web’s configuration path is absolute.
- **R1 P1 — Rollback channel: resolved.** [rails.md:204](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4/docs/site/rails.md:204) names `edge`. The CLI accepts this syntax and targets the same channel selected by the guide’s promotion. The controller’s bare-example ruling applies.
- **R1 P2 — Hold failure wording: resolved.** [rails.md:199](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-apps-4/docs/site/rails.md:199) distinguishes normal and hold failures and exactly matches approved C104.

No new P1, P2, or P3 findings in `fbb2ac20..0e92f8b0`.

Read-only checks passed for Laravel JSON and all 65 approved copy rows targeting the changed guides. The targeted Go copy tests could not start because the sandbox refused Go’s build-directory creation. No files changed, subagents spawned, or full suites run.

READY