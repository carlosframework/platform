# Go code health: fix, hold, improve

Status: draft rev 3 for Paul, 2026-11-16 (Astra rounds 1 and 2 answered; review closed at round 2). Backlog and audit reports: amadan
discussion #1123. First batch merged the same day (958ff2e, b064b14,
0374ac2).

## What this plan is for

The 2026-11-16 audit found the code careful but with three kinds of gap:
network calls with no deadline, holes in the CI gate, and shapes that keep
growing (a 162k-line console package, 1,200-line functions, 999
`log.Fatal` calls in the CLI, 1,019 sleeps in tests). The first batch
closed the worst deadlines and two gate holes.

Fixing the current list once is not enough. Between the audit (5b6d5374)
and the recheck (c4b44c34), eight days apart, by rough text counts the CLI
gained about 45 `log.Fatal` mentions and tests about 147 `time.Sleep`
mentions, and two of the three longest functions grew by 130 to 160 lines
(`handleAPIInstanceCreate` 1,081 to 1,242, `runAgent` 1,090 to 1,222;
`Reconcile` 1,255 to 1,275). These are grep estimates; the scanner in
Part 2 sets the real baseline. So the plan has three parts:

1. **Fix** what is known, in small reviewed branches.
2. **Hold** every gain with a check in CI, so nothing that was fixed comes
   back and nothing measured gets worse.
3. **Improve** steadily: convert code as it is touched, and look again on
   a fixed rhythm.

## Principles

- **Ratchets, not sweeps.** A count that can only go down beats a
  one-time cleanup. Sweeps across hundreds of files cost review rounds and
  census cards; ratchets cost nothing until someone touches the code.
- **Convert on touch.** A branch that changes a function brings that
  function up to the rules below. No branch exists only to restyle.
- **Guards over rules.** A rule in AGENTS.md is read sometimes; a test
  that fails is read every time. Where a rule can be a guard test, it is.
- **Small branches, the stopping rules unchanged.** One concern per
  branch, Opus builds, Astra reviews (Fable for whole-branch reviews
  where the tier matters), three rounds at most.
- **Recheck before building.** Every backlog item is checked against
  current main first; the audit's own baseline was 159 commits stale.

## Part 1: fix

### Batch 2 (started 2026-11-16)

| Branch | What | Census |
|---|---|---|
| `audit-bugs-2` | ledger verify timeout and `{}` HEAD panic (cli.go); system update decode errors (system.go); "ops" substring match (console/ownership.go); #1141 subdomain lost race; silent capacity page (host/haplacement.go); escrow alerts matched by string prefix (activator/escrow.go) | yes |
| `audit-console-shutdown` | console drains HTTP and its workers on SIGTERM before releasing the policy lease, so rolls stop dropping requests | no (console) |
| `audit-govulncheck` | `50-govulncheck` CI step with an explicit, dated exception file; GO-2026-6859 listed under the 1.26.10 pin (#897, #904) | no |
| `audit-edge-test-sleeps` | about 13 s of fixed sleeps in edge tests replaced through the seams that exist (`Edge.watchTick`) and one new one (`holderHeaderSuspectAfter` becomes a variable a test can shrink, at the same value) | yes: the new seam changes internal/edge production code |

Plus the one-line AGENTS.md fix: its sandbox note recommends a GOCACHE
path the machine policy bans (rides `audit-bugs-2`).

Batch 2 keeps the edge test-sleep branch because it was already under way
and is small; from batch 3 on, production deadline gaps come before test
speed.

### Batch 3: production deadlines first, then the follow-ups

In this order:

- **Console request cancellation, in place.** Request handlers call store
  methods without their request context (for example
  internal/console/oppeople.go:102, :127), on a store with one connection
  (store.go:122), so an abandoned request keeps its place in the queue.
  Thread the request context through the store methods those handlers use,
  starting with the busiest request paths; no package move needed.
- **The remaining unbounded production calls:** the edge prober's dial
  (internal/edge/upstreamdial.go:16); host `systemctl`/`journalctl` calls
  with no timeout (internal/host/systemunits.go:327, unitsettle.go:75, and
  the loops adoptLoop, fastConvergeLoop, statusLoop, configSync/configGen)
  through one bounded helper with a guard test.
- #1143: credential clients get the body bound; an explicit buildable
  client stays the caller's; the AWS client guard catches field
  assignment and option callbacks.
- staticcheck's excluded families, one branch each, then switched on:
  SA4006 (70, includes #1141's shape), SA1019 (70), SA1012 (177, mostly
  nil contexts in internal/registry).
- Racy test helpers (host/caps_pass_test.go captureLog,
  activator/wakecheck_test.go), then a targeted `-race` CI step on edge,
  activator, lease and host.
- gitleaks as its own CI step.

### Batch 4 onward: structure, each with its own short spec

In this order, because each makes the next cheaper:

1. **Census `moved` class** in `census-propose`: a pure file move carries
   its disposition, its reviewer approval and its J4 witness obligations
   instead of reading as a removal plus a new unit. It is a dependency only
   of the relocations below that move files inside the root binary's graph
   (2, 3, and any host split). Console-only work (4 and 5) is outside
   the root census and does not wait for it.
2. **Leaf package for the S3 `Store` interface** out of
   `internal/release` (67 importers, all linking the registry and SQLite
   today).
3. **Leaf package for the names console takes from activator and edge**,
   so the console stops linking about 90k lines of production code it
   barely uses (89,626 at c4b44c34). This one is census-touching: the
   names live in root-linked files (`edge.FleetArmVerdict` decides routing
   eligibility, internal/edge/fleetforward.go:322), so extracting them
   changes census-covered source. Its spec decides whether the `moved`
   class covers it or it needs ordinary unit and envelope proposals.
4. **Console request contexts, the rest**: after batch 3's request paths,
   the remaining store calls, held by the ratchet's database metric.
5. **Console split, staged**: widen the 15 package-directory source guards
   first, then `consoledb` (the Store), then billing, alerts, operator
   pages, architecture view and PDF, one at a time.
6. **CLI commands return errors**: convert on touch to
   `runXWithSession(ctx, sess, args, out) error`; the ratchet below holds
   the count.

## Part 2: hold

### A code-health ratchet in CI

A test-only package, `internal/codehealth`, scans the tree once per gate
run and compares it with a checked-in record, `.amadan/code-health.tsv`.
It is outside the census: the census scope comes from the root binary's
production dependencies, and nothing links a test-only package. The idea
is Rastrillo's `.rastrillo/code.txt` (offences recorded when the gate
began, records only go down), adapted for many parallel branches.

