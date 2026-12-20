# platform's CI on amadan

`ci.d/` is this repo's gate, running on a self-hosted amadan runner.
**It is the only one.** `.github/workflows/ci.yml` was deleted on
2026-08-24; nothing stands behind these steps. A green run here
is the whole of what "green" means for this repo, and a red one is not
a discrepancy to reconcile against a more official run somewhere else.

The workflow went for two reasons that arrived together. The steps here
had caught up with it and then gone past it — the last gap, `gofmt`,
closed by *widening*, so this gate is now strictly the tighter of the
two (see below). And GitHub Actions on the `carlosframework` account
had stopped starting jobs at all over billing, so the "required check"
had been gating nothing for some time before anyone removed it. The
evidence for the first half is the run on `cd47f38`, green on the real
arm64 worker with all four sections in the log: `=== gate ===`
including `gofmt -l .: clean`, `=== cross ===` with all five targets,
and `=== minio-contract ===` with `--- PASS: TestDeliveredContractMinio`
and its five subtests.

## Where each step came from

This table is provenance, not a checklist against a live file. Every
step here is shaped the way it is because of the job it descends from,
and dropping that history makes the scripts read as arbitrary choices
rather than as ported ones. The left column names a job in a file that
no longer exists.

| descended from | here | |
|---|---|---|
| `gate` | `10-gate` | build · vet · `go test ./... -count=1` |
| `cross` | `checks/cross` | one target per shard, all five |
| `minio-contract` | `checks/minio-contract` | MinIO on loopback, no container |
| `gofmt` | `10-gate` | repo-wide, via `make test` — see below |

Nine checks have no ancestor; the deleted workflow never ran them. The
first three were added on 2026-11-16 after a code audit found the gate
could not see them, the code-health ratchet's two and the race detector
on 2026-11-17, gitleaks on 2026-11-18, the OpenTofu module tests on
2026-11-19, and the `js/wasm` build of `internal/secretseal` on
2026-12-12.

| added | here | |
|---|---|---|
| tagged vet | `10-gate` | `go vet -tags rootrunner,carlos_cutover_witness ./...`, via `make test`: the root-runner tests are type-checked, not run |
| `staticcheck` | `checks/staticcheck` | `make staticcheck`: v0.8.2, bug checks only; `staticcheck.conf` names the families still off |
| `govulncheck` | `checks/govulncheck` | `make govulncheck`: v1.8.0 over this module and `launchctx`; fails only on vulnerabilities the code calls, less the exceptions file; see below |
| code-health gate | `checks/code-health` | `make code-health`: the code against `.amadan/code-health.tsv`, scanned with type information; see below |
| code-health record | `checks/code-health-record` | the record against the merge base's copy; see below |
| race detector | `checks/race` | `make race`: `go test -race` over the edge, activator, rootaws and systemd packages and host's loop and lease tests, sharded like the gate; see below |
| `gitleaks` | `checks/gitleaks` | `make gitleaks`: v8.30.1 over the tracked files, after proving that planted keys are still reported; see below |
| OpenTofu module tests | `10-gate` | `.amadan/opentofu.sh`: every `*.tftest.hcl` under `infra/` with pinned tofu 1.13.9 and providers from the CI mirror, beside `make test`; see below |
| image helper | `checks/image-helper` | the helper's contract, rules and memory tests and the edge's two-edge image tests, over the pinned arm64 `carlos-image`, fetched from the CI mirror by its digest |
| `wasm` | `checks/wasm` | `internal/secretseal` built and vetted with `GOOS=js GOARCH=wasm`: the envelope package the console's browser form will build (PQ secrets spec decision 4) |

## How the steps run

amadan runs the steps in `ci.d/` one after another, and the shards of one
step at the same time. There are two steps:

- **`10-gate`**, alone and first: `go build ./...`, `make test` and the
  OpenTofu tests. A red gate stops the run there.
- **`20-checks@10`**: every other check, ten shards, all at once. Each
  check is a script in `checks/` (the "here" column above), and the step
  only picks one per shard and runs it, so a check's script, its header
  and its output are what they were when it was a step of its own. A red
  check fails its shard, under its own log, and the step with it; the
  others still finish. The cross-compile targets keep a shard each.

| shard | check |
|---|---|
| 0 | `race` |
| 1 | `staticcheck`, `code-health`, `govulncheck`, in turn |
| 2-6 | `cross`, one target each (`cross:0` to `cross:4`) |
| 7 | `minio-contract` |
| 8 | `gitleaks`, `image-helper`, in turn |
| 9 | `code-health-record`, `wasm`, in turn |

