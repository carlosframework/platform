# 🤖 Plan A: Platform Core Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

> 🤖 Written by an LLM (Claude), per factor X.

**Goal:** One static `carlos` binary — registry, edge, lease, activator, releases + channels, static sites, host verbs, ops — extracted from Eleven and titogo, testable without AWS.

**Architecture:** Ports of proven code behind the seams Eleven already cut (`actBackend`, `actLease`, `autocert.Cache`), with titogo's three registry/router fixes carried in. All durable platform state is objects in a bucket (S3 in production, a directory in tests). No control-plane server.

**Tech Stack:** Go 1.26, pure Go / CGO_ENABLED=0, `modernc.org/sqlite`, `github.com/benbjohnson/litestream v0.5.14` (library, for the lease), `aws-sdk-go-v2/service/s3`, `golang.org/x/crypto/acme/autocert`.

## Global Constraints

- Module path `github.com/carlosframework/platform`; binary name `carlos`.
- Pure Go, `CGO_ENABLED=0`; build targets `linux/{arm64,amd64}`, `darwin/arm64`.
- Env prefix `CARLOS_`; service user `carlos`; dirs `/opt/carlos`, `/data`, `/run/carlos` (all overridable: `CARLOS_OPT_DIR`, `CARLOS_DATA_DIR`, `CARLOS_RUN_DIR`).
- SQLite pragma order everywhere: `busy_timeout=5000` **before** `journal_mode=WAL`, then `synchronous=NORMAL`; `SetMaxOpenConns(1)`. (titogo's lesson — WAL-first fails SQLITE_BUSY under concurrent open.)
- Migrations additive-only: `CREATE TABLE IF NOT EXISTS` + idempotent `ALTER` list forgiving `duplicate column`.
- Every source port cites its origin file in a header comment (`// Ported from lchat activator.go @ <sha>` style).
- 🤖 marker on every new prose file. Never on Go source.
- Commit after every green test cycle; `make test` = `go vet ./... && gofmt -l . (empty) && go test ./...`.

**Source checkouts (read-only quarries):**
- Eleven: `/home/paulca/github.com/elevenmessenger/messenger` (module `lchat`)
- titogo: `/home/paulca/github.com/tito/titogo` (module `github.com/teamtito/titogo`)
- Kass: `/home/paulca/github.com/kasstraining/kass` (read via `git show origin/main:<path>` — working tree is stale)

---

### Task A1: Module scaffold

**Files:**
- Create: `go.mod`, `main.go`, `Makefile`, `internal/version/version.go`
- Test: `internal/version/version_test.go`

**Interfaces:**
- Produces: `version.Build` (string var, set via `-ldflags "-X github.com/carlosframework/platform/internal/version.Build=<sha>"`), `main.go` subcommand dispatch `switch os.Args[1]` with cases `version` (implemented) and stubs that `log.Fatal("not implemented: <verb>")` for: `edge`, `agent`, `add`, `remove`, `instances`, `ship`, `promote`, `channels`, `canary`, `bootstrap`, `ops`, `vet`.

- [ ] **Step 1: Write failing test** — `internal/version/version_test.go`:

```go
package version

import "testing"

func TestBuildDefaultsToDev(t *testing.T) {
	if Build != "dev" {
		t.Fatalf("Build = %q, want dev", Build)
	}
}
```

- [ ] **Step 2: Run** `go test ./internal/version/` — FAIL (package missing).
- [ ] **Step 3: Implement** `internal/version/version.go` (`package version; var Build = "dev"`), `go.mod` (`module github.com/carlosframework/platform`, `go 1.26`), `main.go` dispatch printing `carlos <Build>` for `version`, `Makefile` with `test` and `build` targets (`CGO_ENABLED=0 go build -ldflags "-s -w -X .../internal/version.Build=$$(git rev-parse --short HEAD)" -o carlos .`).
- [ ] **Step 4: Run** `make test && go run . version` — PASS, prints `carlos dev`.
- [ ] **Step 5: Commit** `feat: carlos binary scaffold with subcommand dispatch`

---

### Task A2: Registry

**Files:**
- Create: `internal/registry/registry.go`, `internal/registry/registry_test.go`
- Port from: titogo `internal/carlos/registry.go` (base + fixes) and Eleven `registry.go` (extra columns)

**Interfaces:**
- Produces:

```go
package registry

type Route struct {
	Host, Slug, Kind, Socket, Addr, Status, LastError, DBPath string
	Version, PrevVersion string
	App, Pool, Region, Channel string
	Hibernate, Canary bool
	Replication string // "" | "stream" | "batched" | "daily"
	NextDue   int64
	CreatedAt int64
}
func Open(path string) (*Registry, error)
func (r *Registry) List() ([]Route, error)            // fresh connection (titogo fix)
func (r *Registry) Get(host string) (*Route, error)
func (r *Registry) Upsert(t Route) error
func (r *Registry) Delete(host string) error
func (r *Registry) SetVersions(host, ver, prev string) error
func (r *Registry) SetNextDue(host string, due int64) error
func (r *Registry) DueInstances(now int64) ([]Route, error)
func (r *Registry) SetHibernate(host string, on bool) error
func (r *Registry) Fingerprint() (string, error)       // fresh-connection fingerprint query
```

- `Kind` vocabulary: `instance | service | static`. `Addr` is new: a TCP upstream `127.0.0.1:<port>` used when `Socket` is empty — this is what lets whole-app tenants (Kass v1, titogo v1) sit behind the edge without unix-socket support.
- `Status` vocabulary (from titogo, all of it wired this time): `pending|creating|starting|issuing|ready|failed`.

- [ ] **Step 1: Port tests first.** Copy titogo `internal/carlos/registry_test.go` → adapt package/type names; keep `TestListSeesOtherHandlesCommits` verbatim in spirit (two handles on one file; write via B; A's `List` must see the insert and a status flip). Add `TestDueInstances` (insert two routes, one due, one future; `DueInstances(now)` returns exactly the due one) and `TestUpsertRoundTripsAllColumns` (every field of `Route` survives Upsert→Get).
- [ ] **Step 2: Run** `go test ./internal/registry/` — FAIL (no implementation).
- [ ] **Step 3: Port implementation.** Base: titogo `registry.go` (pragma order, `SetMaxOpenConns(1)`, fresh-connection `List`, additive migrate). Add columns from Eleven `registry.go:137`: `hibernate INTEGER DEFAULT 0`, `canary INTEGER DEFAULT 0`, `replication TEXT DEFAULT ''`, `next_due INTEGER DEFAULT 0`, plus new `app TEXT DEFAULT ''`, `pool TEXT DEFAULT ''`, `region TEXT DEFAULT ''`, `channel TEXT DEFAULT ''`, `addr TEXT DEFAULT ''`. Fingerprint query: titogo `router.go`'s `SELECT COUNT(*) || ':' || COALESCE(MAX(rowid),0) || ':' || COALESCE(SUM(rowid*17 + LENGTH(status)*3 + LENGTH(socket)),0) FROM routes` — extend the SUM with `+ LENGTH(addr)`.
- [ ] **Step 4: Run** `go test ./internal/registry/ -v` — PASS.
- [ ] **Step 5: Commit** `feat: registry — routes table with activator and placement columns`

---

### Task A3: Edge (router)

**Files:**
- Create: `internal/edge/edge.go`, `internal/edge/certcache.go`, `internal/edge/edge_test.go`
- Modify: `main.go` (wire `edge` verb)
- Port from: Eleven `router.go` (identity-free shape), titogo `router.go` (watcher fixes), titogo `internal/carlos/certcache.go`

**Interfaces:**
- Consumes: `registry.Registry`, `registry.Route` (A2).
- Produces:

```go
package edge

type Edge struct { /* reg, upstreams atomic.Pointer[map[string]upstream], act Activator, fallbackURL string */ }
type Activator interface { // implemented by A5; nil = no hibernation
	ServeHTTP(w http.ResponseWriter, r *http.Request, rt registry.Route, proxy http.Handler) bool
	RetireExcept(keep map[string]bool)
}
func New(reg *registry.Registry, act Activator) (*Edge, error)
func (e *Edge) Reload() error
func (e *Edge) Allowed(host string) bool               // autocert HostPolicy
func (e *Edge) ServeHTTP(w http.ResponseWriter, r *http.Request)
func Run(args []string)                                 // the `carlos edge` verb
```

- Route → proxy resolution: `Socket != ""` → unix proxy (port Eleven `unixProxy` + `dialUnixWithRetry`, 13s window); else `Addr != ""` → standard `httputil.NewSingleHostReverseProxy("http://" + Addr)` with the same Host-preservation; `Kind == "static"` → the static handler (stub until A8: 404).
- Watcher: 2s fingerprint poll via `registry.Fingerprint()` on a fresh connection, **first observation also reloads** (titogo fix); SIGHUP forces reload.
- Flags for `Run`: `-registry` (default `$CARLOS_DATA_DIR/registry.db`), `-http`, `-dev` (plain HTTP, no ACME), `-fallback` URL, `-acme-cache` (default `$CARLOS_DATA_DIR/acme`).
- Strip on port: everything Stripe/webhook/identity/`platformIndex` from titogo; keep Eleven's `:80` ACME + 301 + fallback shape.

- [ ] **Step 1: Write failing tests** — `internal/edge/edge_test.go`:

```go
func TestRoutesHostToTCPUpstream(t *testing.T)  // httptest backend on 127.0.0.1; registry row with Addr; GET via edge in -dev mode returns backend body, Host header preserved
func TestSkipsNotReadyRoutes(t *testing.T)      // Status=pending route → 404/fallback, Allowed()==false
func TestReloadPicksUpNewRoute(t *testing.T)    // add route via second registry handle, poke Reload(), served
func TestUnixSocketUpstream(t *testing.T)       // httptest.Server on a unix socket via net.Listen("unix"); Socket route proxies
```

- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Port implementation** per the interface block above.
- [ ] **Step 4: Run** `go test ./internal/edge/ -v` — PASS.
- [ ] **Step 5: Commit** `feat: edge — host router with unix and TCP upstreams, ACME, live reload`

---

### Task A4: Lease + parked replication

**Files:**
- Create: `internal/lease/lease.go`, `internal/lease/lease_test.go`
- Port from: Eleven `internal/activator/replica.go` + `replica_test.go` (near-verbatim)

**Interfaces:**
- Produces (same names as Eleven's package, so `activator.go`'s port in A5 is mechanical):

```go
package lease

const LeaseTTL = 15 * time.Minute
func Acquire(ctx context.Context, bucket, prefix, region string) (*Held, error)
func (h *Held) Err() error
func (h *Held) Release(ctx context.Context) error
func (h *Held) Replicate(ctx context.Context, dbPath string, syncInterval time.Duration) (*Replicator, error)
func (r *Replicator) SyncAndWait(ctx context.Context) error
func (r *Replicator) Err() error
func (r *Replicator) Abandon(ctx context.Context)
func (r *Replicator) Close(ctx context.Context) error   // release under ITS OWN 5s budget
func Restore(ctx context.Context, dbPath, bucket, prefix, region string) (bool, error)
type HeldError struct{ Owner string; ExpiresAt time.Time } // wraps litestream LeaseExistsError
```

Carry verbatim (these were learned live, keep the comments):
1. Lease **before** restore; spawn **before** replicate.
2. `SetMetaPath(".activator-<db>-litestream")` — never share a meta dir.
3. `Close` releases under its own 5s context, never the caller's.
4. S3-economics tuning: renew at TTL/3; `compactionLevels` 1h/6h/24h; `l0RetentionCheckInterval = 1h`; `dbMonitorInterval = 10s`.

- [ ] **Step 1:** `go get github.com/benbjohnson/litestream@v0.5.14` and the aws-sdk-go-v2 s3 deps Eleven's go.mod pins (copy exact versions from `/home/paulca/github.com/elevenmessenger/messenger/go.mod`).
- [ ] **Step 2: Port tests.** Copy Eleven `internal/activator/replica_test.go`; keep its live-vs-unit split exactly (unit tests must run with no AWS; anything needing S3 gates on `CARLOS_TEST_S3_BUCKET` being set and skips otherwise).
- [ ] **Step 3: Run** — FAIL. **Step 4: Port `replica.go` → `lease.go`** with renames only. **Step 5: Run** `go test ./internal/lease/` — PASS (live tests skipped).
- [ ] **Step 6: Commit** `feat: lease — single-writer S3 lease + litestream replication (from Eleven)`

---

### Task A5: Activator

**Files:**
- Create: `internal/activator/activator.go`, `internal/activator/backend_exec.go`, `internal/activator/activator_test.go`
- Port from: Eleven `activator.go` + `activator_test.go`

**Interfaces:**
- Consumes: `lease` (A4), `registry.Route` (A2).
- Produces: `activator.Service` implementing `edge.Activator` (A3); the seam interfaces exactly as Eleven cut them (`actBackend`, `actLease`, `actRep`, `actProc`, `actDueStore` — exported as `Backend`, `Lease`, `Rep`, `Proc`, `DueStore`); `Config{Bucket, Region, Prefix string; Idle time.Duration}` from `CARLOS_HIBERNATE_{BUCKET,REGION,PREFIX,IDLE}`; `ExecBackend` (the s3Backend port: exec `live/<host>` symlink with `/data/<host>.env`, `childEnv` stripping every `CARLOS_*` var before layering the env file).

Port decisions:
- Keep the whole state machine, sweeper, `convergeDecision`, singleflight wake, in-flight tracking, `errLeaseHeld` → 503 + Retry-After.
- Keep sidecar co-spawn hooks (`hasSidecar` = `/data/<host>-bot.env` exists → rename to `<host>-sidecar.env`) but the `X-Carlos-Sidecar` marker header is the only bot knowledge the platform keeps.
- Constants verbatim: stop 20s, spawnHealth 30s, converge grace 90s, sidecar backoff 2s→1m.

- [ ] **Step 1: Port tests.** Eleven `activator_test.go` uses fake backends — port wholesale; this is the highest-value test file in the whole extraction. Adapt names; zero AWS required.
- [ ] **Step 2: Run** — FAIL. **Step 3: Port `activator.go`** (rename `lchat`→`carlos` env/paths; import `lease` from A4; drop `mesh` field — single-box v1, keep the field as an interface stub so the mesh port slots in later). **Step 4: Run** `go test ./internal/activator/ -v` — PASS.
- [ ] **Step 5: Commit** `feat: activator — hibernation state machine with exec backend (from Eleven)`

---

### Task A6: Releases and channels

**Files:**
- Create: `internal/release/release.go` (manifest+signing), `internal/release/store.go` (bucket layout), `internal/release/bake.go`, `internal/release/versions.go`, `internal/release/release_test.go`, `internal/release/adopt.go`
- Modify: `main.go` (`ship`, `promote`, `channels`, `canary` verbs)
- Port from: Eleven `release.go`, `bake.go`, `versions.go`, parts of `updater.go`

**Interfaces:**
- Produces:

```go
package release

// Bucket layout (deployment bucket):
//   apps/<app>/releases/<version>/manifest.json     content-addressed, immutable
//   apps/<app>/releases/<version>/<artifact files>  binaries or static tree tar
//   apps/<app>/channels/<channel>.json              SIGNED channel pointer, CAS via If-Match
type Manifest struct {
	Schema  int    `json:"schema"`  // 1
	App     string `json:"app"`
	Version string `json:"version"` // git short sha
	Kind    string `json:"kind"`    // "binary" | "static"
	Commit, BuiltBy, BuiltAt string
	Artifacts map[string]Artifact   // key "linux-arm64" etc, or "site" for static
}
type Artifact struct { File, SHA256 string; Size int64 }
type ChannelPointer struct {
	Schema int; App, Channel, Version string
	PromotedAt time.Time
	History []string // previous versions, newest first, max 10 — rollback targets
}
type Store interface { // S3 in prod, DirStore in tests
	Get(ctx context.Context, key string) ([]byte, string, error)          // body, etag
	Put(ctx context.Context, key string, body []byte, ifMatch string) (string, error) // etag CAS; ifMatch "" = If-None-Match:*
	List(ctx context.Context, prefix string) ([]string, error)
}
func Ship(ctx context.Context, s Store, m Manifest, files map[string][]byte) error
func Promote(ctx context.Context, s Store, priv ed25519.PrivateKey, app, channel, version string) error
func Channel(ctx context.Context, s Store, pub ed25519.PublicKey, app, channel string) (*ChannelPointer, error)
func Rollback(ctx context.Context, s Store, priv ed25519.PrivateKey, app, channel string) error
```

- Signing: port Eleven's sign-the-base64-payload-bytes wrapper (`signedManifest{Payload, Sig}`) applied to `ChannelPointer` (channels are the trust boundary; release manifests are content-addressed so their hash is their integrity). Keys: `CARLOS_RELEASE_KEY` (Ed25519 seed, env only), pubkey pinned in the deployment's host config (`CARLOS_RELEASE_PUBKEY`), not baked into the binary.
- Bake windows: port `bake.go` intact (first-seen clock on the box, fail-closed, jitter; evacuation/rollback to a previously-seen version never bakes). Default holds: `canary/*`: 0, `beta`: 24h, `stable`: 72h — per-deployment override in host config.
- Adoption: port `versions.go` (`/opt/carlos/versions/<ver>/<app>`, `live/<host>` symlink, `pointLive`, `waitHealthyVersion`) + a minimal `adopt.go` `Pass(reg, store)` that: reads each distinct (app, channel) among routes, resolves the pointer, verifies+downloads artifacts, stages, repoints symlinks — awake hosts restart via proc cycle (activator converge), hibernating hosts symlink-only (never woken). Poisoned-build map ported.

- [ ] **Step 1: Write failing tests** — DirStore CAS semantics (`TestPutIfNoneMatchConflict`, `TestPutIfMatchStaleEtagFails`); `TestShipThenPromoteThenChannelRoundTrip` (ship v1, promote to canary/x, read back, verify signature); `TestRollbackNeverBakes` (promote v1→stable, first-seen now; promote v2→stable; rollback; pointer at v1 applies immediately); `TestTamperedPointerRejected` (flip a byte in sig).
- [ ] **Step 2: Run** — FAIL. **Step 3: Implement** (DirStore first — `os.ReadFile`/`os.WriteFile` + a `.etag` sidecar file with sha256 as etag; then the S3 store with `If-Match`/`If-None-Match`; then ports). **Step 4: Run** — PASS.
- [ ] **Step 5: Wire CLI verbs** in `main.go`: `carlos ship -app <a> -kind binary -version <sha> <files...>`, `carlos promote -app <a> <version> <channel>`, `carlos channels -app <a>`, `carlos canary -app <a> <files...>` = ship + promote to `canary/<branch>` + `add` a `<branch>.<canary-domain>` route on channel `canary/<branch>`.
- [ ] **Step 6: Commit** `feat: releases and channels — content-addressed artifacts, signed CAS channel pointers, bake windows`

---

### Task A7: Host verbs — bootstrap, agent, add/remove/instances

**Files:**
- Create: `internal/host/bootstrap.go`, `internal/host/units/*.service|*.timer` (embedded), `internal/host/agent.go`, `internal/host/cli.go`, `internal/host/host_test.go`
- Modify: `main.go`
- Port from: Eleven `bootstrap.go` + `deploy/systemd/*`, titogo `internal/carlos/cli.go`

**Interfaces:**
- Consumes: everything above.
- Produces: `carlos bootstrap` (writes units, dirs `/data /run/carlos /opt/carlos/{versions,live}`, `carlos` user, enables `carlos-edge.service` + `carlos-adopt.timer`); `carlos agent` = edge + activator + adopt loop in one process (the single-box role); `carlos add -app <a> -slug <s> -kind <k> [-addr|-socket] [-channel stable] [-hibernate] <host>`, `carlos remove <host>`, `carlos instances`.
- Units (ported from Eleven's, renamed, same hardening): `carlos-edge.service` (`User=carlos`, `AmbientCapabilities=CAP_NET_BIND_SERVICE`, `ProtectSystem=strict`, `ReadWritePaths=/data /run/carlos`, `NoNewPrivileges`, `MemoryDenyWriteExecute=yes`), `carlos-adopt.service`+`.timer` (hourly, `OnBootSec=5min`, `RandomizedDelaySec=10min`), `carlos-litestream.service`, `carlos-restore-verify.service`+`.timer` (daily).

- [ ] **Step 1: Tests** — `TestAddThenInstancesListsRoute`, `TestAddRejectsReservedSlug` (reserved list from `CARLOS_RESERVED_SLUGS`, comma-separated — configuration, not Tito's hardcoded list), `TestBootstrapWritesUnitsToStagingDir` (bootstrap with `-root <tmpdir>` writes every embedded unit; asserts `carlos-edge.service` contains `CAP_NET_BIND_SERVICE` and instance-adjacent units don't).
- [ ] **Step 2–4:** FAIL → implement → PASS.
- [ ] **Step 5: Commit** `feat: host verbs — bootstrap, agent, add/remove/instances`

---

### Task A8: Static serving class

**Files:**
- Create: `internal/edge/static.go`, `internal/edge/static_test.go`
- Modify: `internal/edge/edge.go` (route `Kind=="static"`), `main.go` (`ship -kind static` packs a dir into `site.tar.gz`)

**Interfaces:**
- Consumes: `release.Store`, `release.Channel` (A6).
- Produces: `newStaticHandler(app, channel string, store release.Store, pub ed25519.PublicKey, cacheDir string) http.Handler` — resolves the channel pointer (cached, re-checked every 60s), ensures `<cacheDir>/<app>/<version>/` is extracted (sha256-verified tar), serves with `http.FileServer` semantics + `index.html` fallback for extensionless paths + correct `Content-Type`. A pointer advance atomically swaps the served version (symlink `current` → version dir, `os.Rename` of a temp symlink).

- [ ] **Step 1: Tests** — `TestServesShippedTree` (ship a 3-file tree incl. `index.html` + `docs/page.html`; GET `/`, `/docs/page.html`, missing → 404); `TestChannelAdvanceSwapsContent` (promote v2, poke re-check, GET sees new body); `TestTamperedTarRejected`.
- [ ] **Step 2–4:** FAIL → implement → PASS.
- [ ] **Step 5: Commit** `feat: static serving class — channel-tracked file trees at the edge`

---

### Task A9: Ops — fleet litestream + restore-verify

**Files:**
- Create: `internal/ops/litestream.go`, `internal/ops/ops_test.go`
- Modify: `main.go` (`ops` verb: `litestream`, `restore-verify`)
- Port from: titogo `internal/ops/litestream.go` (config gen, round-trip parse, restore-verify) — genericized: bucket/prefix/data-dir from flags/env, unit names `carlos-*`, **skip any DB whose route has `hibernate=1`** (Eleven's two-replicators lesson; read the registry the way Eleven's `fleet-backup.sh` does).

- [ ] **Step 1: Tests** — `TestConfigGenSkipsHibernatingRoutes` (registry with 2 routes, one hibernating; generated YAML lists only the other's DB); `TestConfigRoundTrip` (titogo's parse test, ported); `TestCheckRestoredDBRejectsEmptySchema`.
- [ ] **Step 2–4:** FAIL → implement → PASS. **Step 5: Commit** `feat: ops — generated fleet litestream config + daily restore proof`

---

### Task A10: `carlos vet` + end-to-end smoke

**Files:**
- Create: `internal/vet/vet.go`, `internal/vet/vet_test.go`, `e2e_test.go` (root)

**Interfaces:**
- Produces: `carlos vet -app <a> -version <v>` — checks manifest validity, artifact hashes, and (binary kind) boots the binary with `-socket <tmp>` and polls `/healthz` ≤10s.
- `e2e_test.go` — the whole loop in a temp dir with DirStore and `-dev` edge: ship a tiny test app (build `testdata/echoapp` — 30-line http server answering `/healthz` and echoing its `BUILD` env), promote to `canary/x`, `add` a route, run agent, GET through the edge, promote v2, adopt pass, GET sees v2, rollback, GET sees v1.

- [ ] **Steps:** tests FAIL → implement → PASS → **Commit** `feat: vet + end-to-end release/adopt/rollback smoke test`

---

## Self-review notes (applied)

- Spec §5 lease phrasing ("lock and manifest are one object") vs reality: Eleven's lease is a separate `lock.json` with ETag CAS providing the same torn-state guarantee; spec amended alongside this plan.
- Mesh (heartbeats/HRW/route replication), root-domain identity, relocation, sidecar runtime: deliberately absent from Plan A (single-box deployments first); the ports are catalogued in the roadmap for the next plan cycle.
- Every task runs without AWS; live S3 paths gate on `CARLOS_TEST_S3_BUCKET`.
