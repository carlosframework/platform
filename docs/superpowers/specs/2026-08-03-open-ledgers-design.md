# 🤖 Open Ledgers — a platform primitive, and the CARLOS ledger set

**Status:** approved in discussion (Paul, 2026-08-03); this document is the
written form for review.

CARLOS publishes its own working record — carbon, contributors, prompts,
access, roadmap, milestones — at `status.carlosframework.com`, and the
mechanism that publishes it is a **first-class platform primitive** that any
CARLOS-deployed app can use to publish its own open ledgers. This is the
"layer on later as separate specs" extension the fleet-status-page design
(`2026-08-01-fleet-status-page-design.md`) explicitly reserved space for.

The prior art is Eleven's status site (`elevenmessenger/messenger`,
`web/status/` + `tools/` + `deploy/status-publish.sh`, operator doc
`docs/status.md`). Its ledger *content* rules are excellent and carry over
verbatim (§6). Its *plumbing* is the thing this spec replaces: a commit →
publish-script → scp/s3-sync train with a documented history of upload-list
drift, three-step manual accruals, and freshness checks that pass silently
while the real work is owed. Eleven itself already built the escape hatch —
the hash-chained append-only "ledger stream" (its issue #1224) — and used it
for exactly one feed. This spec promotes that shape to the platform.

## 1. Scope

**In:** a generic ledger-stream primitive (`internal/ledger`, bucket layout,
CLI verbs, console-API write path, edge serving); the CARLOS deployment's own
ledgers — Carbon, Contributors, Prompts, Access, Roadmap, Milestones — on the
existing status host; the full Eleven redaction semantics as normative rules;
an `/end-session` skill distributed via `carlosframework/skills`; Haiku
summarisation of the prompt ledger.

**Out (v1):**

- **No Money group.** CARLOS accepts no payments today; the section does not
  exist rather than existing empty. When payments arrive, Eleven's books/
  economics rules (aggregated income only, itemized own-spend in provider
  billing currency) are the template — a future spec.
- **No Music ledger.** Eleven-specific; the primitive can carry it if ever
  wanted.
- **No per-app minted-domain serving.** Consumer app ledgers serve from the
  deployment's status host (§4.4); serving them additionally at the app's own
  `<app>.<sqid>.<apps-domain>` is deferred.
- **No general platform cron.** Accrual tools run where the data lives
  (contributor machines, boxes with existing timers); this spec adds no new
  scheduling machinery beyond one box-side collector timer (§5.4).

## 2. The primitive: ledger streams

A **ledger** is an append-only, hash-chained sequence of public JSON entries
in the deployment bucket, keyed by account and app — never app name alone
(`internal/status/fleet.go` groups by `(account, app)` for the same reason:
two tenants can both run a `blog`).

### 2.1 Bucket layout

```
ledgers/<account-sqid>/<app>/<ledger>/entries/<ts-compact>-<sha12>.json
ledgers/<account-sqid>/<app>/<ledger>/HEAD.json
ledgers/<account-sqid>/<app>/<ledger>/blobs/<sha256>              (§2.4)
ledgers/<account-sqid>/<app>/ledgers.json                          (§4.1)
```

Entry wire shape (adopted from Eleven's stream design, one addition):

```json
{
  "schema": 1,
  "ledger": "carbon",
  "writer": "paul@keymail.dev",
  "ts": "2026-08-03T21:04:00Z",
  "payload": { ... },
  "prev_key": "ledgers/bab/platform/carbon/entries/20260801T...-ab12cd34ef56.json",
  "prev_sha256": "..."
}
```

`HEAD.json`: `{"updated_at", "head_key", "head_sha256", "count"}`.

The chain hashes the **stored entry bytes verbatim** — no canonicalization,
at write or at verify. The writer marshals the entry once, hashes exactly
those bytes, and stores exactly those bytes; a verifier re-hashes the bytes
exactly as fetched and compares. This is deliberate, and it is a change from
the design's first draft (which specified sorted-key canonical JSON both
sides): a canonicalization bug is a hash-break bug, and every verifier in
every language would have to reproduce the same canonical form to agree.
Verbatim bytes make the contract trivially reimplementable — `sha256(the
bytes you downloaded)` — and remove the whole class.

The blob key carries no extension: the edge derives content type from the
object's SHAPE, never from a suffix (`internal/edge/status.go`'s
`ledgerShape`), because a tenant can name a blob whose sha happens to end
`.json`.

