# Woodstar Canary Layer Implementation Plan (dev stack + relay exec contract + canary.sh)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking. Tasks 1–3 are woodstar-repo code (TDD); Tasks 4–6 are deployment steps executed live (worktree = a woodstar checkout; the flagship is the target).

**Goal:** Woodstar feature review gets its canaries back, CARLOS-native: `scripts/canary.sh up` → a hibernating exec instance of the relay at a URL, fronting a persistent dev stack.

**Architecture:** The relay learns the platform exec contract (`--socket`, env-var flag defaults, a first-boot `seed` subcommand); a seven-service dev stack runs as second service-kind instances of the existing apps on channel `edge`; `canary.sh` wraps `carlos canary up -app woodstar-relay`.

**Tech Stack:** Go (woodstar repo), carlos CLI ≥ the build carrying the canary verb, woodstar-infrastructure units.

## Global Constraints

- Spec: platform repo `docs/superpowers/specs/2026-08-18-carlos-canary-workflow-design.md` §5.
- Prod and dev carry MAIN builds only; canaries carry branch builds; `edge` is dev's channel; prod stays on `canary/woodstar` for now.
- Dev data dir `/data/woodstar-dev`; dev ports **8461–8467** in prod's service order (relay, media, indexer, notify, unfurl, apbridge, atbridge); dev litestream prefix `s3://carlos-data-ie-271376211898/woodstar-dev/`.
- Env bundles: `dev` (upstreams) and `dev-seeded` (upstreams + seed source). Prod data never seeds a canary.
- Flag beats env, env beats default, for every `WOODSTAR_*` variable.
- Woodstar gate: `make test` green; `gofmt` clean on touched files; the WebKit console check closes every deploy.
- Every change lands through a PR; deployment tasks record verification output in the PR/ledger.

---

### Task 1: Relay speaks the exec contract — `--socket` + env-var flag defaults

**Files (woodstar repo):**
- Modify: `cmd/relay/main.go`
- Create: `internal/relay/envdefault.go` + `envdefault_test.go`
- Test: extend `cmd/relay` covering socket mode (build-tag-free net test)

