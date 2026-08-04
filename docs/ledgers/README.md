# CARLOS's own ledgers — operator runbook

This is the operator sequence for standing up CARLOS's own ledger chains on
`status.carlosframework.com`, under the `ops` account (sqid `bab`), app
`platform`. It needs real console credentials (`carlos auth login`) and is
not something an implementer session runs — publishing is an operator act
(spec §2.3, plan `docs/superpowers/plans/2026-08-03-open-ledgers-pages.md`
Task 8, ruling 14).

Background: `docs/superpowers/specs/2026-08-03-open-ledgers-design.md` (the
design), `docs/superpowers/plans/2026-08-03-open-ledgers-primitive.md` (Plan
1 — the chain library, console API, CLI verbs, fail-closed edge serving),
`docs/superpowers/plans/2026-08-03-open-ledgers-pages.md` (Plan 2 — roadmap,
milestones, the typed pages, the discovery index) and
`docs/superpowers/plans/2026-08-04-open-ledgers-carbon-contributors.md`
(Plan 3 — carbon, contributors, `carlos ledger check`).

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

## The publish sequence (roadmap, milestones — Plan 2)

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
- A PR title over 200 bytes is truncated to fit (cut on a rune boundary,
  `"…"` appended) rather than refusing the run — the milestone still links
  the full title on GitHub through its `ref`. Only a title so short it can't
  be truncated meaningfully would still refuse the run, and that has not
  been observed.

### The second accrual must be a no-op

Re-run `carlos ledger milestones accrue -app platform -account ops` a second
time (with `-yes` or answering the confirmation prompt) immediately after
the first. It must append **nothing** — dedup is by the milestone's `id`, and
an unchanged repo state means nothing new to add. If the second run appends
anything, something is wrong with dedup or with what changed between runs;
do not treat a non-empty second run as expected.

## Browser verification (roadmap, milestones — Plan 2)

After the publish sequence above, check in a browser:

- `https://status.carlosframework.com/` — the masthead nav shows
  **Operations** (Fleet) and **Plan** (Roadmap, Milestones); the **Ledgers**
  group (Carbon, Contributors) appears only once Plan 3's chains below are
  published — the nav only renders groups the discovery index says are
  present.
- `https://status.carlosframework.com/ledgers/` — the discovery index lists
  the one public app (`bab/platform`).
- `https://status.carlosframework.com/ledgers/bab/platform/roadmap` — the
  typed roadmap page, grouped by state (see the empty-group note above).
- `https://status.carlosframework.com/ledgers/bab/platform/milestones` —
  the typed milestones page.
- An **unpublished** chain (any ledger name not in the app's publish
  manifest) 404s — try a made-up ledger name under the same app/account to
  confirm the fail-closed gate is doing its job.

## Carbon and contributors (Plan 3)

Two more chains, published the same way, with different shapes: **carbon**
accrues local-machine token-usage sums into day-aligned periods, one entry
per accrual run; **contributors** replaces its head entry wholesale with a
fresh full snapshot every time the list actually changes. Both read the
chain through the same member-gated door as roadmap/milestones; carbon also
reads this machine's own Claude transcripts, never a box's.

### The carbon source label — read this before the first accrual

The first `carbon accrue` on a machine generates
`~/.carlos/ledger-source` (mode `0600`, never published itself) — 256 random
bits that `status.Label`'s word lists turn into a name-pair like
`ada-stargazing`. That label, not the hostname and not any machine id, is
what every carbon entry from this machine publishes as its `source`. The
random input matters: a label derived from a guessable hostname would be a
confirmation oracle (anyone who can guess the hostname can compute the label
and check), where 256 random bits underneath a 1600-wide label space is not.

**The label is stable only as long as that file survives.** Delete it, or
wipe the home directory, or move to a new machine, and the very next accrual
generates a brand-new source with no memory of the old one's watermark — the
new source's periods can (correctly) overlap dates the old source already
published, because they are two different sources' honest accounting of two
different points in time, not a correction of one. This is not a bug to work
around; it is what "the label reveals nothing" costs. **Back up
`~/.carlos/ledger-source` with the rest of the machine's durable state if
you want one continuous source across a reinstall** — otherwise, accept the
seam and let the page show two sources instead of one.