What is kept apart is the three whole-module analyzers, from each other.
Each loads the whole module with type information, and with all three at
once beside `race`, govulncheck was killed part-way, which is what running
out of memory looks like. So they share shard 1 and run one after another,
and at most one is loaded at a time. Nothing else is kept apart: the
runner gives a shard no memory limit of its own, every shard runs on one
machine, and the job has one 30-minute limit. Every check of a chain runs
whatever an earlier one says, and the shard fails if any of them failed.
The cross builds run with `GOMAXPROCS=6`; they are off the critical path.
`wasm` takes a few seconds, so it rides after `code-health-record`, the
shortest check, instead of taking a shard of its own.
The race shard prints the least `MemAvailable` it saw while `race` ran.

Two fences hold the list. The shard count in the step's name must equal the
number of entries, and the list, flattened (chains split, `cross:N` read
as `cross`), must equal the file names in `checks/`: a script the list
lacks, or an entry with no script, turns every shard red. The `cross:N`
entries must be numbered in order, so a repeated index cannot drop a
target.

Until 2026-12-10 the eight checks were eight steps (`20-cross@5` to
`80-gitleaks`), so a run took the gate plus all of them in a row. On
main's run of `08faef252` that was 643 s of gate and 1,123 s of checks,
the longest of them `race` at 535 s. Side by side, the checks take about
as long as `race` does. On the run of `039a498a5`, the first with the
three analyzers chained, the gate took 562 s and the checks step 621 s
(19 m 52 s in all). By shard: `race` 621 s, the analyzer chain 541 s
(`code-health`'s own test 170 s), `cross` between 6 s and 95 s, `minio-contract`
89 s, `gitleaks` 52 s and `code-health-record` 23 s. The least `MemAvailable`
seen while `race` ran was 8,403 MiB. Each run's log has the same numbers.

To add a check, put its script in `checks/` and its name in
`20-checks@10`'s list, and rename the step to the new count: its fence
fails a count that does not match the list. A check of a few seconds can
instead join an existing entry with `+`, as `wasm` does, and the count
stays.

### Some checks run on `main` only

`race`, `staticcheck` and `govulncheck` (`main_only` in `20-checks@10`)
run on the default branch and are skipped on every other branch (Paul,
2026-12-12). A skipped check's shard prints a line saying so and passes;
the rest of its chain still runs. So a branch run is the gate plus
`cross`, `minio-contract`, `gitleaks`, `code-health`,
`code-health-record` and `wasm`, and every merge still gets all of them, because
each merge to `main` is a new commit with a run of its own.

The reason is cost. `race` was the checks step's long pole at about
620 s and the analyzer chain took about 545 s, while everything else
finished in two minutes or less; platform runs about 70 hosted jobs a
day. On the branch that made the change, the checks step took 160 s
instead of about 620. The price is that a race, a staticcheck finding
or a new advisory turns `main` red after the merge instead of the
branch before it, so read `main`'s run after you merge. `govulncheck`
lost least: it turns red when vuln.go.dev publishes an advisory,
whatever the branch changed.

`code-health` stays on branches. The ratchet exists to stop a new
offence before it lands, and on its own it took 160 s, against 113 s
for `minio-contract`, the next longest: it adds under a minute.

To run them on a branch anyway, before a merge you would rather not
find out about afterwards, put a line `CI-Checks: all` in the tip
commit's message. Every check also runs when amadan leaves
`AMADAN_BRANCH` or `AMADAN_DEFAULT_BRANCH` unset.

The skip lives in `20-checks@10` rather than in a separate pipeline
(`.amadan/<name>.d` with `push main` in `<name>.on`): a pipeline's
verdict is not `main`'s CI status, so a race would leave `main`'s dot
green; it would build everything again on a second machine; and amadan
registers a new pipeline only from `main`'s own run, so it could not be
tried on a branch before it lands.

## `govulncheck`: what turns it red

govulncheck sorts each known vulnerability by how close the code gets to
it: **called** (a call path reaches the vulnerable function), **imported**
(the package is imported but nothing reaches the function) or
**required** (the module is in `go.mod` but the package is not
imported). Only **called** findings can fail the step. The other two are
printed, so they stay visible, but they never turn the step red.

govulncheck has no way to accept a finding, so it runs with
`-format json` and `scripts/govulncheck-gate` judges the output against
`.amadan/govulncheck-exceptions.tsv`: one line per OSV id, with an
expiry date and the reason. The step fails when:

- a called finding is not in the file: upgrade, or add an exception;
- an exception is past its expiry date: re-check it, then fix or renew;
- an exception matches no called finding: remove it, so the file cannot
  rot;
- either scan fails to run, or its output is not one whole source-mode
  scan (protocol v1.0.0, a config first, an SBOM naming what it scanned).

There are no exceptions today. GO-2026-6859 was one until CI and releases
moved to go1.26.12, which fixes it (`go-toolchain.sh` says why the move
waited for that release).

It scans release code only (no `-test`) for the runner's own platform.
It needs the network: the Go module proxy to fetch govulncheck (every
step already reaches it, because amadan jobs share the worker's network
rather than getting `--unshare-net`) and `vuln.go.dev` for the database,
which is fetched fresh on every run. If either is unreachable the step
fails; it does not pass on an empty answer.

## The code-health ratchet: what turns it red

`.amadan/code-health.tsv` records every known offence of a few kinds
(`log.Fatal` in the CLI, sleeps in tests, database calls with no
context, long functions and files, and more; its header lists them and
says how they are counted). Two checks hold it, and a count can only
go down:

- **`code-health`** (`make code-health`) scans the tree with type
  information and fails when the code has more at a site than the
  record allows, or an offence at a site with no line. Fewer passes,
  and the log prints those sites. `make code-health-record` then
  lowers the record; it never adds or raises a line. A moved site keeps
  its allowance with `MOVE='<old>:<new>'`.
- **`code-health-record`** compares the record with the merge base's
  copy and fails on a line that is new or higher there unless it ends in
  a new `# raised: <reason>`, or is a `# moved-from:` transfer within the
  old site's allowance. So a raise is always a visible, reviewed edit.

The scan is its own check, not part of `make test`, because of its cost.
It type-checks every package and its tests four times: for linux/amd64
and linux/arm64, each with no tags and with the gate's tags. Only the
untagged load for the runner's own architecture reuses the compiles
`make test` already does. The other three compile every package and its
test variant again: on a cold cache the scan took 174 s at
`GOMAXPROCS=4`, against 35 s warm. `make test` still runs the package's
fixture tests and checks the record's syntax.

The record step needs main's history, which the runner's shallow clone
lacks. It fetches main from `origin` (readable without credentials) and,
the first time on a workspace, unshallows the clone. Its header says
how it finds the base, and why it uses HEAD's parent on main.

## `-race`: what it covers, and what it leaves out

The `race` check runs `make race`, which is `.amadan/test-gate.sh` with
`GATE_RACE=1`: the tests in `RACE_SPLIT`'s packages, with `-race`,
dealt onto shards by `test-weights.tsv` and held by the same fence as
`make test`, so a new test is covered without touching anything. The
packages are the ones with real concurrency: every test of
`internal/edge` (less `TestLinkPinForwardedFallback`, `RACE_SKIP`: its
ten bcrypt logins outlast the rate-limit window under `-race`),
`internal/activator`, `internal/rootaws` and `internal/systemd`, and of
`internal/host` the tests named for a loop or a lease (`RACE_ONLY`). The whole host suite under `-race` is far past
the step's budget: measured once on docs-t1 (16 cores, `GOMAXPROCS=4`,
the machine otherwise busy), every host shard ran past fifteen minutes.
The link simulations run fewer seeds here (`LINKSIM_SEEDS`); `make test`
runs them at full breadth. It is its own
check because `-race` compiles those packages again and runs their tests
several times slower.