The first entry has `prev_key: ""`, `prev_sha256: ""`. `schema` is new
relative to Eleven's shape and follows this repo's wire-shape rule: **all
future changes are additive**; anything written before a change must still
parse.

### 2.2 Writes are CAS on HEAD

Append = `Put` the entry create-only (`ifMatch: ""` → If-None-Match:*), then
advance `HEAD.json` with `ifMatch: <etag read before building the entry>`.
A lost race returns `release.ErrCASConflict`; the writer re-reads HEAD,
re-chains, retries. This is the existing `release.Store` contract
(`internal/release/store.go`) doing exactly what it already does for channel
pointers — no new storage machinery. Entries are immutable once written;
there is no delete verb (the bucket is versioned; publication is forever —
that fact drives the redaction posture in §6).

### 2.3 Who may write: the console API, not bucket credentials

Contributor machines get **no bucket credentials**. `carlos ledger append`
calls the console's CLI API (the PR #25 pattern, `internal/console/apicli.go`):

```
POST /api/cli/apps/{account}/{app}/ledgers/{ledger}/append   {payload}
GET  /api/cli/apps/{account}/{app}/ledgers/{ledger}/head
POST /api/cli/apps/{account}/{app}/ledgers/{ledger}/blobs    (raw bytes)
GET  /api/cli/apps/{account}/{app}/ledgers
POST /api/cli/apps/{account}/{app}/ledgers/publish           {public, ledgers, title}
```

Plan 2 adds one more, additive, route for idempotent accrual: `GET
/api/cli/apps/{account}/{app}/ledgers/{ledger}/entries` — the same
member-gated auth as every route above, a bounded walk of the chain (backing
`carlos ledger log`), so a machine with no bucket credentials can know what a
chain already contains before appending to it. Params: `from`/`from_sha256`
(both or neither, the resume cursor) and `limit` (default 50, max 200);
response `{entries, next, count}`, `next` being the resume cursor or `null`
at genesis.

The account/app pair is in the PATH, not the body — the shape every other
CLI API route in `internal/console/apicli.go` already uses, so
`apiAccountApp` is the one gate and the byte-identical 404 comes for free.
Consequence: **`publish` and `head` are effectively reserved ledger names**,
being literal segments in this URL space (Go 1.22's mux prefers a literal
over a `{ledger}` wildcard). Both remain valid ledger names and are writable
and readable at their own sub-routes; no new route may ever be added where
the two would collide.

`publish` is **additive per ledger**: it adds the named ledgers to the app's
published set and leaves the rest alone, and `-public=false` removes the
named ones, flipping `public` off only when the set empties (§4.1). The
response is the RESULTING manifest, because after a read-modify-write only
the server can say what is public now.

Auth is the same session/token the CLI already holds for ship/promote;
account/app resolution goes through the existing `apiAccountApp` check —
one auth+membership gate, byte-identical 404 for "doesn't exist" and "not
yours". **Membership level: member**, mirroring "member can deploy/promote/
rollback" — publishing an app's ledger is ordinary member work, not
owner-only. The console performs the CAS append server-side (it already
holds bucket write access), stamps `writer` from the authenticated identity
(never client-supplied), and enforces the payload size cap (64 KiB per
entry; larger material goes to blobs, §2.4). Writes do not require the
public opt-in — an account can accrue privately before publishing (§4.1);
only *serving* is gated.

Box-side collectors (§5.4) write through the same code path in-process
(`internal/ledger` directly against the store) — the API is for machines
that hold no bucket role.