**Two kinds of record.**

- **Sites**, for rules that say "no new ones": each existing offence is
  recorded by identity (package, enclosing function, callee) with a count.
  A new site, or a higher count at an existing one, fails the gate even if
  an old one was removed elsewhere, so removing one offence never pays for
  another. Moving code within a package keeps the identity. A rename or a
  move to another package goes through `make code-health-record
  MOVE=<old>:<new>`, which carries the existing allowance across and can
  never increase it. It writes the new site with a `# moved-from: <old>`
  comment and removes the old one in the same edit; the CI step below
  accepts a new site carrying that comment only when the old site's
  allowance in the merge base is at least as large and the old site is
  gone. A transfer is not a raise.
- **Totals**, for trends with no "no new ones" rule (packages importing
  internal/release, say): a number per metric and package.

**What fails, and what does not.**

- An offence above its record fails the gate and names the site.
- A count below its record does not fail. The gate prints the lower
  number. So two branches that each remove a different sleep both pass,
  and main after both merges passes too (it is simply below its record).
- `make code-health-record` only lowers records and drops sites that are
  gone. It cannot add a site or raise a number. Adding or raising needs a
  hand edit with a `# raised: <reason>` comment on the line.
- A separate CI step compares `.amadan/code-health.tsv` with the merge
  base's copy (fetching main if the runner lacks it) and fails on any
  added site or raised number unless the line carries `# raised:
  <reason>` or is a valid `# moved-from:` transfer, so a raise is always
  a visible, reviewed decision and a transfer is checked mechanically.
- Records drift below the code only when nobody runs the lowering
  command; the monthly pass catches that (Part 3).

**How it measures.** With type information (`golang.org/x/tools/go/packages`,
already a dependency), not text, for the root module and `launchctx`,
under `GOOS=linux`, as the union of two configurations: no tags (what
production builds) and the gate's tags (`rootrunner`,
`carlos_cutover_witness`), with a site seen in both counted once. That
way a `!rootrunner` production file (internal/host/departure_queue_default.go)
is measured too; a fixture proves it. Files built only for darwin or
windows are outside the first version and listed as such in the scanner's
output. Generated files (`// Code generated`) and
`testdata` are skipped. Import aliases are resolved by type, so
`log.Fatal` under another name still counts. Each metric has fixture
tests showing what it counts and what it ignores. Its run time is measured
on CI before it joins the gate; if it is slow it runs as its own CI step.

**Metrics at the start.** The scanner sets the real numbers; these are
grep estimates from c4b44c34.