Two packages are left out. The root package's e2e tests build the CLI
many times over and are too slow under `-race`. `internal/lease` trips a
race inside litestream v0.5.14: `Store.Close` closes the database while
the store's own snapshot monitor is still reading it. Upstream fixed it
in v0.5.18 (`Store.Close` now stops its monitors first); lease joins the
step with that bump.

`-race` needs cgo, so the target sets `CGO_ENABLED=1`, and the runner
needs a C compiler.

## `gitleaks`: what turns it red

The `gitleaks` check runs `make gitleaks`, which installs gitleaks v8.30.1 and
hands it to `scripts/gitleaks-gate`. The gate scans the tracked files as
they are in the working tree, not the history. Untracked files are left
out. The step fails when:

- gitleaks reports anything that `.gitleaks.toml` does not allow by exact
  value;
- a planted key goes unreported, or a file is left out that
  `notscanned.go` does not name (the self-test, below);
- `scripts/gitleaks-gate/notscanned.go` names a path git does not track;
- gitleaks is missing or is not the pinned version, its config does not
  load, its report cannot be read, or the scan misses the key the gate
  plants beside the tracked files;
- a `.gitleaksignore` is tracked. Allowances are made by value, in
  `.gitleaks.toml`, and `gitleaks:allow` comments are ignored.