**Interfaces:**
- Produces: `relay --socket /path/x.sock --db /path/state.db` serves the full handler on a unix socket (mutually exclusive with `-addr`; `--db` is accepted as the spelling the platform spawns with — a two-dash alias of `-db`, which Go's flag package already parses). `envdefault.String(fs *flag.FlagSet, name, env, def, usage string) *string` registers a flag whose default is `os.Getenv(env)` when set, else `def`.
- Env names: `WOODSTAR_MEDIA` (importer base), `WOODSTAR_MEDIA_UPSTREAM`, `WOODSTAR_INDEXER_UPSTREAM`, `WOODSTAR_NOTIFY_UPSTREAM`, `WOODSTAR_UNFURL_UPSTREAM`, `WOODSTAR_APBRIDGE_UPSTREAM`, `WOODSTAR_ATBRIDGE_UPSTREAM`, `WOODSTAR_DOMAIN`, `WOODSTAR_PASSKEY_RP`, `WOODSTAR_NAME`.

- [ ] **Step 1: Failing tests.**

```go
// envdefault_test.go
func TestEnvDefaultPrecedence(t *testing.T) {
	t.Setenv("WOODSTAR_TEST_VAL", "from-env")
	fs := flag.NewFlagSet("t", flag.ContinueOnError)
	v := String(fs, "val", "WOODSTAR_TEST_VAL", "builtin", "usage")
	fs.Parse(nil)
	if *v != "from-env" { t.Fatalf("env did not beat default: %q", *v) }
	fs2 := flag.NewFlagSet("t2", flag.ContinueOnError)
	v2 := String(fs2, "val", "WOODSTAR_TEST_VAL", "builtin", "usage")
	fs2.Parse([]string{"-val", "from-flag"})
	if *v2 != "from-flag" { t.Fatalf("flag did not beat env: %q", *v2) }
}
```

Socket-mode test: start the relay main's serve path (extract a `listenAndServe(addr, socket string, h http.Handler) error` helper into `cmd/relay/main.go` or `internal/relay`) with a temp-dir socket, GET `/info` over a `net.Dial("unix", …)` http.Client, expect 200. Also: both `-addr` and `--socket` set → error naming the exclusivity.
- [ ] **Step 2: Run** `go test ./internal/relay/ ./cmd/relay/ -count=1` — FAIL.
- [ ] **Step 3: Implement.** Convert the relay's existing `flag.String` calls for the names above to `envdefault.String` (defaults unchanged, so current unit files behave identically). Add `socket := flag.String("socket", "", "serve on this unix socket instead of -addr (the CARLOS exec contract)")`; in serve: socket set → `net.Listen("unix", *socket)` after removing a stale path, `http.Serve(l, srv.Handler())`; both set → `log.Fatal`.
- [ ] **Step 4: Run** — PASS; `make test` green.
- [ ] **Step 5: Commit** `relay: exec contract — --socket listener, WOODSTAR_* env defaults`.

---

### Task 2: Relay first-boot `seed` subcommand + dev export endpoint

**Files (woodstar repo):**
- Modify: `cmd/relay/main.go` (subcommand dispatch beside `purge`), `internal/relay/server.go` (export route)
- Create: `internal/relay/seed.go` + `seed_test.go`

**Interfaces:**
- Produces: `relay seed --db <path>` — the argv the platform's exec seed mechanism invokes (manifest seed argv + `--db <path>` appended). Reads `WOODSTAR_SEED_FROM` (URL) and `WOODSTAR_SEED_TOKEN`; unset URL → exit 0 having done nothing (a fresh canary). Set → GET `WOODSTAR_SEED_FROM` with `Authorization: Bearer <token>`, stream to `<path>`, verify `PRAGMA integrity_check` via opening the DB, exit non-zero on any failure (the platform treats a failed seed as a failed first boot — nothing serves).
- Produces: relay flag `-export-token <t>` (env `WOODSTAR_EXPORT_TOKEN`) enabling `GET /internal/export.db`: 403 without the exact bearer token, else a `VACUUM INTO` copy of the live DB streamed and deleted after. Flag unset → 404 (endpoint does not exist; prod never sets it).

- [ ] **Step 1: Failing tests** (`seed_test.go`): (a) no `WOODSTAR_SEED_FROM` → Seed returns nil, no file created; (b) httptest server serving a valid sqlite file + matching token → file lands at `--db` path and opens; (c) wrong token → error, no file left behind (partial download removed); (d) export endpoint: without `-export-token` → 404; with it, wrong bearer → 403, right bearer → body that opens as sqlite.
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement** per the interface block; `Seed(dbPath string) error` in `internal/relay/seed.go`, wired in `main.go` as `case "seed":` parsing only `--db`.
- [ ] **Step 4: Run** — PASS; `make test`.
- [ ] **Step 5: Commit** `relay: seed subcommand (WOODSTAR_SEED_FROM) + token-gated dev export`.

---

### Task 3: `scripts/canary.sh` on the verb

**Files (woodstar repo):**
- Rewrite: `scripts/canary.sh`

**Interfaces:**
- Consumes: `carlos canary up -app woodstar-relay -account woodstar -console https://console.carloku.com -environment dev|dev-seeded -target linux-arm64 <binary>`; `canary down`; `canary list` (platform plan Task 4).

- [ ] **Step 1:** Rewrite, keeping the muscle memory and the guard rails of the old script (name-from-branch happens in the VERB now; the script's job is build + environment choice + ritual):

```sh
#!/usr/bin/env bash
# Per-feature canaries, CARLOS-native: one hibernating exec instance of
# the relay per branch, fronting the shared dev stack.
#   scripts/canary.sh up [--seed-dev]   # build this worktree's relay, canary it
#   scripts/canary.sh down              # tear this branch's canary down
#   scripts/canary.sh list
# After every `up`: the WebKit console check against the printed URL.
set -euo pipefail
cd "$(dirname "$0")/.."
CONSOLE="${WOODSTAR_CONSOLE:-https://console.carloku.com}"
ACCOUNT="${WOODSTAR_ACCOUNT:-woodstar}"
case "${1:-}" in
up)
  ENVB="dev"; [ "${2:-}" = "--seed-dev" ] && ENVB="dev-seeded"
  echo "building linux/arm64 relay from this worktree…"
  rm -rf .canary-build && mkdir -p .canary-build
  GOOS=linux GOARCH=arm64 go build -o .canary-build/relay ./cmd/relay
  carlos canary up -app woodstar-relay -account "$ACCOUNT" -console "$CONSOLE" \
    -environment "$ENVB" -kind binary -target linux-arm64 .canary-build/relay
  rm -rf .canary-build
  echo "now: (cd web && node scripts/console-check.mjs <the URL above>)"
  ;;
down) carlos canary down -app woodstar-relay -account "$ACCOUNT" -console "$CONSOLE" ;;
list) carlos canary list -app woodstar-relay -account "$ACCOUNT" -console "$CONSOLE" ;;
*) echo "usage: scripts/canary.sh up [--seed-dev] | down | list" >&2; exit 2 ;;
esac
```

- [ ] **Step 2:** `bash -n scripts/canary.sh`; run `up` against a fake `carlos` on PATH (a three-line stub echoing its argv) to check flag order.
- [ ] **Step 3: Commit** `canary.sh: carlos-native — one relay canary per branch, dev-stack fronted`.

---

### Task 4 (deploy): the dev stack

Executed live by the controlling session (SSM mutations = staged scripts, the D0.1 pattern). Verify each step before the next.

- [ ] **4.1** Ship + promote main to `edge` for all seven apps (`scripts/ship.sh` gains `CHANNEL=edge` support or run the loop by hand once); verify `carlos instances list` shows nothing yet on edge.
- [ ] **4.2** `carlos instances create -app woodstar-<svc> -host woodstar-<svc>-dev.bdm.oncarlos.com -addr 127.0.0.1:<port> -channel edge` for the seven (ports 8461–8467).
- [ ] **4.3** woodstar-infrastructure: add `units/dev/woodstar-<svc>-dev.service` — prod units transposed (`/data/woodstar-dev`, 846x ports, adopted paths `/opt/carlos/live/woodstar-<svc>-dev.bdm.oncarlos.com`, founder guards on relay/indexer/apbridge/atbridge, relay unit adds `-export-token` via `Environment=WOODSTAR_EXPORT_TOKEN=<minted>`); extend `litestream/woodstar.yml` with the four dev DBs → `woodstar-dev/` prefix; PR, Paul merges; staged box script installs + starts (dev starts EMPTY deliberately — founder guards satisfied by an explicit `install -o woodstar /dev/null`-style init? NO: dev's first boot is a legitimate founding, create the dbs by starting relay first and registering the dev founder account; record the founding passkey owner in woodstar-infrastructure README).
- [ ] **4.4** Stamp the seven dev routes' units (`carlos route -unit`, box-side, in the same staged script).
- [ ] **4.5** `carlos domains attach -app woodstar-relay -route woodstar-relay-dev.bdm.oncarlos.com dev.woodstar.app` — alias under the wildcard cert; verify `https://dev.woodstar.app` serves and a prod passkey signs in.
- [ ] **4.6** Verification battery (edge-hop): feed/media/search/webfinger on dev hosts; record in ledger.

### Task 5 (deploy): env bundles

- [ ] **5.1** `carlos env set -app woodstar-relay -environment dev` with: `WOODSTAR_MEDIA_UPSTREAM=http://127.0.0.1:8462 WOODSTAR_INDEXER_UPSTREAM=http://127.0.0.1:8463 WOODSTAR_NOTIFY_UPSTREAM=http://127.0.0.1:8464 WOODSTAR_UNFURL_UPSTREAM=http://127.0.0.1:8465 WOODSTAR_APBRIDGE_UPSTREAM=http://127.0.0.1:8466 WOODSTAR_ATBRIDGE_UPSTREAM=http://127.0.0.1:8467 WOODSTAR_MEDIA=http://127.0.0.1:8462 WOODSTAR_DOMAIN=woodstar.app`.
- [ ] **5.2** Same for `-environment dev-seeded` plus `WOODSTAR_SEED_FROM=http://127.0.0.1:8461/internal/export.db WOODSTAR_SEED_TOKEN=<the minted token>`.
- [ ] **5.3** `carlos instances enable -app woodstar-relay -seed "seed"` — the manifest seed argv (platform appends `--db <path>`); verify the manifest JSON in the bucket carries it.

### Task 6 (deploy): first live cycle

- [ ] **6.1** From a woodstar worktree on a scratch branch: `scripts/canary.sh up` → URL prints; WebKit console check passes; sign in with a throwaway passkey.
- [ ] **6.2** `scripts/canary.sh up --seed-dev` on a second branch → feed shows dev's seeded data.
- [ ] **6.3** `carlos canary list` shows both with TTLs; re-`up` one and watch the TTL refresh.
- [ ] **6.4** `carlos canary up -ttl 10m`, wait, verify the reaper retires it (record gone, route gone, list empty of it).
- [ ] **6.5** `scripts/canary.sh down` for the rest; update woodstar AGENTS.md canary-status note (the suspension is over — describe the new flow), woodstar-infrastructure README dev-stack section, and the platform ledger/memory.
