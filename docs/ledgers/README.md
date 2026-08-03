# CARLOS's own ledgers — operator runbook

This is the operator sequence for standing up CARLOS's own Roadmap and
Milestones chains on `status.carlosframework.com`, under the `ops` account
(sqid `bab`), app `platform`. It needs real console credentials
(`carlos auth login`) and is not something an implementer session runs —
publishing is an operator act (spec §2.3, plan
`docs/superpowers/plans/2026-08-03-open-ledgers-pages.md` Task 8, ruling 14).

Background: `docs/superpowers/specs/2026-08-03-open-ledgers-design.md` (the
design), `docs/superpowers/plans/2026-08-03-open-ledgers-primitive.md` (Plan
1 — the chain library, console API, CLI verbs, fail-closed edge serving) and
`docs/superpowers/plans/2026-08-03-open-ledgers-pages.md` (Plan 2 — roadmap,
milestones, the typed pages, the discovery index).

## Before the first publish: confirm the roadmap seed

`docs/ledgers/roadmap.json` is a curated file, not generated. Its `state`
values (`shipped` / `building` / `planned` / `deferred`) are **editorial
judgment calls the implementer drafted from the plans/specs inventory** —
they are not derived from any ground truth, and nobody re-checks them
automatically. Before running `roadmap publish` for the first time, read the
file and confirm (or edit) each item's state and `refs`. This is the
operator's call, not a rubber stamp.

**Known gap in the current seed:** every item is currently `shipped`,
`building`, or `deferred` — there are zero `planned` items. The roadmap page
groups items by state and skips any group with no members, so with today's
seed only three of the four groups (`building`, `shipped`, `deferred`) render
on `/ledgers/bab/platform/roadmap`; `planned` never appears. This is a
consequence of the seed content, not a bug in the renderer. Either accept it
(the page is correct — it just has nothing to show for `planned` right now)
or add at least one `planned` item to `roadmap.json` before the first publish
if you want to see the fourth group render. Worth rechecking whenever you
confirm the seed states for a later publish, too.

## The publish sequence

Run in order. `-account ops` is the account **name** (write verbs resolve it
server-side against your membership); `-account bab` below is the account
**sqid** — `verify -url` reads the public HTTPS path directly and has no
console session to resolve a name against.

```bash
# 1. Publish the roadmap: uploads docs/ledgers/roadmap.json as a blob,
#    appends one chain entry recording its hash and item counts.
carlos ledger roadmap publish   -app platform -account ops

# 2. Accrue milestones: collects git tags and merged PRs across the four
#    CARLOS repos plus docs/ledgers/milestones.json's curated overlay,
#    and appends only what the chain doesn't already have. Confirms
#    interactively before writing (add -yes to skip the prompt, -dry-run
#    to preview without writing).
carlos ledger milestones accrue -app platform -account ops

# 3. Make both chains public. -title sets/updates the app's published
#    display title; publish is additive per ledger, so this line is safe
#    to re-run.
carlos ledger publish -app platform -account ops -title "CARLOS" roadmap milestones

# 4. Sanity check: read the last few milestones entries back.
carlos ledger log     -app platform -account ops -n 5 milestones

# 5. Verify over public HTTPS — no credentials needed, anyone can run this.
carlos ledger verify  -app platform -account bab \
  -url https://status.carlosframework.com roadmap
```

A **500** from the entries read door (`carlos ledger log`, `milestones
accrue`'s dedup scan, or `verify`) can mean chain corruption rather than
bucket unavailability — check the console's own log for the underlying
error before assuming it's a transient bucket issue.

### `milestones accrue` prerequisites

- `gh` must be **authenticated on the machine running the command** — the
  accrual tool shells out to `gh` for merged-PR history across the four
  CARLOS repos. If `gh auth status` fails, the accrue step fails before it
  touches the chain.
- `--paginate` over closed PRs can be slow on repos with a lot of history.
  Narrow it with `-tags-only` (git tags only, skips the PR walk entirely) or
  `-since <date>` (defaults to 730 days back) if a full accrual run is
  taking too long.
- A PR title over 200 bytes refuses the **entire run**, naming the offending
  milestone `id` in the error. Fix the title on GitHub (or narrow `-since` to
  exclude that PR) and re-run — truncation is a planned improvement, not
  today's behavior.

### The second accrual must be a no-op

Re-run `carlos ledger milestones accrue -app platform -account ops` a second
time (with `-yes` or answering the confirmation prompt) immediately after
the first. It must append **nothing** — dedup is by the milestone's `id`, and
an unchanged repo state means nothing new to add. If the second run appends
anything, something is wrong with dedup or with what changed between runs;
do not treat a non-empty second run as expected.

## Browser verification

After the publish sequence above, check in a browser:

- `https://status.carlosframework.com/` — the masthead nav shows
  **Operations** (Fleet) and **Plan** (Roadmap, Milestones), but **no
  Ledgers group yet** — Carbon, Contributors, Prompts, and Access don't
  exist until later plans create them, and the nav only renders groups the
  discovery index says are present.
- `https://status.carlosframework.com/ledgers/` — the discovery index lists
  the one public app (`bab/platform`).
- `https://status.carlosframework.com/ledgers/bab/platform/roadmap` — the
  typed roadmap page, grouped by state (see the empty-group note above).
- `https://status.carlosframework.com/ledgers/bab/platform/milestones` —
  the typed milestones page.
- An **unpublished** chain (any ledger name not in the app's publish
  manifest) 404s — try a made-up ledger name under the same app/account to
  confirm the fail-closed gate is doing its job.

## Raw-bucket fallback caveat

If the flagship deployment bucket's public-read prefix has also been
extended from `status/` to `ledgers/` (the operator-gated tofu change noted
in the plan — separate from and not required by anything above), a chain can
additionally be verified straight from the bucket when the status host is
unreachable. On that bucket-hosted copy, the nav's **Fleet** link points at
the bucket root rather than the status host's `/` — this is known and
cosmetic, not a sign anything is broken.
