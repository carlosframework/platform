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
(Plan 3 — carbon, contributors, `carlos ledger check`), and
`docs/superpowers/plans/2026-08-04-open-ledgers-prompts.md` (Plan 4 — the
prompt registry: `carlos ledger prompts sweep|build|publish`, §6's redaction
and fail-closed re-scan, Haiku summarisation).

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
| `prompts` | `ok` / `owed` / `n/a` / `unknown` | local sessions absent from the published corpus, or published but unsummarised; `n/a` on a machine with no `~/.carlos/prompts/` state — the nag follows the choice to publish, never precedes it (ruling 12) |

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

## Prompts — the prompt registry (Plan 4)

The fourth and last of the open-ledgers chains, and the only one that reads
transcript **content** rather than usage numbers. It is a contributor-machine
command: it runs where the transcripts are, reads only the machine it runs
on, and publishing it is that contributor's own choice (§3.3) — a machine
with no `~/.carlos/prompts/` state hears nothing from `carlos ledger check`
about it, ever.

### What publishes, and what does not

The registry publishes **the prompts a human typed, and machine-written
one-line gists of the replies** — not whole redacted transcripts. Measured on
the plan's own calibration machine over a 7-day window (91 transcript files):

| material | count | bytes |
|---|---:|---:|
| human prompts (`typed`/`queued`/`suggestion_accepted`) | 863 | 0.15 MiB |
| assistant text blocks | 5 687 | 2.49 MiB |
| assistant `tool_use` inputs | 20 510 | 18.32 MiB |
| user `tool_result` + other user lines | 22 130 | 93.67 MiB |
| non-message meta lines | 53 067 | 29.55 MiB |

That machine's whole transcript tree was 872 MiB across 1 643 files, with a
single session at 18.55 MiB against the primitive's 4 MiB blob cap.
Publishing whole redacted transcripts would not fit the cap, would put
multi-GB/year into a versioned bucket with no delete verb, and 99.8% of those
bytes are machine-generated tool output — the material a credential detector
is worst at. **Never published, ever:** raw assistant replies, tool inputs,
tool results, attachments, thinking blocks, or any line the reader could not
positively confirm a human typed (an *absent* `promptSource` excludes and
counts, it is never guessed at as human). This is the plan's biggest ruling
(ruling 1) and the one most worth overturning if you disagree with it — doing
so means raising the blob cap and accepting much larger annual publication
first.

### The loop: sweep → review → build → publish

```
carlos ledger prompts sweep     # read-only, offline: proposes withhold lines
# you edit ~/.carlos/prompts-sessions.txt by hand
carlos ledger prompts build     # offline: redacts, merges, summarises, verifies
carlos ledger prompts publish   # the ONE networked verb: uploads + appends
```

`build` never publishes and `publish` never builds — `-dry-run` exists on
both. Every flagged session from the crown-jewel sweep (below) must carry
one of three dispositions in the sessions file before `build` will proceed
at all:

| verb | what it publishes | when to use it |
|---|---|---|
| `withhold <id> <reason>` | a tombstone only: date, prompt count, one of `personal-safety`/`security`/`third-party`/`beyond-intent` — no content | the session's narrative itself is the risk, regardless of what got redacted |
| `omit <id>` | nothing — not even a tombstone; only the aggregate omitted count moves | you don't want this session on the record at all, tombstone included |
| `reviewed <id> <note>` | publishes normally; the count publishes too, as `security_reviewed` | you read the session's *published* material (not the raw transcript) and judged it safe |

`reviewed` is the one you will use most, and its count is on the record for
exactly the reason the personal budget's count is: an escape hatch with no
honesty mechanism is just a way to make the mandatory check optional.

**The sweep's terms go on the line BEFORE the disposition, not trailing it**
— `control.ParseSessions` refuses any field after a `withhold`'s reason, so a
same-line trailing comment would make the sweep's own output unappendable.
(The plan text originally said "trailing comment"; that was wrong and has
been corrected in the plan document itself as part of this task.)

### The personal budget

`-personal <file>` is your own list of phrases to redact, one per line
(`/regex/` lines redact both the literal text and the pattern). No
justification is owed for an entry — the per-session redaction count is the
honesty mechanism, the same as every mechanical category's count. **Do not
put your own name, or anything that also appears in the corpus's own
structural metadata (the `contributor` field, a source label), into this
list** — `leakscan`'s literal set is built from every personal entry, so a
personal entry that matches text the corpus is *supposed* to carry makes the
corpus permanently unbuildable, not just that one session.