**Some files are not scanned at all.** Census test files pin a sha256
digest of each unit's source, and `implementation/always-awake-consumers.json`
pins one per file in `source_hashes`. Those are content digests, not
secrets, but gitleaks' generic rule reads a digest as a key, and nothing in
a 64-character hex value tells the two apart. So the gate leaves those files
out whole. `scripts/gitleaks-gate/notscanned.go` names each one by its
exact repository path: no globs, no directories, only the 32 files gitleaks
flags today. A credential committed in one of them is not found. A file
renamed away from its entry is scanned under its new name, and an entry
for a path git does not track fails the step.

If a new census layer turns the step red, check that every finding in it is
a digest, then add the file's exact path to `notscanned.go`.

**The self-test runs first, on every scan.** It plants keys generated at
run time in ordinary source and in an allowed fixture, and scans each case
with gitleaks' default rules alone as well, so a case the rules would never
flag fails instead of passing for free. Then it builds a small git
repository and scans it the way the real scan does: a tracked file named
`gitleaks-gate-sentinel.env` (the gate's own planted key once used that
name) must be reported, every file `notscanned.go` names must be left out,
and the same key under a near miss of each name must be reported. It also
checks that a broken config, a missing binary and a stale list entry fail
the scan.

The gate's own planted key goes in a file with a new random name on each
run, created only if nothing is there, so it can never replace a tracked
file.

The log names the file and line of a finding and never its value. It needs
the Go module proxy, to fetch gitleaks.

## OpenTofu: what runs, and why inside the gate

`.amadan/opentofu.sh` runs every `*.tftest.hcl` under `infra/`, found by
walking the tree: a test file's module is the nearest directory above it
with a `.tf` file, and a test directory other than `tests` is passed as
`-test-directory`. Each file runs as its own `tofu test -filter`, eight
at a time. A file passes only with its own `... pass` line and
`Success! N passed, 0 failed.` for some N above zero, so a filter that
matches nothing, or a run skipped after a failure, fails the step.

It runs inside `10-gate`, not as a step of its own, because amadan runs
steps one after another: a separate step would add its whole duration to
every run, while beside `make test` (which waits more than it computes)
it adds only the install, a few seconds on a warm cache.

tofu and the providers come from the bucket the `minio-contract` check uses,
under `opentofu/`, pinned by sha256 and cached in
`.amadan-cache/opentofu-<arch>/`. The CLI config it writes names one
filesystem mirror and no direct installation, so a run cannot reach a
public registry. The tests use mock providers, with the AWS credential
variables unset and the shared config files pointed at `/dev/null`.

## `gofmt`: ported by widening it, not by reproducing it

This section is the reason it was safe to delete the workflow, so it is
worth keeping even now that the comparison is with a dead file. The
whole risk in a `ci.d/` that covers *less* than what it replaces is
that it invites people to read a green run as meaning more than it
does — and that risk did not end when the other gate did. It moved:
there is nothing left to compare against, so a gap here is now a gap
full stop. This file is the check on that, and it has to stay true.

**`gofmt`** was the last gap, and it closed by widening rather than by
imitation. The workflow checked only the files a PR changed, because it
needed a **base SHA** — a GitHub concept. amadan CI hands a job its
commit and its branch and has no notion of what it is a pull request
against, so that job could not be reproduced faithfully here.

It did not need to be. The scoping existed to protect three
pre-existing unformatted files, and those are gone: `gofmt -l .` over
the whole tree is clean today. So `10-gate` runs `make test`, whose
recipe already contains a **repo-wide** gofmt check — strictly stronger
than the job it replaced, and one definition shared with what a
developer runs locally rather than a second list that can drift.

The rule that survives from the old scoping is the one worth keeping:
if a repo-wide check ever starts failing on arrival, fix the tree
rather than narrowing the check, because a gate people learn to ignore
is not a gate.

## `minio-contract`, and why it turned out to be portable

It was listed here as impossible: it started MinIO in Docker, and amadan
jobs get no container runtime. That conflated the job with its
packaging. MinIO and `mc` are single static Go binaries, and
`TestDeliveredContractMinio` only wants an endpoint and credentials over
HTTP — it has no opinion about what is serving. So the `minio-contract` check
downloads both binaries at pinned versions, verifies them against pinned
sha256 digests, and runs the server on loopback inside the job's
existing bubblewrap sandbox. Nothing persists on the box.

The test **skips itself** unless `CARLOS_MINIO_TEST=1`, and a skipped
test exits 0. The step therefore requires the parent's `--- PASS:` line
to appear in the output and fails without it, so a dropped env var
cannot turn this into a green step that exercised nothing.