### 2.4 Blobs

Some ledgers carry corpus files, not rows — the prompt registry's redacted
transcripts and summary files. These are content-addressed objects under
`blobs/<sha256>`, uploaded via `POST /api/cli/ledger/blob` (create-only CAS;
idempotent re-upload is a no-op, matching Ship's artifact semantics), and
referenced from entry payloads by hash. The chain therefore commits to the
corpus: replacing a published transcript is detectable because its hash is
in a chained entry. This subsumes Eleven's separate hash-ledger-in-another-
repo tamper-evidence mechanism — the chain *is* the tamper evidence.

### 2.5 CLI verbs

```
carlos ledger append             -app <a> [-account <acct>] <ledger> <entry.json|->
carlos ledger blob                -app <a> <ledger> <file>...
carlos ledger head                -app <a> <ledger>
carlos ledger log                 -app <a> <ledger>                    # paged chain walk, newest first
carlos ledger list                -app <a>                             # v1: -app required
carlos ledger verify              -app <a> -account <sqid> -url <base> <ledger>
carlos ledger roadmap publish     -app <a> [-file docs/ledgers/roadmap.json]    # §3.5
carlos ledger milestones accrue   -app <a>                             # §3.6
carlos ledger check               -app <a>                             # freshness/owed report, §7
```

`verify` needs only public reads and must also work against a plain HTTPS
base URL (`-url https://status.carlosframework.com`) so **anyone** can verify
a published chain without CARLOS credentials — an open ledger you cannot
independently verify is a press release.

**v1 narrowing (plan-sanctioned):** `verify` is `-url`-only — there is no
bucket-reading mode, matching §2.3's "no credentials in a terminal", and its
`-account` takes a SQID because the public path is keyed by sqid with no
console to resolve a name against. `list` requires `-app`; the
account-wide listing is deferred. `check` (§7) is not in the first slice.
Verification also pins the walk to the ledger under test: every entry must
name that ledger and every key followed must live under its own `entries/`
prefix, so a chain cannot graft another ledger's history onto itself and
still verify clean.

### 2.6 Serving

The edge's `Kind=="status"` route (`internal/edge/status.go`) currently
serves a fixed allowlisted key→path map from the `status/` prefix with a 60s
cache and stale-serves-while-store-hiccups. It gains one prefix rule:
`GET /ledgers/<sqid>/<app>/...` maps to the same bucket key **iff** the
ledger opt-in manifest (§4.1) marks that app public AND, for everything
below the app level, names that ledger in its `ledgers` array — the array is
the per-ledger allowlist, not merely an index, because an account accrues
chains privately and publishing is per ledger by name (an empty array
publishes nothing but `ledgers.json` itself). Checked from a cached copy on
the same 60s tick, fail-closed (no manifest → 404). JSON and blobs
only, plus the static ledger pages (§4.3) which ship inside the status
site's existing page set. No new timers, no publish train: an appended entry
is publicly readable on the next cache tick. The fleet renderer's lease and
its "no needles ever" pipeline are untouched; the monitoring `metrics/` and
`alerts/` prefixes remain unreachable from any public path.

### 2.7 What is deliberately not here

- **No signing of entries.** Release/channel signing exists because pointers
  command boxes to run code. A ledger commands nothing; its integrity story
  is the public hash chain plus bucket versioning. A signed-ledger variant
  can layer on later without a wire change (additive fields).
- **No renderer service.** Pages are static HTML + JS that walk the chain
  client-side. The one Go renderer in this area (fleet page) stays as-is.

## 3. The CARLOS ledger set

CARLOS's own ledgers publish under the ops account (`bab`), app `platform`,
on `status.carlosframework.com`. Nav groups (extending the fleet page's
masthead): **Operations** (Fleet — existing), **Ledgers** (Carbon,
Contributors, Prompts, Access), **Plan** (Roadmap, Milestones). No Money
group (§1). Eleven's Hardening/Security operations pages are not in this
spec's scope; they layer on the same way later if wanted.

### 3.1 Carbon

Eleven's schema verbatim: `entries[]` of `{period_start, period_end, source,
basis: "measured"|"extrapolated", sessions, output_tokens,
fresh_input_tokens, cache_read_tokens, kg_low, kg_central, kg_high, note}`,
factors block `factors_mg_co2e_per_output_token: {low: 0.1, central: 0.55,
high: 3}`, and the `not_counted` honesty string. `source` is an anonymous
hashed name-pair label, never a hostname. Each accrual run appends one entry
per period; the page sums the chain. The totals block is rendered by the
page summing the chain — the published entry itself carries the per-period
row plus factors and `not_counted`, not a `totals` field.

Accrual: `carlos ledger carbon accrue` (a subcommand of the tool in §5.1)
reads token usage numbers from local Claude transcripts — usage sums only,
never content — computes the period entry, shows it, appends on confirm.
Eleven's documented race ("two long-lived branches accruing the same
window") dissolves: CAS on HEAD makes concurrent accruals collide loudly
instead of silently double-counting, and the second writer re-reads and
re-periods.

### 3.2 Contributors

Eleven's schema verbatim: `{updated_at, repo, metric, contributors:[{id,
kind: "human"|"ai", name, bio, commits, url, avatar, hidden?}]}` — with
`repo` covering the four CARLOS repos (platform, rastrillo, website,
skills), aggregated per contributor across them. Humans from `gh api` commit
authors; AI from `Co-Authored-By` trailers with an `@anthropic.com` email.
`"hidden": true` self-hide honored at generation time. Refresh is
`carlos ledger contributors accrue` — periodic, not session-gated; staleness
costs nothing (no pruning window), so it gets a `check` line but no nag hook.

### 3.3 Prompts

The full Eleven prompt-registry model, ported (§5.1): per-contributor
corpus — a manifest, a per-slug `index.json`, and one `<session>.jsonl` per
published session (redacted prompts, plus a machine-written gist per reply)
— published as blobs (§2.4) with each publish appending one chain entry
carrying the corpus manifest hash. Eleven's `prompts.json` and
`<session>.sum.json` are **not** published: the page reads the index for its
list and one session file on click, so a denormalised prompt document would
publish every prompt a second time, permanently, in a store with no delete
verb, and a session's summary lives on its index row
(2026-08-04-open-ledgers-prompts.md ruling 5). Publishing a machine's registry is **that
contributor's choice**; the tool reads only the machine it runs on; nothing
auto-collects anyone's transcripts.

Redaction is §6 in full — detector chain, fail-closed rebuild, budgets,
tombstones. Summarisation is §8 (Haiku).

### 3.4 Access

**CARLOS boxes have no SSH** — admin access is SSM Session Manager only
(`infra/modules/region-host`). So the access ledger records **SSM sessions**,
with Eleven's published shape kept intact:

- Automatic rows: `{id, operator, start, end, connections, source}` —
  metadata only, published after the session has been quiet ≥20 minutes.
  `operator` maps from the AWS principal via a committed
  `ledger-operators.json` (the analogue of Eleven's fingerprint→name map);
  `source` is a coarse word (`ssm`), never an IP.
- Human why-entries: PR-reviewed files in-repo,
  `docs/ledgers/access/YYYY-MM-DD-<slug>.json` — `{date, operator, window,
  why, refs}` — merged with the automatic rows by operator + window overlap,
  exactly Eleven's join. The why-entry bar carries verbatim: **what, not
  how**; never a credential, email, procedure, or defence map; security-
  sensitive sessions publish as `"why": "(withheld: security)"` — the access
  stays on the record, only the reason is withheld; silence renders as
  **"no summary recorded"**, which is the enforcement.

**Named research task (plan, not spec):** the collector's source — SSM
session history via CloudTrail or the SSM API — must be validated against
the real flagship account (event latency, session-end visibility, principal
attribution) before the collector is built. The published shape above is
fixed regardless of which source wins. Self-hosted deployments that do run
SSH can implement the same shape from sshd journals later; not in scope.

### 3.5 Roadmap

Curated, not generated: `docs/ledgers/roadmap.json` in-repo, seeded from
`docs/superpowers/plans/2026-08-01-roadmap.md` and the specs inventory —
items `{title, state: "planned"|"building"|"shipped"|"deferred", note,
refs}`. Edits ride ordinary PRs; a publish appends the file's new hash to
the roadmap chain (so the public page's history of roadmap *changes* is
itself a ledger). Forward-looking honesty rule: roadmap items are
intentions, and the page says so.

### 3.6 Milestones

Mostly generated: `carlos ledger milestones accrue` collects git tags
(rastrillo v0.1.0…v0.5.0 and platform tags as they appear) and merged PRs
across the four repos into dated `{id, kind, date, repo, title, ref}`
entries, with a small curated overlay file for milestones that aren't a tag
or PR (first real deploy, first self-hosted deployment, first external app).
Append-only by nature — a milestone, once published, happened. `id` is
`"tag:<owner>/<repo>:<name>"` | `"pr:<owner>/<repo>:<number>"` |
`"curated:<slug>"` and `kind` is `"tag"` | `"pr"` | `"curated"`: `id` is the
stable dedup key accrue's chain scan checks against so a re-run never
double-appends the same tag, PR, or curated entry, and `kind` is what the
page groups by.

## 4. Consumer apps: the same primitive, opt-in

### 4.1 Opt-in

Public exposure follows the `StatusNamed` precedent — the app's own
explicit choice, recorded where the publisher reads. A per-app manifest at
`ledgers/<sqid>/<app>/ledgers.json`:

```json
{"schema": 1, "public": true, "ledgers": ["carbon", "changelog"], "title": "Kass"}
```

written via `carlos ledger publish -app <a> <ledger>...`, which is
**additive**: the named ledgers join the set, the rest stay as they were, and
an omitted `-title` keeps the stored title. `-public=false <ledger>...`
removes just those ledgers, flipping `public` off only when the set empties.
The manifest is a set accrued across separate publish calls, so the write is
a read-modify-write with CAS on the manifest's etag — two contributors
publishing two ledgers at once end with both published, not with whichever
was slower. No manifest, or `public: false` → the edge serves nothing for
that app (§2.6), and writes still work (an account can accrue privately
before going public — but §6's rule stands: once public, history is public;
going private again stops serving but does not unpublish the versioned
bucket's past).

**Unpublishing is not a recall.** Flipping `public` off stops the edge
serving within ≤60s (one cache tick), but every entry and blob already
fetched went out with `Cache-Control: public, max-age=31536000, immutable` —
browsers and CDNs may hold it for a year, and anyone who walked the chain
has the bytes. Publication of chain content is effectively irreversible;
§6's posture ("over-withholding is recoverable; publication is not") is the
operative rule, and `public: false` is a tap, not an eraser.

### 4.2 Authz

Member-level, via the console API only (§2.3). The `ops` account's ledgers
are writable by operators like any other app the ops account owns — no
special path.

### 4.3 Pages

The status site ships generic ledger pages: an index per app (reads
`ledgers.json`), a chain browser per ledger, and typed renderers for the
schemas CARLOS itself uses (carbon, contributors, prompts, access, roadmap,
milestones). A consumer app using one of those schemas gets the typed page;
any other ledger gets the generic chain browser. Styling follows the fleet
page's existing assets (`internal/status/assets/`), not the marketing
site's.

### 4.4 Discovery

`GET /ledgers/` on the status host lists public apps' ledger indexes (from
the opt-in manifests, cached on the 60s tick).

## 5. Tooling: Go, in this repo

### 5.1 One accrual tool

**Decision (Paul, 2026-08-03): Go port, not Eleven's Node scripts.** All
accrual logic lives in this repo — `internal/ledger` (chain, canonical
JSON, verify), `internal/ledger/prompts` (registry: parse, redact,
summarise, build), `internal/ledger/carbon`, etc. — surfaced as
`carlos ledger <ledger> accrue` subcommands. One language, the repo's test
conventions, and the redaction engine gets the contract-test treatment
(§6.5). Eleven's `.mjs` tools are the reference implementation for
behaviour, not a dependency.

### 5.2 The prompt-registry port

The heaviest item, ported faithfully from `tools/prompt-registry.mjs`:
transcript discovery, redaction (§6), corpus build, summary caching
(append-only transcripts → cache keys never go stale; cached summaries
**re-pass through current redaction rules** so a category added later
reaches summaries cached before it existed), fail-closed post-build re-scan,
and the blob upload + chain append replacing Eleven's manual `aws s3 sync` +
cross-repo hash commit.

### 5.3 Freshness: `check` tests the real thing

`carlos ledger check` (and the SessionStart hooks, §7) reports **owed
work**, not file age:

- carbon: unaccrued transcript days, with an explicit warning as days
  approach the local transcript prune horizon (~1 week — a missed week is
  lost and must be extrapolated by hand; the check exists to make that
  never-silent).
- prompts: sessions present locally but **absent or unsummarised** in the
  published corpus — closing Eleven's documented gap where a recently
  published corpus with skipped summaries passes silently.
- access: sessions in the collector feed with no matching why-entry.
- exit code is non-zero when anything is owed, so hooks and CI can see it.

### 5.4 The one box-side collector

The access collector (§3.4) runs on the flagship as a systemd timer beside
the existing status timers, writing through `internal/ledger` in-process.
It reads session *metadata* only — never commands, output, or content — and
client-identifying detail dies in the collector (only the coarse source
word survives). Deliberately standalone from the fleet-status renderer,
keeping Eleven's hard-won "one collector's change never gates another"
separation.

## 6. Redaction semantics — normative, carried from Eleven

These rules are lifted whole from Eleven's `docs/status.md` privacy section
and `tools/prompt-registry.mjs`, adapted only where CARLOS's shape differs.
They are **non-negotiable** and enforced in code wherever code can hold
them. The governing fact: the bucket is versioned and public — **everything
published is public, forever**. Over-withholding is recoverable;
publication is not.

### 6.1 The aggregation boundary (all feeds except prompts)

- Aggregates only: counts, sums, band words, booleans. A field must be an
  aggregate over the whole fleet / all contributors, or it doesn't ship.
- **No hostnames, ever** — including canaries. Machine-derived labels are
  whimsical hashed name-pairs (`ada-stargazing`), stable per machine, never
  reversible to hostname, IP, or machine id.
- Band words, not needles, for anything capacity-shaped: the inputs that
  pick the word die in the generator.
- Coarse regions only (continent + country), operator-set; unset is
  omitted, never guessed.
- Contributors: public GitHub identity + self-written bio only; never
  emails; anyone listed can hide themselves.
- Carbon: token usage *numbers* and kg estimates only; never per-session
  data, never content.
- Security-shaped facts (if ever published here): status + count, never the
  name of anything unpatched.
- A source that can't be honestly resolved is **omitted, never zeroed or
  guessed**.

### 6.2 The prompt registry's different bar: credentials-only

The registry publishes transcripts **on purpose** — a contributor's own
working record, whole, as provenance. Hostnames and ops narrative stay
(instance hostnames are public record via Certificate Transparency);
secrets never do. Every redaction is an in-place marker
`⟦redacted: <category>⟧` with a published per-category reason.

Detector chain, in order (structural blocks first, entropy backstop last):

1. `claude-local-md` — gitignored local runbook content, excluded wholesale
   (CARLOS: `CLAUDE.local.md` and any gitignored ops/runbook file), with
   sentinel phrases re-checked post-build
2. `private-key` — PEM blocks, AGE secret keys
3. `binary-payload` — long base64 runs (can't be text-audited for secrets)
4. `api-key` — known key formats (Anthropic `sk-ant-…`, Stripe, GitHub
   `ghp/gho/ghu/ghs/ghr_…`/`github_pat_…`, Slack `xox…`, AWS `AKIA/ASIA…`)
5. `jwt` — signed bearer token shape
6. `url-token` — credential-bearing URL parameter or fragment
7. `email` — addresses stay out of the public ledger
8. `auth-header` — Authorization / X-Api-Key / X-Auth-Token values
9. `env-secret` — assignments named `*TOKEN|SECRET|PASSWORD|PASSWD|
   CREDENTIALS?|APIKEY|API_KEY|PRIVATE_KEY|KEY`
10. `kv-secret` — password/token/secret/credential fields in structured
    output
11. `high-entropy` — long mixed-case+digit runs, redacted fail-closed

**The build is fail-closed:** the tool re-scans its own output with the
identical detector set and refuses to emit the corpus on any surviving hit.
Nothing partial is ever left for an upload step to grab.

### 6.3 Personal budgets and session tombstones

- **Personal redaction budget** (`--personal <file>`): literal strings or
  `/regex/`, one per line (a `/regex/` line also matches itself literally,
  so a path-shaped literal is never silently reinterpreted as a pattern).
  Published as `⟦redacted: personal⟧`, no justification owed, **counted per
  session like every other category — the public count is the budget's
  honesty mechanism.**
- **Session escape hatches** (`--sessions <file>`): `withhold <id> <reason>`
  publishes a tombstone (date, prompt count, reason — no content);
  `omit <id>` leaves only the aggregate omitted count. Reason vocabulary,
  verbatim: `personal-safety` (sharing would cause or attract harm to a
  person), `security` (would reveal secrets whose exposure could cause
  harm), `third-party` (the session centres on an identifiable person who
  didn't opt into the ledger), `beyond-intent` (consequences beyond
  revealing the human's intent — the thing transparency is for).
- **One case is mandatory: centralised-service security.** A session whose
  content could compromise the platform's crown jewels is withheld *whole* —
  credential redaction is not enough when the narrative itself maps the
  defences. CARLOS's list: the console, the edge, the host agent, the
  deployment and data buckets, the signing keys and their SSM paths, and
  the flagship/Tito boxes themselves. The accrual flow includes a sweep for
  hits against this list before every publish; the threshold stays
  deliberately conservative.

### 6.4 Access-ledger bar

Metadata only, publish-on-quiet; the collector never reads commands or
content; client addresses die in the collector. Why-entries: what, not how;
never a credential or email; security-sensitive sessions tombstone as
`(withheld: security)` rather than vanish — unexplained access and
protected access must render differently.

### 6.5 Enforcement

- The redaction engine and every generator get **contract tests** in the
  fleet-status tradition (`internal/status/dryrun.go`): fixture inputs
  containing planted hostnames, emails, per-payer ids, and every key format
  must never reach output; the tests fail the build if one does.
- `carlos ledger <l> accrue -dry-run <dir>` builds the full publish set
  against fixtures with no network, mirroring `carlos status -dry-run`.
- Adding a field to any aggregate feed requires updating the contract test
  first — the test is the published-shape allowlist, not a mirror.

## 7. /end-session

A new skill in `carlosframework/skills` — `carlos:end-session` — modelled
directly on Eleven's (`.claude/skills/end-session/SKILL.md` there), since
that repo is the live distribution channel today (rastrillo's §12 skill
scaffolding, when built, will install it into scaffolded apps
automatically; nothing here waits on that).

Shape (ported, CARLOS-flavoured):

- **Gate A — work finished & pushed:** tasks done or explicitly deferred;
  working trees clean; unpushed commits pushed (scoped to this session's
  branches); this session's PRs merged or stated-waiting; stale worktrees
  removed; never mutate the shared main checkout.
- **Gate B — ledgers accrued:** `carlos ledger check` is the single source
  of owed-ness (§5.3): access why-entry if this session touched a box;
  carbon accrual if owed; prompt corpus build+summarise+publish if owed.
- **Posture:** check and report first; complete mechanical parts only with
  the user's OK; **never** auto-merge, auto-deploy, or auto-publish; never
  echo secrets or capability links. Ends with the owed/clear table
  (✅ / ⚠️ owed / — n/a per line).

SessionStart hooks in this repo's `.claude/settings.json` run
`carlos ledger check` in nag mode (fast, non-blocking, `|| true`), so a
session opens knowing what it owes — with §5.3's guarantee that "owed"
means real owed work, not file age.

Because the skill ships in the public skills repo, a consumer app that
installs the CARLOS plugin gets the same session discipline for **its own**
ledgers — the skill reads `carlos ledger check` against whatever app the
repo it runs in deploys.

## 8. Haiku summarisation

The prompt ledger's summaries are produced by **Haiku**
(`claude-haiku-4-5`), exactly as Eleven does it:

- **Session lines:** ≤90 chars, built only from that session's **redacted**
  prompts (never raw transcripts, never replies); if the session references
  a GitHub issue/PR URL, the line ends with the single most relevant one
  verbatim (rendered as a titled link; the URL doesn't count toward the
  limit).
- **Reply gists:** ≤80-char one-liners for substantial assistant replies,
  batched per call.
- Direct Messages API call with `ANTHROPIC_API_KEY` when present; without a
  key the build falls back to first-line text — **the tool never requires
  AI**. Summaries cache across runs; cached summaries re-pass through
  current redaction rules (§5.2).
- The accrual flow may equally dispatch Haiku subagents over the redacted
  build output (the documented Eleven practice); either path feeds the same
  cache and the same fail-closed rebuild.

## 9. Rollout

1. **Primitive first:** `internal/ledger` (chain, canonical JSON, CAS
   append, verify) + console API routes + `carlos ledger`
   append/head/list/verify + edge serving behind the opt-in manifest.
   Contract tests from day one.
2. **First real chains:** Roadmap + Milestones (curated/generated — no
   redaction machinery needed) publish to `status.carlosframework.com`,
   proving the end-to-end path; status masthead gains the nav groups.
3. **Carbon + Contributors:** accrual subcommands + typed pages.
4. **Prompts:** the registry port with the full §6 engine, Haiku
   summarisation, blob publishing. The largest slice; lands last of the
   ledgers.
5. **Access:** SSM feasibility research task, then the collector +
   why-entry flow + operators map.
6. **/end-session** skill PR to `carlosframework/skills` + SessionStart
   hooks here (can land alongside 3–4).
7. Flagship wiring per the fleet-status spec's own rollout pattern: the
   `status.carlosframework.com` record and public-prefix policy already
   exist for `status/`; the tofu change extending the public prefix to
   `ledgers/` under the same conditions lands in the private infra repo.

Each step is additive; nothing touches the fleet page's existing pipeline.

## 10. Open questions

1. **SSM session-history feasibility** (§3.4) — research task in the plan;
   the published shape is fixed either way.
2. **Carbon factors** — Eleven's mg-CO₂e-per-output-token factors are
   adopted as-is for comparability; revisiting them (or citing a newer
   methodology) is content work, not design work.
3. **Consumer schema registry** — whether typed pages for consumer-invented
   ledger schemas are ever accepted upstream (v1: CARLOS's schemas typed,
   everything else generic browser).

## 11. Provenance

Designed 2026-08-03 from three research passes over: Eleven's status system
(`elevenmessenger/messenger` — `docs/status.md`, `web/status/`, `tools/`,
`deploy/`, the end-session skill, and the issue-#1224 ledger-stream
mechanism this spec generalises); this repo's fleet-status-page spec and
implementation, `release.Store`, scoped-signing, multi-account, custom-
domains, monitoring (#23) and CLI-console-API (#25) work; and the
`carlosframework/skills` repo. Approved in discussion by Paul the same day:
Go port over Node adoption; SSM research as a named plan task; status-host
serving only in v1; no Money section; Music left out.