**The sentinel half of §6.2's `claude-local-md` rule has no CLI flag** — there
is no `-sentinels`, so a `CLAUDE.local.md` phrase surviving the block
scanner cannot be swept up by a sentinel list from this binary today. The
personal budget is the operator's actual route to the same outcome, with two
differences: `-personal` redacts only the *matched text*, not the whole
containing string the sentinel mechanism would nuke, and it always
publishes a visible count. If a phrase from `CLAUDE.local.md` needs to be
guaranteed gone rather than merely caught by pattern, add it to `-personal`
directly.

### Known redaction blind spots — read before your first build

The detector chain (`redact`) and the independent verifier (`leakscan`) are
good, not omniscient. These are documented gaps, not bugs to file:

- **Single-case alphanumeric secrets are invisible to BOTH packages, by
  construction.** The class test that spares git SHAs and UUIDs (pure hex,
  or all-lowercase/all-uppercase never mixing case) is the same test that
  spares a lowercase-hex API key or a base32 TOTP seed — neither scanner can
  tell "this run of characters is a git SHA" from "this run of characters is
  a secret that happens to look like one" without knowing what it is. If you
  work with secrets that are single-case alphanumeric, put them in
  `-personal` explicitly; the mechanical chain will not catch them.
- **Unicode-obfuscated keys** (a credential typed or pasted with
  visually-similar non-ASCII characters standing in for some of its ASCII
  characters) survive both scanners — neither does NFKC normalization before
  matching. Not observed in practice; worth knowing if you ever paste from a
  source that could have mangled encoding.
- **Specific redactor misses, chosen and accepted:** a secret inside a raw
  `Cookie:` header value; a **lowercase** `github_token=` (the `env-secret`
  rule's name-class is uppercase-only); a secret inside **single-quoted**
  JSON (the `kv-secret` rule matches double-quoted keys/values only); a
  `password : value` with a space before the colon. All four are covered by
  `-personal` if you know you have one; none is covered automatically.

### The refusal-rate arithmetic — a design consequence worth knowing

`leakscan.ScanDir` refuses the whole build on **one** hit, over the
**cumulative** retained corpus, re-scanned in full on every build, with no
allowlist and no `--force`. Calibrated during Task 3's own fix-verification:
roughly **5 permanent refusal-shaped strings per week** of ordinary work
land in a typical corpus with no way to allowlist them — a `module@version`
string in a prompt, `KEY=value` written in prose (not as an actual secret),
and even a pasted `⟦redacted: …⟧` marker written in prose about the tool
itself are all permanent generators of a scan hit once they're in a session
you build. The only remedy today is withholding or omitting the session that
contains the offending string — there is no narrower unit of refusal. This
is a real design consequence of "one hit refuses everything, forever," not a
defect, and it is worth flagging to whoever owns this plan's direction: a
future revision might want a narrower refusal unit (per-session rather than
whole-corpus) or a reviewed-and-allowlisted-string mechanism. Today, neither
exists.

### The crown-jewel sweep and `leakscan` share a term list — mind the coupling

`docs/ledgers/prompts-crownjewels.txt` feeds **both** the mandatory §6.3
sweep above and `leakscan`'s literal set. That means a prompt that merely
*mentions* a crown-jewel term — for example, the literal string
`ship-app.sh` — makes the corpus **unbuildable** the moment that text is
published, regardless of the sweep's own disposition for that session.
**`reviewed` does not clear this.** `reviewed` only satisfies the sweep's
"every flag needs a disposition" gate; it does nothing to the text itself,
which is still in the published corpus and will still trip `leakscan`'s
literal-hit refusal on every subsequent build. Only `withhold` or `omit`
— which actually remove the content — clear a crown-jewel-literal scan hit.
If a build refuses on a crown-jewel term, look at which session's *published
prompts* (not just which session the sweep flagged) contain that string.

### Local state: back it up like you mean it

`~/.carlos/prompts/` (0700, files 0600) holds the retained **redacted**
sessions, the summary/gist caches, and the publish record. Two things to
internalize before you touch it:

- **It holds strictly MORE than the corpus publishes. It is redacted LOCAL
  STATE, not publishable material.** Two ways, both deliberate:
  - `<slug>/sessions/<id>.jsonl` retains whole `transcript.Turn` values, and
    an assistant turn's `Text` is its **full joined reply text** — the exact
    thing the published corpus exists to keep out (a published assistant turn
    carries a one-line gist and tool names, and `corpusTurn` has nowhere to
    put a reply). Redacted, yes. Retained, also yes.
  - Retention happens **before** the withheld check, on purpose: a `withhold`
    is a publishing decision rather than a deletion, so a later `reviewed`
    can still publish the session after the raw transcript has pruned. The
    consequence is that `<slug>/sessions/` holds the complete content of
    every session you chose to withhold. (`omit` is the disposition that
    retains nothing — it is not read, not retained, and counted only in the
    omitted total. That is what makes it the strongest one.)

  So: back it up, and **protect the backup the way you protect
  `~/.claude/projects`** — same disk, same encryption, same access. A backup
  of this directory is not a copy of the published corpus.
- **It is the only copy of any session the prune horizon has already eaten
  from `~/.claude/projects`.** Delete `~/.carlos/prompts/` and every session
  already built into the corpus — but no longer present on disk — is gone
  from the registry forever. The corpus is cumulative specifically so that a
  pruned raw transcript doesn't silently vanish from the next build; deleting
  the state directory defeats that by throwing away the retained copy.

### The no-key path, and cost

`carlos ledger prompts build` never *requires* an API key. With no
`ANTHROPIC_API_KEY` (or with `-no-summaries`), the build still redacts,
merges, verifies and promotes — every row that already has a cached summary
or gist carries it forward through today's redaction rules, and every row
that doesn't falls back to its first prompt. Nothing about the corpus's
correctness depends on Haiku; only its readability does.

When you do have a key, a full first run over a machine's whole retained
corpus is roughly **1.7M input tokens, under $2** at Haiku 4.5's $1/$5-per-MTok
pricing — cost is not the reason to skip summaries. The build is resumable by
construction (every summary/gist is cached as it lands), and `-max-calls N`
caps a single run's Haiku spend explicitly if you want to spread a large
first run across several invocations rather than bound by wall-clock alone.

### `leakscan` runs twice, on purpose

`build` re-scans the staged corpus before promoting it; `publish` re-scans
the **live** corpus again before uploading a single byte. This is the one
duplicated check in the whole plan and it is deliberate: the build gates
what it *produced*, the publish gates the bytes *actually going up* — which
is the only one of the two that catches a hand-edited corpus, a partially
restored backup, or a stale `build` binary. Do not "optimize" this into one
scan.

**`publish -dry-run` is zero writes, not zero network.** It still reads the
chain's HEAD entry before stopping (to report whether the manifest would be
a no-op) — that read happens before the dry-run short-circuit, by design, so
a dry-run still needs a reachable console and valid credentials even though
it sends nothing.

