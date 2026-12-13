# Brief: spec for #1663, an independent plain-SQLite backup copy

You write a design spec (not a plan, not code). Worktree
`/home/paulca/amadan.net/carlos/platform/.claude/worktrees/plain-backup-1663`
(branch `plain-backup-1663`, from origin/main 2552d7299). Work only
there. Read `AGENTS.md` first.

## The ask

Paul asked what more we can do to guarantee SQLite integrity. Both
replica incidents (2026-11-19; #1443) were in litestream's copy while
the live database was fine, and every backup we keep is litestream's.
Three reviewers (Fable 5.2, GPT-6 Astra, GPT-6.2 Astra) ranked an
independent plain copy as the next step. Read amadan discussion #1663
(`amadan discuss show carlos/platform 1663`) and the options review:
`git show origin/sqlite-integrity-1:docs/superpowers/reviews/FABLE-FINDINGS-sqlite-integrity-options.md`
plus the two `CODEX-FINDINGS-sqlite-integrity-options-*.md` beside it.

## Read before designing (and build on, do not duplicate)

- `docs/superpowers/specs/2026-10-23-durability-design.md` (offsite
  copier, compliance lock, publication, restore-box).
- `docs/superpowers/specs/2026-11-11-member-backups-design.md` (backups
  door/tab, export, managed export slice 3b, drill records).
- How hibernation, wake, sleep and the box-wide replicator work
  (`internal/lease`, `internal/activator`, `internal/ops/litestream.go`,
  `internal/ops/hibernate_verify.go`), and the change index
  (`internal/release/changeindex.go`).

## Shape the reviewers converged on (challenge it if the code says otherwise)

Capture from the LIVE database (SQLite backup API or `VACUUM INTO`),
never by restoring litestream's replica. Sleepers: at sleep after the
final sync, only if changed since the last plain copy, at most daily;
never wake one for it. Always-awake databases (console.db, registry,
unit tenants): one capture a day to disk-backed scratch. `quick_check`
locally before upload. Immutable, date-stamped keys outside litestream's
prefix; expiry by S3 lifecycle rule (no LIST, no DELETE). A restore path
that works with plain SQLite only.

## The spec must cover

1. Which databases, on which boxes (tenants, sidecars, console,
   registry, fleets), and which are out and why.
2. Capture mechanics: consistency, locking impact on the app, CPU/IO/
   disk limits on shared boxes, failure handling, and what happens on
   moves, restores, HA groups and generation changes.
3. Storage layout, encryption (reuse what exists: sealed escrow, age
   recipient from member backups, bucket keys), retention and how it
   meets the durability spec's compliance lock and offsite copier.
4. Restore: who can, through which `carlos` command or console door
   (AGENTS.md "Operate via API and CLI": no SSM, no AWS console), and
   how it is drilled.
5. Request budget: steady-state requests per box per day and per
   database, with arithmetic, for idle and changed cases; storage cost
   at today's fleet size. No new polling (S3 requests cost money).
6. Slices: the first slice must be something Paul can see (stopping
   rule 6), on by default with a switch-on date (rule 5).
7. A wording list for copy review (any user- or operator-facing text).
8. "Decisions for Paul": genuine forks only, each with a recommendation
   (retention, which databases, plan gating, encryption, cost).

Verify every claim against the tree with file:line. Keep it readable:
plain words, tables where they help.

## Deliverable and rules

`docs/superpowers/specs/2026-12-12-plain-backup-design.md`, committed
with a subject under 80 chars and trailer
`Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>` (check
`git config user.email` is `claude~paul@keymail.dev`). Do not push. No
AWS, no S3, no servers, no `pkill`, no glob deletes; scratch under
`$TMPDIR`, removed after. No codex or other model reviewers (the
controller runs Astra, three rounds at most). Final report: the path,
the commit, a ten-line summary, and the Decisions for Paul.
