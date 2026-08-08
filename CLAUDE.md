# CLAUDE.md

CARLOS platform — bucket-as-control-plane deployment platform. Design docs in
`docs/superpowers/specs/`, plans in `docs/superpowers/plans/`; read the spec
behind whatever you touch.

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

## Build & test

- `go build ./...`, `go vet ./...`, `go test ./... -count=1` — all clean, all
  18 packages, before any commit lands.
- `gofmt -l` clean for files you touch (three pre-existing unformatted files
  elsewhere are left alone).
- `.github/workflows/ci.yml` runs that same gate on every PR, plus a
  `GOOS=darwin` compile. **The gate is not Linux-only**: `internal/host` is
  linked into the CLI, which people run on Macs, so a Linux-only type
  assumption breaks `go build .` for them. Cross-compiling is enough to catch
  it — no Mac required.
- Sandbox note: use `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod
  GOPROXY=off`; go commands may need the sandbox disabled ("read-only file
  system" from the toolchain is the tell).

## Rules this repo has paid for

- **When a storage shape changes, the consumer list is everything that PARSES
  the shape** — not everything that calls the API. (Learned three times.)
- **Wire-shape changes are additive**: live pointers/manifests exist in
  production buckets; anything written before your change must still parse.
- **Production channel names are pinned in tests**
  (`internal/release/laddercheck_test.go`) — the fleet runs on `canary/*`
  channels today; a ladder change that refuses them stops deploys.
- **Adoption swaps a symlink; it does not restart processes.** Order is:
  promote → adopt → restart. Long-running units (console, keymail relay) need
  the restart; hibernating tenants pick it up on wake.
- **Console security gates are ordered**: session → CSRF → owner (byte-identical
  404) → `requireFreshAuth` LAST. A non-member must never get a redirect that
  confirms an account exists.
- **Verify against the thing you changed, with the binary you built.** Stale
  DNS answers and stale `CARLOS_BIN` binaries have both produced false
  "verified" reports in one day.
- Icons are vendored Lucide (in-code SVG constants, never CDN); emoji is
  content, icons are chrome.
- **A test that shells out to the carlos binary must build its env through
  `carlosTestEnv`** (masks `CARLOS_CREDENTIALS`, `HOME`, `CARLOS_CONSOLE`)
  **and set `cmd.Dir` to a scratch dir** — the binary walks cwd ancestors for
  `.carlos/config`. The fallback is the operator's real login and default
  console; a logged-in laptop running `go test ./...` minted 40+ real accounts
  on the production console before this was isolated.

## Deploy reality (2026-08-02; convergence rewritten 2026-08-08)

- Flagship (keymail AWS acct): console, kass, keymail, platform-site. Ship via
  `scripts/ship-app.sh` / `promote-app.sh` in the pinfra checkout — the signing
  key comes from SSM inside the script, never a terminal.
- Tito production is self-hosted CARLOS on `carlos-tito-ie` (titogo AWS acct).
- keymail.dev deploys via `carlos ship`/`promote` (account `bae`), NOT via its
  repo's legacy `deploy/deploy.sh` — see that repo's CLAUDE.md.
- **Since main 1fba18f (PR #108, live both boxes 2026-08-08): convergence is
  seconds, not ticks.** Console-mediated writes bump `control/serial`; boxes
  poll it at 2s and run the full pass set. Direct-bucket promotes (pinfra
  scripts) don't bump but canary/* channels are name-scoped fast anyway.
  Blocked stages relay to a root pass (`carlos-stage.path` — must be armed;
  update-platform-binary.sh does it). `carlos deploy` is the member one-command
  form: ship → promote → wait until `X-Carlos-Version` on the URL reports the
  shipped build over 2xx. Verify deploys with that header (`curl -sI
  --resolve`), never a cached answer.
- **Consoles still need their manual restart** (`systemctl restart
  console.service`, both boxes): they are addr-backed routes with bespoke
  units, which the adopt pass's restart dispatch cannot cycle — and until the
  restart, the route-table header claims the adopted build while the old
  process serves (issue #110). Promote → adopt (seconds now) → restart, as
  ever, for console-style routes; ordinary unit/exec tenants restart
  themselves.