| Metric | Kind | Estimate |
|---|---|---|
| `log.Fatal*` and `os.Exit` calls in root-package production files | sites | about 999 and 120 mentions |
| `time.Sleep` calls in test files | sites | about 1,019 mentions |
| database operations without a context (one classifier, below), in every package, so moving code into a new package (e.g. `consoledb`) does not hide them | sites | 459 in console via `s.db` alone; more with `tx`, `Stmt` and interfaces |
| functions over 300 lines, counting only lines with code (blank and comment-only lines excluded) | sites (function, length) | 3 over 1,000 today |
| files over 3,000 lines, same counting | sites (file, length) | to measure |
| packages importing internal/release | total | 67 |
| `context.Background()`/`TODO()` in internal/host production code | sites | to measure |

**The database classifier** is one function with one rule, so receiver
spelling, narrow interfaces and package moves cannot hide a call: a call
is a database operation without a context when its static callee is
`Query`, `QueryRow`, `Exec`, `Prepare` or `Begin` and either (a) it is a
method of `database/sql`'s `DB`, `Tx`, `Conn` or `Stmt`, or (b) it is a
method of any other type or interface whose signature is identical to
the same-named `database/sql` method. (b) catches console's
`sqlQueryer.QueryRow` (internal/console/billingpayments_store.go:73) and
`sqlHandle.Begin` (store_gate.go:110) without listing them. Its context
counterpart is the `...Context` method, and `BeginTx` for `Begin`.
Fixtures cover each of those examples, `*sql.Stmt` (internal/registry/registry.go:2874)
and the same calls after a move to another package. If a form turns up
that the rule misses, the rule changes in that one function, with a
fixture; no per-receiver lists.

Line metrics count code, not comments, so adding a safety explanation
never fails the gate and deleting comments never counts as a gain. Their
physical length is printed as a report only.

### Guards that already hold a line

- Every edge `http.Server` sets its timeouts (958ff2e).
- Every AWS client in the root binary goes through the bounded transport
  (0374ac2, `TestAWSClientsAreBounded`).
- staticcheck SA checks clean (b064b14), rootrunner tests vetted.

Each later batch adds its own guard where the rule is mechanical (the
bounded `systemctl` helper, for one).

### Go rules in AGENTS.md

A short "Writing Go here" section, each rule pointing at the guard or
ratchet that enforces it:

- Network calls carry a deadline; AWS clients come from internal/rootaws.
- Functions that have a `ctx` pass it on; a detached
  `context.Background()` carries a comment saying why.
- New CLI commands return errors; they do not call `log.Fatal`.
- New tests wait on a signal or a seam, not `time.Sleep`.
- Errors are compared with `errors.Is`/`errors.As` and wrapped with `%w`
  when a caller might branch on them; never match `err.Error()` text.
- A function past 300 lines of code, or a file past 3,000 (comments and
  blank lines not counted), is split by concern in the branch that would
  grow it; deleting comments to fit is not a split.

## Part 3: improve

### Monthly health pass (first Monday of the month)

One session, bounded (one scanner run, one staticcheck run with every
check on, one govulncheck run, at `nice`, on cached builds), reporting
only:

1. Post the numbers on a standing discussion with the change since last
   month: the ratchet, staticcheck with every check on (S, ST, QF, U1000
   included), govulncheck.
2. Where main is below its records, open one small branch that runs
   `make code-health-record` (lowering only), reviewed like any other.
   Anything above its record on main is a broken invariant: file it as an
   Issue at once.
3. Pick the next two or three items from the backlog for the month and
   post them for Paul's go.

Its cost is measured on the first run and stated in the post; if it
exceeds an hour of agent time, the pass is cut down, not the rules.

### Quarterly audit, one slice at a time

Each quarter, one read-only Fable auditor takes one slice (console; host
family; activator and edge; root CLI and the rest; in rotation) with the
2026-11-16 brief, against current main. Astra verifies the findings
before they reach the backlog. New findings become backlog items or new
ratchet metrics. Every slice is seen once a year.

### Tightening over time

- staticcheck: SA families back on (batch 3), then U1000 (dead code),
  then the S and ST checks worth having, one at a time, each with its
  findings fixed or recorded first.
- Ratchet thresholds come down once the lists are short: functions from
  300 lines towards 150, files from 3,000 towards 1,500.
- Test speed: the slowest-test list from `test-weights.tsv` is reviewed
  each health pass; sleeps over one second are the first targets.

## What is not in this plan

Settled by the audit as not worth doing: a `slog` migration, a repo-wide
`%w` or context sweep, moving the CLI to `internal/cli`, subpackages
inside activator, mass-unexporting in host.

## Done means

- Batches 2 and 3 merged; staticcheck runs every SA check; govulncheck,
  gitleaks and a targeted `-race` run in CI.
- The ratchet in CI; no record raised except by a reviewed `# raised:`
  line, and allowances moved only by checked transfers.
- Each structural item merged or explicitly dropped with a reason.
- After that the monthly pass and quarterly audit continue; this plan is
  then a rhythm, not a project.