### Accrual cadence and the prune horizon

Carbon has no fixed schedule — accrue whenever, as often as daily or as
rarely as you like — but the local transcripts an accrual run reads from are
not permanent. `carlos ledger check` warns once the oldest unaccrued day
crosses `PruneHorizonDays` (7 days by default, `-horizon` to change it) on
the theory that a day still inside the window is owed but recoverable, and a
day past it is at real risk of vanishing before the next accrual reads it.
Measured on the author's machine, ~1.9–5.2 M output tokens (~1–3 kg central)
accrue per day across 18–24 sessions — a month is roughly 40–60 kg central,
which is why running `check` a few times a week, rather than once a quarter,
is the practice this horizon assumes.

An explicit forward `-from` that skips days ahead of the watermark opens a
gap that neither a later `accrue` (which resumes from the newest watermark)
nor `carlos ledger check` (whose scan starts at that same watermark) will
ever surface — narrow `-from` deliberately, never to skip days you mean to
come back for.

### The `-extrapolated` path

If a day falls off the local prune horizon before it was accrued, its exact
numbers are gone — there is no way to re-scan a transcript that no longer
exists. `-extrapolated <row.json>` is the only way to still publish
something for that window: a hand-written
`{period_start, period_end, sessions, output_tokens, fresh_input_tokens,
cache_read_tokens, note}` row, published with `basis: extrapolated` instead
of `basis: measured` so a reader can tell the two apart, and `note` is
**required** — an estimate with no stated method is a number pretending to
be a measurement, and `parseCarbonExtrapolatedRow` refuses the file outright
without one. `-from`, `-to` and `-transcripts` are all ignored on this path;
the row file names its own period, and the same per-source overlap refusal
that guards a measured accrual guards this one too.

### The contributors overlay

`docs/ledgers/contributors.json` is the curated file
`contributors accrue -overlay` reads (default path, same flag skips it if
empty). Two rules, enforced at **parse time**, not at render time:

- **Any id may be hidden.** Setting `"hidden": true` on a `gh:<login>` or
  `ai:<slug>` id drops that contributor from the published list entirely —
  not flagged hidden in the wire shape, genuinely absent, so publishing a
  hidden row is never a directory of people who asked out.
- **A biography may only be written for an `ai:` row.** `bio`/`url`/`avatar`
  set on a `gh:` (human) id is a parse-time error, not a silently-ignored
  field — a human's bio comes from their own GitHub profile and nowhere
  else; nobody else gets to write it for them in a file anyone with repo
  access can edit.