**A `build-inputs.json` drift refusal is the term-list-grew case, not a
bug.** `build` records the paths and content hashes of `-personal`,
`-sessions` and `-terms` outside the corpus directory; `publish` recomputes
those hashes and refuses if they've moved since the last `build` — telling
you to rebuild. If `docs/ledgers/prompts-crownjewels.txt` picks up a new term
by ordinary PR between your last build and your publish, this is exactly the
refusal you should expect, and rebuilding is exactly the fix.

### A reordered gist batch is wrong forever, and nothing can see it

Known limitation, on the same shelf as the revisit note below. Gists are
batched: one call carries N substantial replies and expects an array of N
lines back, mapped onto the turns **positionally**. `Haiku.Gists` fails the
whole batch when the count is wrong (`len(arr) != len(replies)`), which is
the right refusal — but a **right-length, reordered** array passes every
check there is. Nothing in the array identifies which reply a line describes,
so a batch that comes back shuffled silently publishes the machine's summary
of turn 7 under turn 3.

Three things make it worth writing down rather than shrugging at:

- **It is undetectable by construction.** There is no key to check, no
  ordinal to compare, no second signal. Length is the only invariant on the
  wire and it holds.
- **It is not unsafe, just false.** Every gist is redacted and scanned like
  any other published string, so a shuffle leaks nothing — it publishes a
  true sentence about the wrong turn.
- **It is permanent.** Gists cache on the turn ordinal (a turn's bytes never
  change, so the key never invalidates), the corpus is cumulative, and the
  chain has no delete verb. A shuffled batch is cached, re-published on every
  later build, and wrong on a public page for good. Deleting that session's
  `<slug>/gists/<id>.json` and rebuilding is the only repair, and only if you
  notice.

The fix, if this ever bites, is to make the batch self-identifying — ask for
`{"n": <ordinal>, "gist": "…"}` objects and map by `n`, refusing any response
whose `n` set does not match the request's — which is an additive change to
`buildGistPrompt`/`Gists` and nothing else.

### Haiku over raw `net/http`, not the SDK — a named revisit point

