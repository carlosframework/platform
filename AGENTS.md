# AGENTS.md

Guidance for AI coding agents working in this repository. This is the
canonical agent-instructions file — tool-specific files (`CLAUDE.md`)
are pointers to it, so keep it current *here*.

CARLOS platform — bucket-as-control-plane deployment platform. Design specs and plans
are in `docs/superpowers/{specs,plans}/` here, referenced by path throughout the
code comments; read the spec behind whatever you touch. The deployment roots
live in the private `platform-infrastructure` repo.

## We build in the open (Paul's rule, 2026-12-17)

This repository is public on amadan, and so is everything around it: the
code and its full history, branches before they merge, plans and specs,
discussions, CI logs and the prompt ledger. That is on purpose. Work as if a
stranger is reading, because one can, and deleting something later does not
take it back.

Being open is not a reason to publish what is not ours, or what would hurt
someone. Keep these out of commits, branch descriptions, discussions, test
fixtures, logs and prompts:

- **Secrets**: keys, tokens, passwords, private keys, signed URLs, claim
  links. If one gets out, tell Paul privately at once, and revoke it straight
  away if you are allowed to; removing the text is not a fix.
- **Customers**: their names, hosts, data, usage, outages and commercial
  terms. Say what happened without saying to whom ("a customer's app on a
  box with no key") and use `shop` and `example.com` in fixtures.
- **Other people's personal details**: private email addresses, phone
  numbers, messages they sent us.
- **Security holes that are still open** on a released version. They go in
  the private repo `carlos/security` (`amadan discuss new carlos/security
  ...`), never in a discussion, branch description or commit message here.
  Publish the write-up once the fix has rolled.
- **Business details** that are Paul's to announce: contracts, revenue,
  costs, plans for other companies.

Account IDs, box names and instance IDs are not secrets, but new examples
use placeholders. When you are not sure, ask Paul before you push, not after.

## Delegation policy (Paul's rule, 2026-08-02)

Delegate mechanical work to subagents on the cheapest model that fits, and
have Opus review anything that grants authority or touches production paths:

- **Haiku** — transcription-grade work: the plan contains the exact code,
  single-file mechanical fixes, doc edits.
- **Sonnet** — implementation from a precise brief: 1-3 files, clear
  interfaces, established conventions to follow.
- **Opus** — design judgment, multi-file integration, anything security- or
  production-touching; and the **reviewer** for work in those areas.
- **Fable** — where the tier changes the outcome, not the speed (Paul,
  2026-08-03): implementation whose correctness rests on several interacting
  invariants at once (converge-grade, root-side, fleet-wide blast radius),
  whole-branch final reviews, and deep work that wants a fresh
  full-capability context window. It burns usage budget fastest — never
  spend it where a precise Sonnet brief or an Opus review already fits.

Always name the model explicitly when dispatching; an omitted model silently
inherits the session's (usually the most expensive). A precise brief beats a
capable model — exact values, file paths and interfaces go in the brief.

## Stopping rules (Paul's rule, 2026-10-26)

Work here spins when review rounds have no budget. In October three
sessions ran 22 to 25 days each, one of them made 520 Astra runs, the
region HA 1b-next plan reached review round 13, and `main` holds 508
Astra brief and findings files. Each time Paul found out by asking
"still going?". These rules bind every agent here, Claude and Codex,
sessions and subagents, and the reviewers they brief.

1. **A review stops at the first round with no P1.** This holds for
   specs, plans, tasks and branches. Apply that round's P2 fixes without
   reopening the review. P3s go on a follow-up list on the branch and
   never start a round. A fourth round needs Paul's go: ask with what
   rounds 1-3 found and what a fourth would buy. The count follows the
   design or change, not the file: a revision, a rename, a split into
   two documents, a new reviewer or a session handoff does not restart
   it, so every brief and handoff carries the round history. Two checks
   still apply to the diff the P2 fixes produce, inside the same budget:
   the census, and review of any newly changed security, root,
   termination or production-storage behaviour.
2. **Two rounds in the same fault family: stop fixing.** A fault family
   is the set of findings against one invariant or trust boundary,
   whatever file or symptom they show up in; name that invariant beside
   each finding. When fixes produce another finding in the same family
   two rounds running, do not write a third fix. Offer Paul the choice:
   - refuse the case up front, with a gate before the work starts and a
     report for an operator (hostfiles, `RestorableWithinCap`);
   - cut the feature that produces it (instance policy, live memory
     growth);
   - state the invariant, enforce it in one place, and check it with a
     guard test or a randomized simulation (rootfs, the per-unit lock).
3. **Size per-task review to risk.** A task gets its own Astra or Opus
   review only when it touches a security gate, root or termination, a
   cache, production storage, billing or a redirect. Everything else is
   covered by one whole-branch review before merge.
4. **Never review against unmerged work.** A plan that depends on a
   design still changing on another branch waits until that design
   merges. Region HA's plans were reviewed against the declared
   interfaces of unmerged claim plans, so every claim revision reopened
   them. One design in flight per area.
5. **No dormant feature without a switch-on date.** Every later plan
   touching its packages has to be reviewed against a feature merged
   behind an off switch. Before building one, name what a user gets,
   who is asking for it, and when it switches on. With no answer, keep
   it on its branch. Claims, region HA and nearest-region placement all
   sat dormant on `main`; claims was shelved on 2026-10-25 at spec
   rev 6.34.
6. **Something Paul can see lands first.** Order a plan so its first
   merge changes something a user or Paul can observe. Measurement and
   scaffolding ride with that slice, not ahead of it.
7. **One session per plan, with a finish line.** A session owns one plan
   or a stated slice, and ends when that merges. After three days or
   three context compactions, write the handoff (`amadan branch
   handoff`) and stop; a fresh session picks up from there.
8. **Say so before Paul has to ask.** When 24 hours pass with no merge,
   or rule 1 or 2 triggers, post on the branch's discussion and tell Paul
   in the session: what is blocking, what the last two rounds found, and
   the cut you recommend. The clock starts when the plan or slice starts,
   or at its latest merge; a session handoff does not reset it. Report
   again every further 24 hours.

Review briefs follow `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`,
which carries the round budget and the three-way verdict to the reviewer.

## Operate via API and CLI (Paul's rule, 2026-08-06)

Day-to-day CARLOS administration goes through the console API and the
`carlos` CLI — listing routes, inspecting apps, checking channels, all of it.
Direct AWS access (SSM sessions, S3 console, aws CLI) is reserved for work on
the platform itself: building CARLOS internals, provisioning infra, debugging
below the API surface.

If a day-to-day task has no API/CLI command, that is a product gap, not a
license to drop to AWS: plan and build the command (or file the gap) instead
of working around it. Box-local-only counts as a gap too. (2026-08-06:
`carlos instances` lists routes but only by opening the registry DB on local
disk, so an agent went to Systems Manager to run it — the missing API-backed
remote form was the bug.)

The design-side corollary (Paul, 2026-08-08): **every `carlos` command is
designed for a user with no access to the underlying infra and no box
commands.** The command alone must complete the job — no follow-up SSM
session, AWS console visit, or on-box verb may be required for it to
deliver or verify its result.

## Production infrastructure needs scoped approval (Paul's rule, 2026-09-15)

Before creating, changing, or deleting infrastructure resources or records in
production or shared accounts, or under a real company or customer domain,
get explicit user approval for the scoped work. This includes temporary
experiments and applies through every interface: DNS, SES identities,
configuration and tenants, IAM users, roles, policies and credentials,
queues, topics, buckets, compute, and related resources.

Prepare a concrete plan before asking for approval. State the account and
region, domains, exact resource changes, purpose, permissions and traffic
effects, expected cost, duration, and cleanup and verification steps. One
explicit approval covers the complete scoped experiment and its cleanup; do
not ask repeatedly for each API call. Existing explicit scoped authorization
and routine, preauthorized deployment workflows remain valid. Ask again if
the work materially expands the approved account, region, domain, resource
type, permissions, traffic, cost, or duration.

Read-only investigation and local mocks may proceed without approval. Live
tests may run unattended within an explicitly designated sandbox scope with
restricted permissions and automatic expiry. A sandbox domain alone does
not authorize IAM or other account-level changes in a production or shared
account; those still need scoped approval. A name beginning
with `spike-`, a planned cleanup, working credentials, or a generic instruction
to implement or test does not constitute approval or designate a sandbox.

This rule supplements the AWS access rule above and applies to subagents.
Pass the approved scope to delegates so they can check their work against it.

The rationale is concrete: on September 15, an SES spike created
`spike.teamtito.com`, DNS records, IAM credentials, and messaging in Tito's
production account. It was removed minutes later, but cleanup does not
substitute for approval.

## Every change lands through a reviewed branch on amadan (Paul's rule, 2026-08-10; amadan made the source of truth by Bill, 2026-09-24)

**Nothing reaches `main` except through a branch landed on amadan.** No
local merge to `main`, no direct commit to `main`, no fast-forward "it's
only a docs change" — every change, however small, goes up as a branch
and lands through `amadan branch merge`. That includes doc-only edits,
one-line fixes, and revert commits.

**amadan (`carlos/platform` on amadan.net) is the source of truth.** Its
`main` is the real one, its CI is the only CI, and its branch description
is where a change's context lives. GitHub is a mirror of it: do not open
pull requests there, and never merge there. (Until 2026-09-24 this rule
said "through a PR" and pointed at GitHub, while the issues rule below
already said `main` lands through `amadan branch merge`. Both were
followed, and GitHub-first merges ran CI only after the merge. That
contradiction is what this rewrite removes.)

The steps, for agents and people alike:

1. **Push the branch to amadan.** The push is what triggers CI. The remote
   may be named `amadan` or `origin` depending on the checkout; it is
   whichever one points at `amadan.net`.
2. **Describe it** — what changes, why, how it was tested and reviewed.
   This is the pull request's job and it carries the same weight:

       amadan branch describe carlos/platform <branch> -body -

3. **Land it as one commit** with `amadan branch merge -squash` (Paul,
   2026-09-22: no branch histories on `main`). The hub squashes, so
   don't squash or force-push the branch yourself. The message says what
   the change is and why. The iterations are not lost: the branch page
   keeps its commits, description and reviews after the merge.
4. **Land it once CI is green on the tip:**

       amadan ci status carlos/platform -branch <branch>
       amadan branch merge carlos/platform <branch> -squash -expect <full 40-char tip> -message "..."

   The merge refuses a branch whose CI is not green (exit 2) and, with
   `-expect`, one that moved after you checked it. That ordering is the
   point: a red run stops the merge instead of landing on `main` as an
   incident to clean up.

**Merging is fine** (Paul, 2026-08-16, clarifying an earlier wording that
read as a blanket ban and cost a session a round trip). The rule is about
how work REACHES `main`, not about whose hand lands it: the described
branch has to exist, so that it can carry the context, the iterations and
the review. Once it is green, `amadan branch merge` is an ordinary step.

Use the judgement the rest of this file asks for: a branch that is still
collecting review, that is gated on something, or whose diff you would
want a second pair of eyes on, waits for a person.

## Work is tracked on amadan, not GitHub (Paul's rule, 2026-09-05)

**Do not open issues on github.com/carlosframework/platform.** Not for a
bug you hit, not for a follow-up you noticed while doing something else,
not for a "just so it's written down somewhere" note. That tracker is
closed for new work.

Everything goes on amadan instead, as a discussion on `carlos/platform`:

    amadan discuss new carlos/platform -title "..." -body -
    amadan discuss list carlos/platform          # what's already there
    amadan discuss show carlos/platform <id>
    amadan discuss reply carlos/platform <id> -body -

Give it a type — `Issue`, `Feature Request` or `Idea` — with
`amadan discuss type`, or leave it untyped and let a person label it.
`amadan discuss types` lists what this repo uses.

The reason is that a tracker nobody reads is worse than no tracker. CI
moved here on 2026-08-24 and `main` lands here through `amadan branch
merge`; GitHub issues were the last thing left pointing somewhere the
daily loop had stopped looking. 110 open ones had accumulated by
2026-09-05, and triaging every one against `main` found 20 already
fixed — several of them by work that cited the issue number in its own
comments and still never closed it — plus one duplicate. The remaining
89 were migrated to discussions that day, each carrying its full
original text, and all 110 were closed on GitHub with a comment saying
where it went and why.

That ratio is the argument. Roughly one issue in six was answered
without anyone noticing, which is what a tracker looks like when it has
stopped being part of the loop.

Reading the old ones is still fine and often useful — code comments cite
them by number constantly (`issue #195`, `(#152)`), and those citations
are historical references, not an invitation to reopen anything. When a
comment cites a GitHub issue that is still real outstanding work, it now
has a discussion too; cite that alongside it rather than renumbering
anything.

## Build & test

- `go build ./...`, `go vet ./...`, `go test ./... -count=1` — all clean,
  every package (21 as of 2026-08-08; the count grows), before any commit
  lands.
- `gofmt -l .` clean over the whole tree — `make test` checks it, and the
  three pre-existing unformatted files that used to be exempted are gone.
- **`.amadan/ci.d/` is the only CI this repo has.** The GitHub workflow
  that used to run this gate was deleted on 2026-08-24, once the amadan
  steps covered everything it did and more; `.amadan/README.md` records
  what each step descends from, and `.amadan/ci.d/10-gate`'s header
  records why the switch was safe. `10-gate` is `go build ./...` beside
  `make test`, so CI and what you run locally are one definition rather
  than two that can drift. Every other check is a script in
  `.amadan/checks/`, and `.amadan/ci.d/20-checks@10` runs them after the
  gate as shards of one step, side by side (amadan runs steps in order and
  a step's shards at once). A red gate still stops the run before they
  start; a red check fails its own shard. A new check goes in that
  directory and in the step's list, whose fence holds the shard count to
  the list.
- **`make test` splits the slowest packages' tests across processes**
  (`.amadan/test-gate.sh`, `TEST_SPLIT`). Each shard is its own process,
  so a test must not depend on another top-level test having run first
  in the same process. Shards are dealt by `.amadan/test-weights.tsv`;
  refresh it when the gate's shard times in the CI log drift far apart.
  The easy way is one push with `GATE_WEIGHTS=1` set in
  `.amadan/ci.d/10-gate`: the gate then prints a new file measured on CI
  itself (`.amadan/test-gate.sh` header). A test missing from it still
  runs. The gate's last line says how many cores it kept busy, which
  tells you whether more shards would help.
- **CI is triggered by a push to amadan, not by GitHub.** Nothing on
  GitHub runs a build. A branch that exists only on GitHub has been gated
  by exactly nothing. Read a branch's verdict with
  `amadan ci status carlos/platform -branch <branch>` (exit 0 pass, 1
  fail, 2 pending, 3 no status yet) before calling it green.
- **After a merge, read `main`'s run too.** Each branch was green against
  the base it was cut from, not against what landed beside it. And
  `race`, `staticcheck` and `govulncheck` run only on `main` (since
  2026-12-12; `.amadan/README.md` says why and how to run them on a
  branch), so `main`'s run is the first to show their findings. A red
  `main` is worth knowing about the same day. On 2026-08-31, when merges
  still happened on GitHub, amadan's `main` was 86 commits and three days
  behind, and the gate had not run on `main` once in that window; landing
  on amadan is what ends that.
- **GitHub follows amadan.** If GitHub's `main` is behind amadan's after a
  merge, fast-forward it from amadan; never the other way round, and
  never with anything that is not already on amadan's `main`.
- **The OpenTofu module tests run in CI**, beside `make test` in
  `10-gate` (`make tofu-test` locally): every `*.tftest.hcl` under
  `infra/`, mock providers only, AWS credentials unset. A new module or
  test directory is found by walking the tree. tofu (1.13.9) and the AWS
  and archive providers are pinned by sha256 and come from our CI mirror,
  never a public registry; `.amadan/opentofu.sh`'s header has the pins
  and the rules. OpenTofu before 1.13 cannot load region-host's tests
  (instance keys in `override_data` targets), so a local 1.12 `tofu test`
  there fails to load, not to pass. With tofu on PATH in CI, Go tests
  that shell out to it fail rather than skip when it is missing
  (`groupGuardBinary`).
- The `staticcheck` check runs `make staticcheck` (v0.8.2, pinned): the `SA`
  bug checks, with the families still off listed in `staticcheck.conf`.
  It is green only with no output at all, and it is not part of
  `make test`. A deliberate case takes `//lint:ignore <check> <reason>`
  on the line above the one staticcheck reports; it ignores `//nolint`.
  `make test` also vets with `-tags rootrunner,carlos_cutover_witness`,
  so the root-runner tests must compile even though only the root runner
  runs them.
- The `govulncheck` check runs `make govulncheck` (v1.8.0, pinned) over this
  module and `launchctx`. It fails on a vulnerability the code calls
  unless `.amadan/govulncheck-exceptions.tsv` lists it (id, expiry,
  reason), and on an exception that has expired or no longer matches
  anything. Imported-only and required-only findings are printed, not
  fatal. It needs `vuln.go.dev` and the module proxy; `.amadan/README.md`
  has the details.
- The `race` check runs `make race`: `internal/edge`, `internal/activator`,
  `internal/rootaws`, `internal/systemd`, `internal/inference` (gates,
  pumps and the queue are real concurrency) and `internal/host`'s tests
  named for a loop or a lease, under `-race`, sharded by `.amadan/test-gate.sh` (`GATE_RACE=1`,
  `RACE_SPLIT`, `RACE_ONLY`, `RACE_SKIP`). It needs cgo and a C compiler. A test
  in edge, activator or host that reads the standard log uses its
  package's `captureLog` (a locked buffer; host also has
  `captureLogBuffer`), never a plain `bytes.Buffer`, and a goroutine a
  test starts ends before the test does. An activator test changes a
  package-level setting only with `setKnob` and builds its Service with
  `newTrackedService`, so the restore waits for the test's wakes. A
  subtest may not change one while a Service it does not own runs (its
  parent's, or one it built first): `setKnob` fails it, and the setting
  goes in the parent, before the parent builds anything. Test code such
  a test can reach starts goroutines with `goTracked` (timers with
  `afterTracked`), never `go`, `time.AfterFunc` or a `Go` method, so the
  restore waits for them too;
  `TestKnobTestsStartNoUntrackedGoroutine` enforces it.
  `internal/lease` is out for now (`.amadan/README.md` says why).
- The `gitleaks` check runs `make gitleaks` (v8.30.1, pinned) over the tracked
  files through `scripts/gitleaks-gate`, which first proves that planted
  keys are still reported. A real finding is removed, and rotated if it
  was ever live. A fake a test needs is allowed by exact value in
  `.gitleaks.toml`, scoped to its files; `gitleaks:allow` comments and
  `.gitleaksignore` do not work here. The census test files and the design
  checklist that `scripts/gitleaks-gate/notscanned.go` names by exact path
  are not scanned at all: they hold sha256 digests of source, not secrets,
  and a key committed in one would not be found. A new census file that
  turns the step red with digest findings is added there by its exact
  path. `.amadan/README.md` has the details.
- The `cross` check adds `GOOS=darwin`/`windows`/`linux-arm64` compiles, one
  per shard. **The gate is not Linux-only**: `internal/host` is linked
  into the CLI, which people run on Macs, so a Linux-only type assumption
  breaks `go build .` for them. Cross-compiling is enough to catch it —
  no Mac required.
- Sandbox note: leave `GOCACHE` at its default; the machine policy bans
  pointing it anywhere else, `/tmp` above all. If the sandbox makes the
  default cache read-only ("read-only file system" from the toolchain is
  the tell), run the go command with the sandbox off. `GOFLAGS=-mod=mod
  GOPROXY=off` still apply.

## Writing Go here (Paul, 2026-11-17)

These come from the 2026-11-16 code audit (#1123) and the code-health
plan (`docs/superpowers/plans/2026-11-16-go-code-health.md`). Each
names what holds it. "The ratchet" is `make code-health` (CI's
`code-health` check, `TestCodeHealth` in `internal/codehealth`): the
counts in `.amadan/code-health.tsv` can only go down (its header and
`.amadan/README.md` say how). It is not part of `make test`; run it
before pushing a branch that touches Go.

- **Network calls carry a deadline; AWS clients come from
  `internal/rootaws`.** `TestAWSClientsAreBounded` (internal/rootaws)
  fails an AWS client in the root binary that skips the bounded
  transport; `TestEveryEdgeServerSetsIdleTimeout` (internal/edge) fails
  an edge `http.Server` without its timeouts.
- **A function that has a `ctx` passes it on.** A detached
  `context.Background()` carries a comment saying why. The ratchet holds
  database calls with no context (`db-no-context`, every package) and
  `context.Background`/`TODO` in internal/host (`host-context`).
- **New CLI commands return errors; they do not call `log.Fatal`.** The
  ratchet holds `log.Fatal*` and `os.Exit` in the root package
  (`fatal`).
- **New tests wait on a signal or a seam, not `time.Sleep`.** The
  ratchet holds test sleeps (`sleep`).
- **Errors are compared with `errors.Is`/`errors.As`** and wrapped with
  `%w` when a caller might branch on them; never match `err.Error()`
  text. No guard yet: review holds this one.
- **A function past 300 lines of code, or a file past 3,000, is split by
  concern** in the branch that would grow it. Comments and blank lines
  are not counted, so a safety explanation never costs anything, and
  deleting comments to fit is not a split. The ratchet holds both
  (`func-lines`, `file-lines`).

When the ratchet fails, fix the code. A rename or a move to another
package keeps its allowance with `make code-health-record
MOVE='<old>:<new>'`. A deliberate raise is a hand edit ending in
`# raised: <reason>`, which CI's `code-health-record` check tests
against the merge base. After removing offences, `make
code-health-record` lowers the record; it never adds or raises a line.

## Console mockups use the kit (Paul, 2026-11-08)

Console mockups and new console UI are drawn in the real console, not in
hand-rolled wireframes: start from `docs/console-mockup-kit/shell.html`
(how: `docs/console-mockup-kit/README.md`) and build from the components in
`docs/console-styleguide.md`, which also holds the console's house rules.
A mockup in its own CSS looks like a prototype and is not acceptable for
review. `TestConsoleStyleguideClassesExist` fails when the guide names a
class the console CSS no longer defines; regenerate the shell with
`make console-mockup-kit` when the console's CSS or header changes.

## Every UI change gets a UX pass (Paul, 2026-11-11)

Anything that adds to or changes what a person sees (a console page or
section, a CLI's human-readable output, an email) gets a UX pass before
it is reviewed or built. The bar: it looks presentable, and a person
understands what the screen is showing at a glance, without having to
think hard or read much.

- **Lead with the state.** The first thing on screen answers the
  person's question ("is this OK?", "how much?", "when?") as a status,
  a number or a time, using the styleguide's tiles, stat tiles and
  chips. Explanation comes after it, short, or behind a disclosure.
- **Show, don't narrate.** Prefer label and value pairs, tiles and
  tables to sentences. If a fact needs a full sentence to be understood,
  the layout is probably wrong.
- **Little reading.** Someone should know what the screen shows after
  reading about a dozen words. One idea per element, plain words, no
  internal terms.
- **Problems are visible at a glance.** A gap, failure or warning shows
  as a state (a chip, a tile colour, a banner), not buried in a
  paragraph.
- **Group by the person's question**, not by how the system is built.
- **Do the pass in the kit.** Mock the screen in the mockup kit (above),
  look at it at 390 px and desktop width, light and dark, and fix what
  reads badly before anyone else sees it. The `impeccable` skill's
  critique and distill passes are the tool for this.
- **Before the copy review.** Copy is reviewed in the layout it will
  ship in, so the UX pass comes first.
- **In plans.** A plan with UI work has a UX-pass step before its copy
  review and build tasks. A review that finds a wall of text sends the
  screen back for another pass.

## The census: the reviewer decides (Paul, #369 2026-10-24; #280 2026-10-25 and 2026-10-26)

`TestPlan14RootReadCensus` (`internal/provision`) fails when a branch
changes the root binary's source: a unit that reads root-owned state, or
any byte of a file in scope. Every such change needs an independent
reviewer's approval before the merge. Paul no longer rules on census
units (#280, 2026-10-26): the reviewer decides every class, and nothing
escalates to him.

### What is in scope

Every file of every package in `go list -deps .` from the module root for
`GOOS=linux` on amd64 and on arm64, joined, whole bytes: every file either
architecture compiles, every file those packages embed (root's units in
`internal/host/units` among them), and the non-Go files the scanner takes
beside them. Also every regular file under `infra/` and
`internal/host/units` whatever its extension, Markdown aside (user_data,
the units and scripts it installs, and the IAM that decides who writes
what root reads). Out: the console binary's own packages (`cmd/console`,
`internal/console` and its templates), `scripts/`, and files built only
for other systems. Today that is 106 of 134 packages and 123 envelopes.
To check a file:

```
GOOS=linux GOARCH=amd64 go list -deps -f '{{.Dir}} {{.GoFiles}} {{.EmbedFiles}}' . | grep "$PWD"
GOOS=linux GOARCH=arm64 go list -deps -f '{{.Dir}} {{.GoFiles}} {{.EmbedFiles}}' . | grep "$PWD"
```

`TestCensusScopeIsTheRootBinary` fails if a package or embed of the root
binary, a file a terraform file installs, or a file a unit's `Exec` line
runs has no fingerprint. It also refuses cgo: no package of the root
binary may hold cgo files, since releases and the census build with
`CGO_ENABLED=0`.

The census pins source, not data. A change to code in scope that writes
files or records root later reads (agent code in `internal/host`, say)
needs a card like any other. What the census cannot establish is where
data on a box came from at runtime: a root read of a path an agent, an
app or a tenant can write is the reviewer's to check.

### Getting a change approved

1. `make census-card` prints what changed and writes nothing.
2. Write a CLAIMS file: `<file>:<unit><TAB><what changed, and which read
   was added if any>`, one line per changed unit. A removed or left
   unit's claim is optional.
3. `make census-propose NAME=<branch> CLAIMS=<file>` writes the overlay
   (`testdata/plan14-root-reads-<NAME>.tsv`), its chain line and the card
   (`docs/superpowers/notes/census-proposal-<NAME>.md`), for every class:
   - `body`, `sites`, `reads`: the unit keeps its disposition, re-frozen
     with the claim;
   - `new`: a unit with no row, written `legacy`, `accepted-legacy`,
     frozen. A unit moved whole (renamed, or moved to another file) is a
     removal and a new unit to the census; record it as one transfer by
     starting the new unit's claim `moved from <file>:<unit>; `. The new
     unit then carries the removed unit's disposition and basis, re-frozen
     with the claim, and the removal names where it went. Only a frozen
     `legacy` unit can move this way: census-propose refuses any other
     source class (an authority unit's obligations, J4's caller check
     among them, follow its old key), so such a move stays a removal and
     a new unit, decided apart;
   - `quiet`: still declared, reads nothing now: retired while it reads
     nothing;
   - `removed`: gone from the tree, `@removed ...;absent;`; it fails if
     the declaration comes back anywhere, in scope or not. A deleted
     directory's envelope is retired with `@coverage <dir> -`;
   - `left`: still in the tree but no longer in the root binary,
     `@removed ...;left;` and `@coverage <dir> left`; back in scope it is
     `new`;
   - `envelope`: re-pinned; `other`: only the registry schema is closed
     (`@fields`), anything else fails the proposal and needs a test fix.

   It checks that the overlay leaves the census clean, and writes nothing
   otherwise. Rerun it with the same NAME after more changes.
4. Brief the reviewer from `docs/superpowers/reviews/REVIEW-BRIEF-TEMPLATE.md`:
   a model from the other family than the author (Astra for a Claude
   author, Opus or Fable for a Codex one). It reads the card and the
   branch's diff against main on the amadan.net remote and gives a
   verdict for every unit and envelope, citing the lines it read. It
   rejects, as a finding the author fixes, if the change lets root open,
   run, query or follow anything it did not before from a path or input
   a tenant, an app or a box agent can create, write or name; if it
   weakens a check, refusal, validation, argument or environment root
   relies on; if a new disposition is wrong for the unit's reads; if a
   removed or left unit moved rather than went; or if the diff cannot
   settle any of these. Otherwise it approves. Record the verdict on
   #280 with the reviewer and the tip. The round budget in "Stopping
   rules" applies.

### The base, the archive and J4

The chain starts from `testdata/census-base.tsv` (seal `rootReadBaseSeal`):
the old chain's effective inventory narrowed to the scope on 2026-10-26,
rows and freezes byte for byte, envelopes pinned afresh.
`TestCensusRebaseCarriesDispositions` checks its exact membership against
`testdata/census-base-scope.txt`. The old base and its overlays are in
`testdata/archive`; nothing new goes there.

J4 (`TestPlan14RootInputInventoryCoverage`) checks its archived inventory
(the overlays up to `activation-tools`) for rows still in scope: a
production caller and the family's witness tests. A row out of scope is
reported as `left-scope` and not checked. A row is retired when the chain
no longer carries it and the tree no longer declares it. A family's
witnesses stay required while an in-scope authority row of the chain
names it.

The record-write census (9B8, the `*_census_test.go` inventories) is
unchanged.

## Rules this repo has paid for

- **A rule stated as an absence can only be checked by looking for the absent
  thing, and cannot see a second door.** (2026-09-04, object-storage scanning.)
  Every scan verdict rests on the app being unable to tag its own object, and
  that was enforced by keeping `s3:PutObjectTagging` out of the app's Allow —
  stated in capitals in `storePolicyJSON`, and asserted by a helper that
  searched the policy for the string `"s3:PutObjectTagging"`. Correct, enforced,
  and insufficient: **there are two ways to tag an object**, and the second —
  `x-amz-tagging` on `PutObject` — names no action at all, so no search for an
  action name could ever have found it. Against MinIO the pre-tagged upload
  succeeded, and an explicit `Deny` on `s3:PutObjectTagging` did not close it;
  only a `Deny` on `s3:PutObject` conditioned on `s3:RequestObjectTagKeys` did.
  A second hole in the same property survived that fix: an app filling the
  ten-tag budget with its own tags made its objects permanently *unmarkable*,
  so the `enforce` Deny — which keys on the tag being present — never engaged.
  So: **`s3:PutObjectTagging` must never be in the app's Allow, and its absence
  is not the property.** The property is "this credential cannot put this tag,
  by any route", it is asserted against a real server in
  `TestDeliveredContractMinio`, and a policy change is not done until that test
  has been watched to fail.
- **When a storage shape changes, the consumer list is everything that PARSES
  the shape** — not everything that calls the API. (Learned three times.)
- **A new `carlos` command is not done until `docs/site/cli.md` names it.**
  `internal/docsite` reads the command tree's projection (`parity/cli.tsv`)
  and fails the gate over a command with no heading on the CLI page, over a
  fenced example running a verb that no longer exists, and over a `/docs`
  link whose page or `#fragment` does not resolve. The check is a heading and not a substring on purpose: `route` is
  a prefix of `routes`, and a substring check let a deleted section pass. The
  corpus is rendered by `carlosframework/website`, which vendors a copy — so a
  change here reaches the site only after that repo re-syncs and ships.
- **A new CLI command, subcommand or console route declaration is not done
  until `parity/parity.tsv` has its row.** This covers a new `carlos` command
  or subcommand and a new `routeDecls` entry in
  `internal/console/routedecls.go`; the row lands in the same branch. When a
  branch closes a gap, move its row to `both`.
  `TestParityTableCoversConsoleRoutes`, `TestParityCLIPaths`,
  `TestParityCLIAudience`, `TestParityMCPColumn`, `TestParityTableIsValid`
  and `TestParityPageIsCurrent` enforce this. Run `make parity-doc` after
  editing the table or the command tree. The CLI tests check every command
  in the registry's projection, `parity/cli.tsv`.
- **A word that selects code is a `clireg` node** in `commands.go` or its
  package's subtree, with its `parity/parity.tsv` row in the same branch. A
  leaf compares arguments only to its declared enum values, flag spellings
  or ordinary value checks, never to a word that picks different behaviour.
- **Wire-shape changes are additive**: live pointers/manifests exist in
  production buckets; anything written before your change must still parse.
- **Production channel names are pinned in tests**
  (`internal/release/laddercheck_test.go`) — the fleet runs on `canary/*`
  channels today; a ladder change that refuses them stops deploys.
- **Adoption swaps a symlink; it does not restart processes.** Order is:
  promote → adopt → restart. Long-running units (console, keymail relay) need
  the restart; hibernating tenants pick it up on wake.
- **A route's Channel and Environment belong to its instance record** once the
  route is `Provisioned` (main, 2026-08-10). The provisioning reconciler
  converges both from `apps/<sqid>/<app>/instances/<host>.json` on every pass,
  so a `carlos route -channel` on the box lands and is reverted within seconds
  of the next serial bump — `carlos route` refuses both axes on such a row and
  names the record. Reconcile also ADOPTS an existing route whose shape matches
  an appearing record, which is how the fleet gets backfilled with no box
  commands. Adoption stamps `Provisioned`, and `Provisioned` is the one
  condition that GRANTS the removal phase authority over a row (the loop also
  gates on region/pool scope and on the record being gone) — so adoption is an
  authority transfer,
  and the shape match is what stands between a backfill and a retired
  production route. It refuses any row carrying a column the record cannot
  express (`Backing`, `Tunnel`, `Caps`) or owned by another pass (`Platform`,
  `Canary`).
- **A ResponseWriter wrapper that edits headers needs its own header map.**
  Wrappers in `internal/edge` embed the writer below, so `Header()` is ONE
  shared map from handler to connection — and `maybeStore` caches
  `rec.Header().Clone()`. The gzip wrapper (`internal/edge/compress.go`) keeps
  a private map and writes `Content-Encoding` only to the real writer's; on the
  shared map it would have stored an identity body labelled gzip and served it
  to every later visitor. Two corollaries it paid for: a header set AFTER
  `WriteHeader` is a TRAILER, so the wrapper must sync late additions down or
  it silently eats them; and canonical for `ETag` is `Etag`, so a raw map-key
  comparison spelled `"ETag"` matches nothing. Ordering is load-bearing too:
  recorder ABOVE the compressor (cache stores identity), usage counter BELOW it
  (tenants are billed for wire bytes), wrap site AFTER the upgrade branch.
- **One credential reads across accounts: `moderator`** (accepted by Paul
  2026-12-23, `docs/superpowers/specs/2026-12-23-operator-review-and-suspension-design.md`
  §7). An agent that watches for abuse holds it. Its limits: only an owner of
  the ops account mints one, in the ops account; it expires 90 days after its
  mint or last rotate; it stops at the doors when its minter stops being an
  ops owner; it reaches `/api/cli/operator/` and nothing else, and no other
  role reaches those doors, `admin` included (`TestModeratorDoors`). The doors
  return no IP address, token, setting, log or app data, and put everything a
  customer can choose under a key named `untrusted`
  (`TestOperatorDoorsMarkUntrusted`): a new field a customer can write goes
  there too. It may also stop an account, a person or an app, and restore
  what it stopped itself, within limits the console enforces
  (`moderatorMayAct` in `internal/console/opactions_policy.go`): only while
  `CONSOLE_MODERATOR_POLICY` sets a daily limit, over a rolling 24 hours for
  every moderator credential together; only with evidence; never the ops
  account, an operator or an account one belongs to, a paying or sponsored
  account, a platform account or its customers, or anything on the policy's
  protected list; and only if an ops owner can be emailed about it. The
  owner's own email is held, and no credential can send it. It never deletes
  anything. The policy is private: keep real values out of the repo. Widening
  any of this needs Paul.
- **A new console door says what it does for a suspended account.** A route
  that changes something and has no `{account}` or `{sqid}` in its path needs
  an `Off` class in `internal/console/routedecls.go`: `offRefuse`, `offOwn`
  when the handler learns the account later and calls `refuseSuspended`, or
  `offAllow` with a reason. A route that names its account is refused by
  default, and a GET stays open. A new kind of host, email, push or storage
  access must be covered by `convergeActions`, or a suspended account keeps
  it.
- **A credential never mints a credential, with two exceptions.** The
  services, instance-token, door-key and email-credential doors are closed to
  every role (`closedDoors`, `mintDoors` in
  `internal/console/svcroutes_test.go`), so no credential can mint, rotate or
  revoke one. The first exception is the platform door
  `POST /api/cli/platform/{account}/customers/{customer}/credentials`
  (platform accounts spec §6.2, accepted by Paul 2026-11-19). Its limits:
  only the `platform` role reaches it; what it mints is bound to one customer
  account linked to that platform; it lives at most 24 hours; the minted
  credential (role Publish or Deploy, kind `platform`) can never reach any
  mint door; and it is checked against the platform's grant generation on
  every request, so revoking the grant ends it. Widening any of these needs
  Paul.
  The second exception is the inference gateway's task tokens (inference
  spec §4.3, accepted by Paul 2026-11-30). They are not console
  credentials: never `cli_tokens` rows, never a `svcrole`, and they reach
  no console door. Their limits: only an app's own inference key mints or
  renews one, at the gateway's `POST /carlos/v1/grants` and
  `POST /carlos/v1/grants/{grant}/tokens`; what it mints is bound to that
  app's account, app and incarnation, to a subset of its models and to a
  spend cap charged against the same balance; it lives at most 15 minutes
  and never past its grant's deadline of at most 24 hours, and a stream it
  admitted ends when it does; it can mint, renew, revoke or read nothing,
  and on any `/carlos/v1/` path it is a 403; and disabling the app, or
  ending its incarnation, ends every grant the app minted. Widening any of
  these needs Paul.
- **Console security gates are ordered**: session → CSRF → owner (byte-identical
  404) → `requireFreshAuth` LAST. A non-member must never get a redirect that
  confirms an account exists.
- **Verify against the thing you changed, with the binary you built.** Stale
  DNS answers and stale `CARLOS_BIN` binaries have both produced false
  "verified" reports in one day.
- Icons are vendored Lucide (in-code SVG constants, never CDN); emoji is
  content, icons are chrome.
- **A test that shells out to the carlos binary must build its env through
  `carlosTestEnv`** (masks `CARLOS_CREDENTIALS`, `HOME`, `CARLOS_CONSOLE`,
  `CARLOS_DESTINATION`)
  **and set `cmd.Dir` to a scratch dir** — the binary walks cwd ancestors for
  `.carlos/config`. The fallback is the operator's real login and default
  console; a logged-in laptop running `go test ./...` minted 40+ real accounts
  on the production console before this was isolated. A `t.TempDir()` is
  scratch in that sense only because the root package's `TestMain`
  (`isolateTempRoot`, main_test.go) checks both temp roots, TMPDIR and
  GOTMPDIR (`t.TempDir()` uses GOTMPDIR when it is set), and moves whichever
  has a `.carlos/config` above it, which is the case wherever one is under a
  logged-in home (#226, #258). The move is to a new
  `/var/tmp/carlos-test-*` directory, named on stderr and removed when the
  run ends. A run that is aborted (`log.Fatal`, a panic, a timeout) leaves
  that one directory behind: remove it by the name that was printed, never
  by pattern. `/tmp` is never used, and with `/var/tmp` unavailable the
  binary stops and says which variable to set. `TestMain` also drops an
  exported `CARLOS_CONFIG` and `CARLOS_DESTINATION`, which no shared helper
  pins. A test that leaves its cwd at the checkout is not covered by any of
  that.
- **A sidecar is a member that nothing can dial.** `Kind == "sidecar"` rows
  carry no socket and no addr, and are refused by the edge ON KIND — not
  merely unmatched by it — before dispatch ever looks at shape. That refusal
  has to be explicit: a fleet-placed sidecar row reaches the edge's fleet
  arm on shape alone (a `Tunnel`/`Region` it never should have earned), so
  `publishResidentFleetBindings` also skips it — a sidecar is never
  advertised as served in a fleet binding. Separately, each reconcile pass's
  removal authority is scoped to its OWN kind: without that scoping the
  instance pass and the sidecar pass delete each other's rows on every
  tick, forever, with no error anywhere. Use `registry.Route.IsSidecar()` in
  any code that needs the check — never the bare `"sidecar"` literal.
- **A known-failing test is a defect in its own right.** `log.Fatal` inside
  an in-process test aborts the whole binary rather than failing the one
  test, so everything after it silently never runs — and what gets read
  afterward is the failure COUNT, not the names. A red root package sat
  "known-failing" for a week while `TestStoreVerbDispatchAndRefusals` hid a
  stale usage assertion behind it, and CI stayed red on every push with
  nobody the wiser (discussion #17).
- **Absence of `apps/<acct>/<app>/pipeline.json` = the legacy ladder**,
  byte-for-byte; new apps get a one-channel `edge` pipeline at create;
  per-channel rules are console-enforced, bake windows box-enforced through
  the `FirstSeen.Holds` ratchet.

## Deploy reality (2026-08-02; convergence rewritten 2026-08-08)

- Deployment-specific facts (which apps live where, box names, accounts,
  ship/promote scripts) live in private deployment repos, not here:
  `carlosframework/carloku-infrastructure` for the flagship (carloku.com,
  split out 2026-10-01; the tofu root is the repo root) and
  `carlosframework/platform-infrastructure` for dev and the design docs.
  The signing key comes from the deployment's secret store inside those
  scripts, never a terminal.
- **The flagship consumes the platform modules at a release tag**
  (`?ref=vX.Y.Z` of the GitHub mirror), not `?ref=main`, the same way Tito
  and any self-hoster do. A module change on main does not reach carloku
  until a release is cut, its tag is pushed to the GitHub mirror
  (`git push https://github.com/carlosframework/platform.git
  refs/tags/vX.Y.Z`; the mirror had no tags past v0.9.0 until v0.21.0 went
  up on 2026-10-01), every `?ref=` in carloku-infrastructure is bumped, and
  `tofu init -upgrade` plus a read plan pass. Dev still tracks `main`.
- keymail.dev deploys via `carlos ship`/`promote`, NOT via its repo's legacy
  `deploy/deploy.sh` — see that repo's CLAUDE.md.
- **Since main 1fba18f (PR #108, live both boxes 2026-08-08): convergence is
  seconds, not ticks.** Console-mediated writes bump `control/serial`; boxes
  poll it at 2s and run the full pass set. Direct-bucket promotes (pinfra
  scripts) don't bump but canary/* channels are name-scoped fast anyway.
  Blocked stages relay to a root pass (`carlos-stage.path` — must be armed;
  update-platform-binary.sh does it). That root pass stages, repoints and
  stamps in ~8s but cannot cycle the agent's exec children, so the agent's
  2s tick finishes the job: a warm instance whose route is stamped with the
  version its symlink names is cycled at once (`convergeAdopted`, #231). The
  activator sweep's 90s grace is only the backstop. `carlos deploy` is the
  member one-command
  form: ship → promote → wait until `X-Carlos-Version` on the URL reports the
  shipped build over 2xx. Verify deploys with that header (`curl -sI
  --resolve`), never a cached answer. `-I` is fine for the VERSION header, but
  it sends a HEAD — and HEAD is excluded from edge compression, so anything
  about `Content-Encoding` needs a GET (`curl -s -D - -o /tmp/b`) instead.
- **Console restarts: manual until the route is unit-stamped** (#110, fixed
  in main 916cd6b, not yet rolled). Routes can now name the systemd unit that
  owns their process (`carlos route -registry /data/registry.db -host
  <console-host> -unit console.service`, run as carlos, not root); a stamped
  route is cycled by adoption itself, and a failed named-unit restart rolls
  the adoption back instead of stamping a lying header. Until a box runs
  916cd6b+ AND its console row is stamped, the old rule stands: promote →
  adopt → `systemctl restart console.service`, and the header overclaims
  until the restart. Ordinary unit/exec tenants restart themselves either way.
  A stamped route also receives its config from the root pass (spec
  `docs/superpowers/specs/2026-09-07-named-unit-config-delivery-design.md`):
  the drop-in it writes RESETS the unit's `EnvironmentFile=` list to the
  box's `/etc/carlos/units/<unit>.base.env` (root's, written at
  provisioning, optional) and then the rendered bundle (that spec's §12,
  from the console config design §4.1). A unit loading any other
  environment file is refused before its first drop-in, and a name in both
  the base file and the bundle blocks the route; `Environment=` lines are
  untouched.
- **`carlos restart -app X`** (#113, merged 916cd6b, live after the same
  roll): member-facing process cycle with no version or config change —
  console door touches `apps/<acct>/<app>/restart-gen.json` + bumps the
  serial; boxes act on the serial move (exec children bounced in-process,
  unit-shaped routes via root `carlos adopt -restart-only` through
  `carlos-restart.path`, which update-platform-binary.sh arms since pinfra
  PR #10). Hibernating instances are never woken. Static routes carry
  `X-Carlos-Version` from the same roll (#112), so `carlos deploy -kind
  static -host <site>` verifies static sites too.
- `carlos-system-update.path` relays the agent's platform self-update request
  to `carlos system apply` (root; spec 2026-09-06-carlos-system-update-design.md
  §6). `carlos-system-recover.service` runs once per boot, before the edge,
  and on the apply's failure. Both must be armed; the last run of
  `update-platform-binary.sh` does it, and the hourly `carlos adopt` pass
  installs and arms them if it did not. A box follows `CARLOS_SYSTEM_CHANNEL`
  (canary|stable, default stable) in host.env.
- **`carlos restart --host` / `--environment` / `--dry-run`** (discussion
  #16): the same verb narrowed to one route, or to everything reading one
  config bundle — the shape that follows `carlos secrets set --environment
  relay`, since a bundle is delivered to an ENVIRONMENT. `--host` wins over
  `--environment`, and the console refuses the pair when that host does not
  read that environment; a selector matching nothing is refused with what
  the app actually has, never widened. The narrowed request is a SECOND
  bucket object (`apps/<acct>/<app>/restart-scope.json`, an append log of
  `{id, requested_at, scope}`) reached through a SECOND console path
  (`POST .../restart/scope`), because both old readers act on the app-wide
  object alone: an old box never reads the log and an old console answers
  404, so neither can turn a narrowed request into a whole-app restart. A
  box steps OVER a selector `kind` it does not know rather than falling
  back to the app — never widen on ignorance. Boxes remember the last
  request id they acted on (`scopes` in `restart-marks.json`, additive in
  both directions); a mark that has rolled off the log re-baselines and
  cycles nothing.

## Short platform aliases (Paul's request, 2026-09-15)

Tito may delegate direct app-domain aliases to named accounts with
CONSOLE_APPS_DOMAIN_ALIAS_ACCOUNTS (comma-separated sqids; empty by default).
A listed account can claim an unoccupied single-label hostname below
PLATFORM_APPS_DOMAIN through the existing domain attach API. This is explicit
operator delegation of namespace authority, not DNS ownership evidence.
The exception supersedes blanket ancestor deny entries only for these names;
exact denied hosts, Origin, RedirectHosts, SteeringHost, account-sqid labels,
the domain apex and nested account namespaces remain protected. Alias targets
still require an existing app route. First-route creation and wildcard or
catchall capabilities are refused. Global claims and deployment-route conflict
checks remain authoritative. Tito's initial approved account is bap (Pullup).

The delegation only means something on a deployment that sets
CONSOLE_RESERVE_PLATFORM_DOMAINS=true (below). Without that setting, the
apps domain is not reserved, so every account can already attach names under
it, and the delegated-alias limits do not apply.

## Reserving platform domains is opt-in (James, 2026-09-17)

`carlos domains attach` refuses everything under PLATFORM_APPS_DOMAIN and
under the console's own hostnames ONLY when the console sets
CONSOLE_RESERVE_PLATFORM_DOMAINS=true. That rule protects tenants from each
other, so a deployment that hosts apps for other people (the flagship,
carloku, Tito) must set it. The default is off: a self-hosted deployment
usually keeps its console, its apps and its custom domains in one zone that
one person owns, and the rule refused ordinary names there. Every deployment
still refuses the console's own hostnames by exact name, the steering host,
CONSOLE_DENY_DOMAINS, and a hostname another app's route holds.

Two refusals do NOT depend on the setting (#215): every deployment refuses a
name in another live account's `<sqid>.<apps-domain>` namespace, and a first
route under a sqid-shaped namespace that is not the caller's own.

## The operator's own hostnames (#209, Paul, 2026-10-03)

The deny list has two tiers (domainHostPolicy, internal/console/domainpolicy.go).
**Platform** names are CONSOLE_DENY_DOMAINS entries and, with
CONSOLE_RESERVE_PLATFORM_DOMAINS, the names under the console's own hostnames.
Members are refused them. A platform operator (an ops account owner, or an
address on CARLOS_SYSTEM_OPERATORS) may attach one to an app in an account they
are a member of, with `carlos domains attach --platform`. That is how carloku.com
runs as an ordinary console app. **Reserved** names are refused to everyone,
operators included: the console's own hostnames by exact name, the steering
host, the tunnel host (Config.TunnelHost, kept out of DenyDomains so the door
cannot reach it) and, with the reserve setting, the apps domain.

Once a platform name is claimed, every later write to that claim is the
operator's alone: a member of the holding account cannot repoint it, flip
wildcard or catchall, publish its paths or detach it. These checks read the
hostname, never the claim, so they reveal nothing about who holds it. The
browser form has no platform door. Its attach refuses platform names to
everyone, and its detach admits the operator.

## Instance catch-alls (James, 2026-10-05)

A claim on `*.<parent>` (`carlos domains attach --app <a> '*.<parent>'`)
serves each of the app's instances at `<label>.<parent>`. Every box derives
ordinary `route_aliases` rows from it for its own instance routes
(`domains.ReconcileAliases`). The design is
`docs/superpowers/specs/2026-10-05-instance-catchall-design.md`. Four rules
hold it together; keep all of them:

- **Only a person, in the account that holds `<parent>`'s own claim, may
  attach one.** The box re-checks the parent on every pass, and a catch-all
  whose parent has left the account is inert.
- **An exact claim on a derived name always wins, whoever holds it.** A
  real route also wins over a derived name.
- **While a catch-all is live, the attach doors refuse other accounts the
  names it reserves**, with the neutral 409. Without that, any account
  could claim a team's name, and its exact claim would win.
  - It reserves **every** one-label name under the parent once the account
    proves the parent in DNS: TXT `_carlos-catchall.<parent>` =
    `carlos-catchall-account=<sqid>`, checked live.
  - Otherwise it reserves only the labels of the app's existing instances,
    under any instance domain, so an unproven apex claim cannot block a
    whole domain.
  - It never refuses the caller's own existing claim.
  - The box decides "claimed" from the bucket listing, never from the
    bodies that decoded.
  - A label two instances share derives nothing.
- **Derivation takes only provisioned, non-sidecar, non-replica routes of
  the claim's own account and app.**

## Proof of control for custom domains is opt-in (#215, 2026-10-04)

With CONSOLE_DOMAIN_PROOF=true, an attached hostname is stored pending and is
neither routed nor given a certificate until a TXT record at
`_carlos-challenge.<host>` carries the account's token (`carlos domains
verify`). A pending claim yields to a proven attach from another account, and
lapses after seven days. Without it, attach is first-writer-wins exactly as
before: an account can take over a name whose DNS already points at the
edge, or hold any name it never controlled. A deployment that hosts apps for
other people must set it. Roll the fleet first: a box from before #215 reads
a pending claim as live and routes it. The default is off because the
2026-08-26/27 scope ruling kept first-writer-wins; turning it on per
deployment is the operator's decision. A pending claim does not hold a
parent for an instance catch-all.