The `accrue` verb also refuses to publish a snapshot whose marshalled
payload reaches the ledger's 64 KiB cap, naming the measured bytes, the cap,
and the contributor count in the error rather than failing opaquely at the
write door. The levers are `-since` (narrowing the window relabels `metric`
itself, so the published data never claims a wider scope than it covers) or
`hidden` in the overlay — and `hidden` only for a contributor who genuinely
asked to be left off, never as a workaround for size. If this ever fires
against a real snapshot, that is the moment to revisit the payload-vs-blob
design decision (ruling #12), not to truncate the contributor list —
truncating the list is banned.

### `carlos ledger check`

One table, one line per ledger this binary knows how to check:

| Ledger | States it can reach | What "owed" means |
| --- | --- | --- |
| `carbon` | `ok` / `owed` / `warn` / `unknown` | local transcript days this source has usage for that aren't in any published period yet; `warn` once the oldest of those crosses the prune horizon |
| `contributors` | `ok` / `n/a` / `unknown` | **never** `owed` or `warn` (ruling 22 — staleness costs nothing here, so there is no nag) |

`unknown` (an unreachable console, an unparseable head entry, a local scan
that timed out) **never** sets the exit code — ruling 21: a nag that fires on
a flaky network trains people to ignore it, so the only way `check` exits 1
is real, locally-provable owed work. Exit 2 means a usage mistake (missing
`-app`, a write failure), not owed work — never conflate the two when
reading `check` from a script.

**A typo'd `-app` looks like an empty chain, not an error.** The fail-closed
read door answers a nonexistent app or chain the same byte-identical way it
answers "nothing published yet" (deliberately — Global Constraints: "every
ledger path 404s unless the manifest reads, parses, says `public: true`, and
names the ledger", indistinguishably from any other absence). `check`
therefore can't tell a typo from genesis: contributors reports `n/a`, and
carbon — since every local transcript day now looks unaccrued against an
empty chain — reports **`owed`**, spuriously, for every day the machine has
transcripts for. If `check` claims a large pile of owed carbon work
immediately after a `-app` you just typed, check the spelling before you
believe it.

**The carbon line's "current through" date is yesterday at genesis.** With
nothing published yet for this source, there is no watermark to report
against, so the line falls back to the same default `period_end` an accrual
run would use — the day before today, UTC — not today itself; a
partly-finished day is never "current".

### Two things the local transcript scan can silently get wrong

Both are read-path behavior, not bugs to fix here, but worth knowing before
you trust a number:

- **A restored or freshly-synced transcript tree can under-count.**
  `ScanTranscripts` skips a file without opening it when the file's mtime is
  older than the scan's lower bound — a correct optimization for an
  untouched archive, since an append-only file last written before the
  window can't hold a message inside it. But a backup restore, an rsync, or
  a new machine populated from a snapshot can leave mtimes that don't match
  when the content was actually written; a file that should be in-window by
  its content can get skipped by its mtime. If you've just restored or
  synced a transcripts directory onto a machine before accruing from it,
  consider passing a `-from` a day earlier than you otherwise would, as a
  margin against exactly this.
- **A message with an unparseable timestamp is dropped, not warned about.**
  `consume` parses `message.timestamp` as RFC3339 and returns immediately on
  a parse failure, the same silent-skip treatment as a malformed JSON line
  (a transcript being appended to while it's read can end mid-line, and one
  bad line must never cost the file's other messages) — but unlike an
  overlong line, a bad timestamp is not counted anywhere. It simply isn't in
  the total, with nothing in the accrual's output naming it. This has not
  been observed in practice; it is a property of the parser worth knowing
  about, not a known-live issue.

### Operator sequence

```bash
carlos ledger carbon accrue       -app platform -account ops            # review the row, confirm
carlos ledger contributors accrue -app platform -account ops            # review the list, confirm
carlos ledger publish -app platform -account ops carbon contributors    # additive; roadmap/milestones stay
carlos ledger check   -app platform -account ops                        # should be clean straight after
carlos ledger verify  -app platform -account bab \
  -url https://status.carlosframework.com carbon                        # anyone can run this
```

Re-run both accruals immediately after: `carbon accrue` should say
`nothing to accrue`, and `contributors accrue` should say `unchanged` — a
non-empty second run of either means something is wrong with dedup, not
expected behavior.

### Browser verification (carbon, contributors — Plan 3)

- `https://status.carlosframework.com/` — the masthead now shows **Ledgers**
  (Carbon, Contributors) beside Operations and Plan.
- `https://status.carlosframework.com/ledgers/bab/platform/carbon` — renders
  typed, with the factors, the running totals, and the honesty string
  (`not_counted`) that says what the kilogram figures don't cover.
- `https://status.carlosframework.com/ledgers/bab/platform/contributors` —
  renders people, initials only, with **zero third-party requests** leaving
  the origin — check the browser's network panel; that emptiness is the
  assertion, not merely a nice property.

**The carbon page's factors line describes the head entry only; the totals
below it span every entry the page has walked.** If Eleven's factors are
ever revised, a newer entry's factors can differ from an older one's — the
page's per-entry rows always show their own entry's factors (ruling 3: they
travel in the payload precisely so this stays honest), but the one factors
line near the running total is the most recent entry's, while the kilograms
it sits above are summed across every period the page has read so far. Two
different scopes on the same screen, on purpose — reading them as the same
scope would misattribute an older period's kilograms to a newer factor set.

## Raw-bucket fallback caveat

If the flagship deployment bucket's public-read prefix has also been
extended from `status/` to `ledgers/` (the operator-gated tofu change noted
in the plan — separate from and not required by anything above), a chain can
additionally be verified straight from the bucket when the status host is
unreachable. On that bucket-hosted copy, the nav's **Fleet** link points at
the bucket root rather than the status host's `/` — this is known and
cosmetic, not a sign anything is broken.