Ruling 9: the registry's Haiku client is a hand-rolled `net/http` caller, not
the official Anthropic Go SDK, because `carlos` is one static binary shipped
everywhere, the build sandbox runs with no module proxy, and the call is one
request shape. **This is explicitly the operator's to overturn** if the
registry ever needs streaming, batching, or tool use against the Messages
API — none of which this plan's Haiku usage needs today.

### Crown-jewel threshold calibration (2026-08-04)

The plan shipped with `DefaultThreshold = 3`, calibrated against a 91-file,
7-day sample of this repo's own recent sessions (35/91 flagged scoring raw
transcripts at threshold 1, 1/91 flagging the published material — the
argument for scoring raw and requiring a disposition rather than
auto-withholding). This task re-ran `carlos ledger prompts sweep` at
thresholds 2–5 over the full local `~/.claude/projects` archive — every
project, the whole retained history, not just this repo's last week — to
check the default against real breadth rather than one narrow sample:

| threshold | sessions flagged | % of 1 778 total |
|---:|---:|---:|
| 2 | 249 | 14.0% |
| 3 | 193 | 10.9% |
| 4 | 135 | 7.6% |
| 5 | 84 | 4.7% |

(Counts only — no term values or session content are reported here, matching
what the sweep itself prints.) The curve is smooth across all four
thresholds with no elbow that argues for a different cutoff, and the
full-archive rate at 3 (10.9%) lands close to the original calibration
sample's order of magnitude once you account for the sample being a narrow,
high-relevance week of work on the ledger feature itself (which mentions
credential-adjacent terms far more densely than an unrelated project would).
**Verdict: keep the default at 3.** It matches Eleven's own deliberately
conservative bar, threshold 2 nearly doubles the operator's disposition
workload for a small specificity gain, and 4–5 under-flag relative to §6.3's
"mandatory, not decorative" intent — a session naming just 3–4 distinct
crown-jewel terms is exactly the kind of borderline case the mandatory sweep
exists to force a human to look at, not skip.

### Operator sequence (needs real console credentials and a real key)

```bash
carlos ledger prompts sweep                                             # review every flag by hand
#   → append withhold/omit/reviewed lines to ~/.carlos/prompts-sessions.txt
carlos ledger prompts build -contributor "Paul Campbell" \
  -personal ~/.carlos/prompts-personal.txt \
  -sessions ~/.carlos/prompts-sessions.txt -dry-run                     # read the table, read the corpus
carlos ledger prompts build -contributor "Paul Campbell" \
  -personal ~/.carlos/prompts-personal.txt \
  -sessions ~/.carlos/prompts-sessions.txt                              # with ANTHROPIC_API_KEY set
carlos ledger prompts publish -app platform -account ops                # review, confirm
carlos ledger publish -app platform -account ops prompts                # additive; the others stay
carlos ledger check   -app platform -account ops                        # clean straight after
carlos ledger verify  -app platform -account bab \
  -url https://status.carlosframework.com prompts                       # anyone can run this
```

**Read the corpus before publishing it.** Open the staged `index.json` and
at least five `<session>.jsonl` files by hand. `leakscan` is the floor, not
the ceiling — it catches credential *shapes*; only a person catches "this
prompt names a third party who did not opt in."

### Browser verification (Plan 4)

- The masthead's **Ledgers** group shows **Prompts**.
- `/ledgers/bab/platform/prompts` renders the session list, the `why` block
  and the redaction strip (every category, zeros included).
- A tombstone (withheld session) renders visibly differently from an
  ordinary row — date, prompt count, a `withheld` chip and the reason word,
  no link, no snippet.
- Opening a session shows prompts and gists — no reply text, ever.
- The network panel shows zero third-party requests.

### The second build and publish must both be no-ops

Re-run `build` with no new sessions: identical manifest sha, zero Haiku
calls. Re-run `publish` immediately after: `prompts unchanged (manifest
<sha12>) — nothing appended`. A non-empty second run of either means
something is wrong with dedup, not expected behavior — the same rule Plan 2
and Plan 3's own re-run checks follow.

## Raw-bucket fallback caveat

If the flagship deployment bucket's public-read prefix has also been
extended from `status/` to `ledgers/` (the operator-gated tofu change noted
in the plan — separate from and not required by anything above), a chain can
additionally be verified straight from the bucket when the status host is
unreachable. On that bucket-hosted copy, the nav's **Fleet** link points at
the bucket root rather than the status host's `/` — this is known and
cosmetic, not a sign anything is broken.
