# Private Instances Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Members rent platform-provisioned dedicated EC2 boxes (managed
fleets) from the console/CLI, billed hourly through a `box_hours` meter.

**Architecture:** A managed fleet is an ordinary customer fleet whose boxes
the platform provisions via a new `compute.Provisioner` seam (objstore's
idempotent-walk pattern, EC2 implementation). Bootstrap is cloud-init only:
the console mints the fleet token and bakes everything into user-data; the
box fetches its binary through the store door. Pricing comes from a
root-signed catalog captured onto a console-side box record at provision
time.

**Tech Stack:** Go, aws-sdk-go-v2 (`service/ec2` is a NEW dependency —
`go get` needs the sandbox off and GOPROXY unset), sqlite (console store +
registry), OpenTofu (pinfra grant only).

**Spec:** `docs/superpowers/specs/2026-08-12-private-instances-design.md`.
Read it first. Host-tier vocabulary from
`2026-08-12-app-trust-classes-design.md` §2.

## Global Constraints

- Gate before every commit: `go build ./... && go vet ./... && go test ./... -count=1` clean, `gofmt -l` clean on touched files, plus `GOOS=darwin go build ./...` (internal/host links into the Mac CLI).
- Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`; disable sandbox when the toolchain reports read-only fs, and for the one `go get` in Task 7.
- Wire shapes are additive; anything written before the change must still parse. New registry columns via `ALTER TABLE` guarded like `fleets.go`'s tags migration; new JSON fields `omitempty`.
- Console gate order: session → CSRF → owner (byte-identical 404) → freshAuth LAST. Member doors ride `s.cli.write.allow` + audit; operator doors gate on `store.IsOperator` → bare 404.
- Tests that shell out to the carlos binary use `carlosTestEnv` + scratch `cmd.Dir`.
- Meter names are frozen once shipped: the new meter is exactly `box_hours`.
- Money/pricing floats are USD; catalog price is captured at provision time onto the box record — running boxes never reprice.
- Branch: work stacks on `trust-placement` (specs already there). Everything lands through a PR; never merge to main locally.
- Phase 1 (Tasks 1–4) is independently shippable and fixes the Pi runbook's manual `carlos add` step; open it as its own PR before starting Phase 2 if review latency matters.

---

## Phase 1 — plumbing (shippable alone)

### Task 1: Fleet-route materialization on platform boxes

Retires the manual `carlos add <hostname>` on the edge box for fleet-placed
apps (`infra/dev/region-pi.md:68-77`). Today `Reconcile` skips any record
whose `Region` is not exactly `cfg.Region` (`internal/provision/reconcile.go:421`),
so fleet-placed records (`Region == "fleet/<name>"`) mint nothing on the
platform edge and the edge has no row to dispatch through. A platform box
(one whose own region does NOT parse as a fleet placement) must mint an
edge-dispatch row: same Host/App/Account/Kind/Channel/Region as the record,
**no Socket, no DBPath** — the shape `internal/domains/reconcile.go:696-718`
already uses for fleet-placed alias rows, and exactly what
`edge.go:325`'s `registry.FleetPlacement(t.Region)` branch dispatches via
`fleetProxy`.

**Files:**
- Modify: `internal/provision/reconcile.go` (jurisdiction check ~line 421; `routeFor` ~line 172)
- Test: `internal/provision/reconcile_test.go`
- Modify: `infra/dev/region-pi.md:63-77` (delete the manual-`carlos add` block; state that placement now materializes the edge row)

**Interfaces:**
- Consumes: `registry.FleetPlacement(region string) (fleet string, ok bool)`, existing `routeFor(rec, dataDir, seed)`.
- Produces: behavior only — a platform box's pass mints fleet-dispatch rows. Later tasks rely on it implicitly (rented boxes are useless if placement isn't self-serve).

- [ ] **Step 1: Write the failing test** in `reconcile_test.go`, following the file's existing harness (in-memory registry + record store fixtures already there — copy the arrange style of the nearest minting test):

```go
// TestReconcileMintsFleetDispatchRowOnPlatformBox: a record with
// Region "fleet/pi" reconciled by a box whose own Region is "" must
// mint a socketless, dbless route carrying the record's region, so the
// edge can dispatch it through fleetProxy. A box whose own Region IS a
// fleet placement must NOT mint foreign fleets' rows.
func TestReconcileMintsFleetDispatchRowOnPlatformBox(t *testing.T) {
	reg, store := newReconcileFixture(t) // whatever helper the file already uses
	writeRecord(t, store, provision.Record{
		Host: "pi-demo.bab.oncarlos.com", App: "pi-demo", Account: "bab",
		Pool: "shared", Region: "fleet/pi", Channel: "canary/pi-demo",
	})
	runReconcile(t, reg, store, provision.Config{Region: "", Pools: []string{"shared"}})
	rt, err := reg.Lookup("pi-demo.bab.oncarlos.com")
	if err != nil {
		t.Fatalf("fleet-dispatch row not minted: %v", err)
	}
	if rt.Socket != "" || rt.DBPath != "" {
		t.Fatalf("dispatch row must be socketless/dbless, got socket=%q db=%q", rt.Socket, rt.DBPath)
	}
	if rt.Region != "fleet/pi" || !rt.Provisioned {
		t.Fatalf("row must carry the fleet region and Provisioned, got region=%q prov=%v", rt.Region, rt.Provisioned)
	}
}

func TestReconcileFleetBoxSkipsForeignFleetRecords(t *testing.T) {
	reg, store := newReconcileFixture(t)
	writeRecord(t, store, provision.Record{
		Host: "x.bab.oncarlos.com", App: "x", Account: "bab",
		Pool: "shared", Region: "fleet/other", Channel: "canary/x",
	})
	runReconcile(t, reg, store, provision.Config{Region: "fleet/pi", Pools: []string{"shared"}})
	if _, err := reg.Lookup("x.bab.oncarlos.com"); err == nil {
		t.Fatal("fleet box must not mint another fleet's dispatch row")
	}
}
```

Adapt fixture/helper names to what `reconcile_test.go` actually defines — read the file before writing; do not invent a parallel harness.

- [ ] **Step 2: Run to verify failure** — `go test ./internal/provision/ -run TestReconcileMints -count=1` → FAIL (row not minted).

- [ ] **Step 3: Implement.** In the jurisdiction check, replace the flat skip with:

```go
_, recIsFleet := registry.FleetPlacement(rec.Region)
_, selfIsFleet := registry.FleetPlacement(cfg.Region)
switch {
case rec.Region == cfg.Region && poolServed(cfg.Pools, rec.Pool):
	// existing full-fat path: serve it here (fleet box serving its own fleet
	// falls in this arm — rec.Region == cfg.Region == "fleet/<name>").
case recIsFleet && !selfIsFleet && poolServed(cfg.Pools, rec.Pool):
	// Platform box + fleet-placed record: mint the DISPATCH row only.
	// routeFor gives the full local shape; blank the local-serving halves.
default:
	continue // another agent's jurisdiction, not this pass's business
}
```

In the dispatch arm, derive `want := routeFor(rec, cfg.DataDir, seed)` then
`want.Socket, want.DBPath = "", ""` before the existing mint/adopt/converge
machinery runs. The removal phase at `reconcile.go:653` needs the mirrored
condition (a platform box has removal authority over the dispatch rows it
minted — same `Provisioned` + scope + record-gone triple; scope for a
dispatch row is `recIsFleet && !selfIsFleet`). Keep every existing
protection (shape-mismatch refusal, duplicate-host arbitration) on this
path; the dispatch shape goes through the same `shapeMismatch` gate.

- [ ] **Step 4: Run the full provision package** — `go test ./internal/provision/ -count=1` → PASS, including every pre-existing removal-phase test.
- [ ] **Step 5: Update `infra/dev/region-pi.md`** — delete the `carlos add` block, replacing with one sentence: placement mints the edge dispatch row within a serial poll (2s) since this change.
- [ ] **Step 6: Gate + commit** — `git commit -m "provision: platform boxes materialize fleet-dispatch routes"`.

### Task 2: Managed fleets in the registry + console refusal walls

**Files:**
- Modify: `internal/registry/fleets.go` (Fleet struct ~line 29; DDL/migration ~lines 103-131; CreateFleet ~line 169)
- Modify: `internal/console/fleets.go` (AddBox ~line 256, DetachBox ~line 416)
- Test: `internal/registry/fleets_test.go`, `internal/console/fleets_test.go` (or the console API test file that exercises those doors)

**Interfaces:**
- Consumes: existing `CreateFleet(name, account, bucket string)`.
- Produces: `Fleet.Managed bool`; `registry.CreateManagedFleet(name, account, bucket string) error`; `(*Registry).FleetManaged(name string) (bool, error)`. Task 10's provision walk calls both.

- [ ] **Step 1: Failing registry test** — `CreateManagedFleet` round-trips `Managed=true`; migration test: open a DB created by the OLD DDL (the tags migration test shows the pattern), assert `ALTER TABLE fleets ADD COLUMN managed` applies and old rows read `Managed=false`.
- [ ] **Step 2: Run → FAIL.**
- [ ] **Step 3: Implement** — additive column `managed INTEGER NOT NULL DEFAULT 0` via the same guarded-ALTER idiom as `fleet_boxes.tags` (`fleets.go:127`); bump `rev` discipline unchanged. `CreateManagedFleet` = `CreateFleet` + managed bit in the same INSERT.
- [ ] **Step 4: Failing console test** — `AddBox` and `DetachBox` doors return the byte-identical 404 for a managed fleet (BYO verbs never touch platform-owned metal; `carlos boxes rm` is the only exit, Task 10). Rotate stays allowed (token hygiene is trust-neutral).
- [ ] **Step 5: Implement the two refusals** — in each handler, after `apiFleet`, `if managed, _ := reg.FleetManaged(name); managed { http.NotFound(w, r); return }` with a comment naming Task 10's door as the managed path.
- [ ] **Step 6: Gate + commit** — `"fleets: managed bit; BYO doors refuse managed fleets"`.

### Task 3: Economics sweep sees fleet-prefixed boxes

Today `sweepUsage` (`internal/console/economicspass.go:283`) lists only
`metrics/boxes/` and `usage/edge/` at the bucket root; a fleet box publishes
under `fleets/<name>/…` (`CARLOS_STATUS_PREFIX`) and is invisible to the
dashboard and statements.

**Files:**
- Modify: `internal/console/economicspass.go` (`sweepUsage`)
- Test: the economics pass test file beside it (find the existing `sweepUsage` fixture and extend it)

**Interfaces:**
- Consumes: `s.cfg.Releases.ListDirs`, `metrics.DayKey`, `usage.EdgeBoxesPrefix`.
- Produces: sweep box keys namespaced `"<fleet>/<label>"` for fleet-resident boxes (bare `<box>` unchanged for platform boxes). Task 13's revenue pairing and the existing `BoxSpec` lookup key on that name.

- [ ] **Step 1: Failing test** — seed the fake store with `fleets/pi/metrics/boxes/pi-1/days/<date>.json` (reuse the fixture's platform-box day-rollup bytes) plus a `fleets/` dir marker; assert the sweep's `PerBox` contains `"pi/pi-1"` with the same hours a root-level box would get, and that `EgressMetered["pi/pi-1"]` flips when `fleets/pi/usage/edge/pi-1/` has a day.
- [ ] **Step 2: Run → FAIL.**
- [ ] **Step 3: Implement** — before the day loop, `fleetDirs, _ := s.cfg.Releases.ListDirs(ctx, "fleets/")`; build a slice of `(displayPrefix, metricsPrefix, edgePrefix)` tuples: the root pair plus one per fleet (`"<fleet>/"`, `"fleets/<fleet>/metrics/boxes/"`, `"fleets/<fleet>/usage/edge/"`). Iterate tuples everywhere the two prefixes are used today; box display name = `displayPrefix + box`. A fleet listing failure logs and skips that fleet, never fails the sweep (the removal-phase fail-safe idiom).
- [ ] **Step 4: Full package test → PASS. Gate + commit** — `"economics: sweep discovers fleet-prefixed box telemetry"`.

### Task 4: Boxes report their instance type

Kills hand-entered `BoxSpec` for managed boxes: catalog rate lookup (Task
13) and the operator dashboard need to know what hardware a box is.

**Files:**
- Modify: `internal/status/snapshot.go` (`BoxMetrics` ~line 103)
- Modify: `internal/host/metrics_loop.go` (where `BoxMetrics` is populated for the heartbeat, ~line 782 region)
- Test: `internal/status/status_test.go` (additive-parse test), `internal/host` test beside the sampler

**Interfaces:**
- Produces: `BoxMetrics.InstanceType string \`json:"instance_type,omitempty"\``; host-side helper `imdsInstanceType(ctx) string` returning `""` off-EC2 (never an error — absence is normal on a Pi).
- Consumes: `aws-sdk-go-v2/feature/ec2/imds` (already an indirect dep — promote to direct in go.mod; the public-IP probe shows usage).

- [ ] **Step 1: Failing test** — a stored `BoxMetrics` JSON *without* the field parses (additive contract); one *with* `"instance_type":"t4g.small"` round-trips.
- [ ] **Step 2: Run → FAIL** (field unknown). **Step 3: Add the field**; in the metrics loop, populate once at startup via `imds.New(imds.Options{}).GetMetadata(ctx, &imds.GetMetadataInput{Path: "instance-type"})` with a 1s timeout, cached for the process lifetime; empty on any error.
- [ ] **Step 4: PASS + `GOOS=darwin go build ./...` (imds is pure Go — verify). Gate + commit** — `"status: boxes report instance type from IMDS"`.

---

## Phase 2 — the rental product

### Task 5: The `box_hours` meter

**Files:**
- Modify: `internal/usage/usage.go:16-24`
- Test: `internal/usage/statement_test.go`

**Interfaces:**
- Produces: `MeterBoxHours = "box_hours"`. Tasks 10/13 write and price it.

- [ ] **Step 1: Failing test** — `UpsertStatement` accepting a delta on `usage.MeterBoxHours` round-trips through the CAS and lands in the month's statement beside existing meters.
- [ ] **Step 2: Run → FAIL** (undefined). **Step 3: Add the constant** with a doc line: "hours a rented dedicated box existed for the account — priced from the catalog rate captured on its box record, never from the rate sheet."
- [ ] **Step 4: PASS. Gate + commit** — `"usage: box_hours meter"`.

### Task 6: Root-signed catalog object

**Files:**
- Create: `internal/release/catalog.go` (+ `catalog_test.go`)
- Modify: `internal/console/economicsview.go` + `server.go` (operator door), `economics.go` (CLI verb, optional display)

**Interfaces:**
- Produces:

```go
type CatalogRow struct {
	Provider     string  `json:"provider"` // "aws" only in v1
	Region       string  `json:"region"`   // cloud region, e.g. "eu-west-1"
	InstanceType string  `json:"instance_type"`
	Arch         string  `json:"arch"` // "arm64" only in v1
	HourlyUSD    float64 `json:"hourly_usd"`
	AMI          string  `json:"ami"` // pinned per row — never most_recent at provision time
	RootGB       int     `json:"root_gb"`
}
type Catalog struct {
	Schema int          `json:"schema"` // 1
	Rows   []CatalogRow `json:"rows"`
	Actor  string       `json:"actor,omitempty"`
	SetAt  time.Time    `json:"set_at"`
}
const CatalogKey = "economics/catalog.json"
func SetCatalog(ctx context.Context, s Store, priv ed25519.PrivateKey, c *Catalog, actor string) error
func ReadCatalog(ctx context.Context, s Store, pub ed25519.PublicKey) (*Catalog, error)
```

- [ ] **Step 1: Failing tests** modeled 1:1 on `production_test.go`: sign/read round-trip; tampered payload refused; wrapper carrying a key grant refused (root-ONLY, same reasoning: a scoped key must not set prices); CAS conflict surfaces `ErrCASConflict`; `SetAt` strictly-after bump on same-second rewrite.
- [ ] **Step 2: Run → FAIL. Step 3: Implement** by transliterating `production.go`'s `SetProduction`/`verifyProductionFlag` pair — same `signedWrapper` envelope, same validate-refuses-grant, no tombstone check (deployment-level object, not per-app). Row validation: every field non-empty, `HourlyUSD > 0`, `(provider, region, instance_type)` unique.
- [ ] **Step 4: Console operator door** — `POST /fleet/economics/catalog` (session → CSRF → `store.IsOperator` → 404 shape identical to the scenario doors in `server.go:597-612`), body = rows JSON, signs with the console's release key exactly where the promote door gets it; `GET` renders in the economics page. Failing handler test first, then implement.
- [ ] **Step 5: PASS. Gate + commit** — `"economics: root-signed instance catalog"`.

### Task 7: `compute.Provisioner` seam + fake

**Files:**
- Create: `internal/compute/provisioner.go`, `internal/compute/fake.go`, `internal/compute/fake_test.go`

**Interfaces:**
- Produces (Tasks 8/10 consume verbatim):

```go
package compute

// Provisioner is the compute half of the objstore seam: everything the
// console needs a cloud to do for a managed fleet box. Every method is
// idempotent — "already exists" and "already gone" are successes — and
// identity is the deterministic name/tag pair (fleet, label), never a
// state file.
type Provisioner interface {
	// EnsureProfile creates (if absent) the per-fleet IAM role + instance
	// profile scoped to exactly bucketARN, and answers the profile name.
	EnsureProfile(ctx context.Context, fleet, bucketARN string) (profile string, err error)
	// EnsureBox launches the instance if no live instance carries the
	// (fleet, label) tags, and answers its cloud id either way.
	EnsureBox(ctx context.Context, req BoxRequest) (cloudID string, err error)
	// DescribeBox answers lifecycle state ("pending"|"running"|
	// "terminated"|"absent") for a cloud id.
	DescribeBox(ctx context.Context, cloudID string) (state string, err error)
	// TerminateBox is idempotent: absent and already-terminated succeed.
	TerminateBox(ctx context.Context, cloudID string) error
	// DeleteProfile removes the fleet's role + profile once its last box
	// is gone. Absent succeeds.
	DeleteProfile(ctx context.Context, fleet string) error
}

type BoxRequest struct {
	Fleet, Label string
	Region       string // cloud region from the catalog row
	InstanceType string
	AMI          string
	RootGB       int
	Profile      string // from EnsureProfile
	UserData     string // cloud-init, Task 9
}
```

- [ ] **Step 1: Failing fake tests** — EnsureBox twice with same (fleet,label) returns the same id and one instance; TerminateBox twice succeeds; DescribeBox on unknown id → "absent"; fake records UserData for Task 10's walk test to assert on.
- [ ] **Step 2: Run → FAIL. Step 3: Implement the in-memory fake** (map keyed `fleet+"/"+label`, mutex, monotonic fake ids `i-fake-N`).
- [ ] **Step 4: PASS. Gate + commit** — `"compute: provisioner seam + fake"`.

### Task 8: AWS implementation

**Files:**
- Create: `internal/compute/aws.go` (+ `aws_test.go` for pure helpers only — no live-AWS tests)
- Modify: `go.mod` (add `github.com/aws/aws-sdk-go-v2/service/ec2` — sandbox OFF for the `go get`)

**Interfaces:**
- Consumes: Task 7's interface. Mirrors `internal/objstore/aws.go`'s structure exactly: per-region client cache (the `S3ClientFor` pattern), every "already exists/gone" mapped to success.
- Produces: `compute.NewAWS(ctx) (Provisioner, error)` reading ambient credentials like objstore's constructor.

- [ ] **Step 1: Failing tests for the pure parts** — tag-filter builder (`carlos:managed-fleet=<fleet>`, `carlos:box-label=<label>`, state filter excludes terminated); IAM assume-role/trust and inline bucket policy documents as `json.Marshal`-ed structs compared to golden strings (objstore's policy-doc test shows the pattern); error classifier maps `IncorrectInstanceState`/`InvalidInstanceID.NotFound`/`EntityAlreadyExists`/`NoSuchEntity` to the idempotent successes.
- [ ] **Step 2: Run → FAIL. Step 3: Implement.** `EnsureBox`: `DescribeInstances` by tag pair first (id if a non-terminated instance exists), else `RunInstances` with `TagSpecifications` (instance + volume), `IamInstanceProfile{Name}`, `MetadataOptions{HttpTokens: required}`, gp3 encrypted root of `RootGB`, `UserData` base64. `EnsureProfile`: role (`ec2.amazonaws.com` trust) + inline policy (ListBucket on the bucket, Get/Put/DeleteObject under it — same scope as `region-remote-host`'s user) + instance profile + add-role, each step already-exists-tolerant; profile name `carlos-fleet-<fleet>`. No SG creation in v1: boxes are outbound-only (tunnel), the default SG's no-ingress is correct — record that as a comment.
- [ ] **Step 4: PASS + darwin build. Gate + commit** — `"compute: AWS EC2/IAM provisioner"`.

### Task 9: Cloud-init user-data builder

**Files:**
- Create: `internal/console/userdata.go` (+ `userdata_test.go`)

**Interfaces:**
- Produces: `buildBoxUserData(p boxUserDataParams) string` where

```go
type boxUserDataParams struct {
	Fleet, Label, Token string // token PLAINTEXT — minted this walk, never stored
	TunnelURL           string // e.g. https://<edge tunnel host>
	Bucket, BucketRegion string
	ReleasePubKey       string
	StatusRegion        string // display, e.g. "eu-west-1"
}
```

- Consumes: store-door auth contract — binary fetch is
  `curl -fsS -H "Carlos-Tunnel-Name: <fleet>/<label>" -H "Authorization: Bearer <token>" <TunnelURL>/store/o/bootstrap/carlos` (`storedoor.go:99-115`, F7 sanctioned path).

- [ ] **Step 1: Failing test** — the emitted script contains, in order: the host-init shape (carlos user, `/data` 0711, `/opt/carlos/{versions,live}`, `/etc/carlos`, tmpfiles line — transliterate pinfra `flagship/host-init.sh`, it is 33 lines); a `host.env` heredoc with EXACTLY the fleet contract keys `AWS_REGION` (bucket's region — the PermanentRedirect trap, pinfra 896bb12), `CARLOS_DATA_DIR`, `CARLOS_HIBERNATE_BUCKET`, `CARLOS_HIBERNATE_REGION`, `CARLOS_FLEET`, `CARLOS_FLEET_BOX`, `CARLOS_REGION=fleet/<name>`, `CARLOS_RELEASE_PUBKEY`, `CARLOS_TUNNEL_URL`, `CARLOS_TUNNEL_NAME=<fleet>/<label>`, `CARLOS_TUNNEL_TOKEN`, `CARLOS_TRUST_TIER=0`, `CARLOS_STATUS_PREFIX=fleets/<name>/`, `STATUS_BOX_REGION` and **no** `CARLOS_DEPLOYMENT_BUCKET` and **no** `AWS_SHARED_CREDENTIALS_FILE` (instance profile, not keys); the curl fetch with both auth headers; `install -m 0755` then plain `/opt/carlos/carlos bootstrap` (never `-offcloud`: a managed box authenticates via its EC2 instance profile, `-offcloud` — bootstrap.go:116 — is for boxes without one, and gates on a staged 0600 `/etc/carlos/credentials` file this box never stages); `systemctl start carlos-edge`. Also assert `chmod 0600 /etc/carlos/host.env` precedes bootstrap (hygiene — the file holds a bearer token — not a bootstrap precondition) and the token appears ONLY inside the heredoc.
- [ ] **Step 2: Run → FAIL. Step 3: Implement** as one `fmt.Sprintf` on a `#cloud-config`-free plain `#!/bin/bash -eu` script (user-data as shell script — same mechanism host-init.sh uses today); retry loop (5×, 10s sleep) around the curl: the edge may not have reloaded the new channel auth in the first seconds.
- [ ] **Step 4: PASS. Gate + commit** — `"console: cloud-init user-data for managed boxes"`.

### Task 10: Box records, quotas, and the provision/terminate walks

The console-side heart. Sync idempotent walk in the handler (objstore §5
pattern), re-run to repair.

**Files:**
- Modify: `internal/console/store.go` (two tables + accessors)
- Create: `internal/console/boxes.go` (walks + API doors), `internal/console/boxes_test.go`
- Modify: `internal/console/authcli.go:294-302` (route the three doors), `cmd/console/main.go` (compute backend wiring beside `storeBackend()`, ~line 370)

**Interfaces:**
- Consumes: `compute.Provisioner` (Task 7/8), `buildBoxUserData` (Task 9), `objstore.Provisioner.EnsureBucket` (data bucket, + apply the hardening TODO noted in the spec: versioning/SSE/public-access-block get added to `objstore` EnsureBucket in this task — additive, existing callers unaffected), `registry.CreateManagedFleet`/`FleetManaged` (Task 2), `mintFleetToken` + `AddFleetBox` (existing), `release.ReadCatalog` (Task 6).
- Produces:

```go
// console store
type RentedBox struct {
	Account, Fleet, Label, Provider, Region, InstanceType, CloudID string
	HourlyUSD                                                      float64
	ProvisionedAt                                                  time.Time
	TerminatedAt                                                   *time.Time
}
func (st *Store) CreateRentedBox(b RentedBox) error
func (st *Store) ListRentedBoxes(account string) ([]RentedBox, error) // "" = all
func (st *Store) MarkRentedBoxTerminated(fleet, label string, at time.Time) error
func (st *Store) BoxQuota(account string) int // override table, else env default

// doors (authcli routing)
POST /api/cli/boxes/{account}            // create: {fleet, region, instance_type, count}
GET  /api/cli/boxes/{account}            // ls (rows + heartbeat age from status)
POST /api/cli/boxes/{account}/{fleet}/{label}/rm
```

- Env (fatal-at-boot when backend set, exactly like `CARLOS_STORE_*`): `CARLOS_COMPUTE_BACKEND=aws`, `CARLOS_COMPUTE_BUCKET_PREFIX` (fleet data buckets `<prefix>-<fleet>`), `CARLOS_BOXES_QUOTA_DEFAULT` (default `2`), plus reuse of existing `CONSOLE_ORIGIN`-adjacent tunnel host env for the user-data's TunnelURL — read what the fleet BYO page (`templates/fleet_byo.html` handler) already uses for that value and consume the same source.

- [ ] **Step 1: Failing walk tests** against the fake provisioner + fake store: create walk (happy path) leaves — managed fleet row, fleet_boxes row (hashed token), rented_boxes row with the catalog rate captured, fake instance carrying user-data whose heredoc holds the SAME plaintext token that hashes to the fleet_boxes row; create refuses when active boxes ≥ quota (413-shaped JSON error the CLI can print); create with unknown catalog row → 404-shaped refusal; re-run after a simulated half-failure (fake configured to error after EnsureBucket) completes without duplicating anything; rm walk terminates, stamps TerminatedAt, sets fleet-box status detached, and REFUSES while any route still targets `fleet/<name>` bound to that label (placement first — the door names the blocking hosts); quota door: operator-only override.
- [ ] **Step 2: Run → FAIL. Step 3: Implement.** Walk order (create): catalog lookup → quota gate → `CreateManagedFleet` (idempotent: exists+managed+same-account is fine, exists-unmanaged refuses) → `EnsureBucket` + hardening → `EnsureProfile` → `mintFleetToken` + `AddFleetBox` → `buildBoxUserData` → `EnsureBox` → `CreateRentedBox` → bucket mirror write `fleets/<fleet>/boxes/<label>.json` (additive info object: provider/region/type/provisioned_at, NO token) → serial bump. Any error: return it with the step name; the door is re-runnable (every step idempotent; `AddFleetBox` re-run rotates via `SetFleetBoxToken` when the box row is detached, else `ErrFleetBoxActive` maps to "already provisioned"). Audit line per mutation (the fleets doors show the shape). Gates: session → CSRF → member-of-account (byte-identical 404) → write limiter.
- [ ] **Step 4: PASS. Step 5: Retention** — `rm` parks, never deletes, the data bucket: write `fleets/<fleet>/retire.json` `{parked_at, reap_after: parked_at+720h}`; an economics-pass step (small function in `boxes.go`, called from `StartEconomicsPass`'s hourly loop) reaps EMPTY-and-expired fleets via `objstore.EmptyBucket`+`DeleteBucket`+`compute.DeleteProfile` only when every box row is terminated. Failing test: unexpired fleet untouched; expired fleet reaped; fleet with a live box never reaped.
- [ ] **Step 6: Gate + commit** — `"console: managed-box provision/terminate walks, quotas, retention"`.

### Task 11: `carlos boxes` CLI verbs

**Files:**
- Create: `boxes.go` (root package, beside `fleets.go` — copy its command scaffolding, signed-in-only via `fleetsSignedInSession` pattern)
- Test: root-package CLI test beside the fleets one (carlosTestEnv + scratch dir + httptest console stub)

**Interfaces:**
- Consumes: Task 10's three doors.
- Produces: `carlos boxes create -fleet <name> -region <r> -type <t> [-count n]`, `carlos boxes ls`, `carlos boxes rm -fleet <name> -label <l>`.

- [ ] **Step 1: Failing CLI tests** — create posts the right JSON and then POLLS `GET /api/cli/boxes/{account}` until the new label reports a heartbeat age < 30s or 5 minutes elapse (stub flips heartbeat on the Nth poll; test asserts the success line names the box and its fleet placement hint `carlos apps place -app X -target fleet/<name>`); ls renders type/region/rate/age columns; rm prints BOTH facts: instance terminated now, data bucket parked until `<date>`.
- [ ] **Step 2: Run → FAIL. Step 3: Implement.** Poll cadence 5s; on timeout print what was checked and that the box may still be booting (`carlos boxes ls` to re-check) — the command completes the job or says exactly what is still pending, never "run an SSM session".
- [ ] **Step 4: PASS (env through carlosTestEnv — the 40-accounts incident). Gate + commit** — `"cli: carlos boxes create/ls/rm"`.

### Task 12: Console rent flow

**Files:**
- Modify: `internal/console/accountfleet.go` + `internal/console/templates/fleet_byo.html`'s sibling — create `templates/fleet_rent.html`; route `GET/POST /a/{sqid}/fleet/rent` in `server.go` beside the byo route (~line 619)

**Interfaces:**
- Consumes: Task 10's walk (same function the API door calls — one implementation, two doors), `release.ReadCatalog`.

- [ ] **Step 1: Failing handler tests** — GET renders catalog rows (provider/region/type/hourly) with the quota remaining; POST drives the same walk as the API door (assert via fake provisioner) and redirects to the fleet page; non-member GET/POST → byte-identical 404; over-quota POST re-renders with the refusal inline.
- [ ] **Step 2: Run → FAIL. Step 3: Implement.** Copy `fleet_byo.html`'s structure; the page states the §6 honesty items verbatim from the spec: no shell access; single-box apps 503 while the box is down, nothing migrates; per-box hourly price from the catalog. Vendored Lucide icons only; no new JS.
- [ ] **Step 4: PASS. Gate + commit** — `"console: rent-boxes flow"`.

### Task 13: `box_hours` accrual + margin visibility

**Files:**
- Modify: `internal/console/economicspass.go` (statement pass), `internal/economics/compute.go` (revenue), `internal/console/economicsview.go` (+ template `economics.html`)
- Test: beside each

**Interfaces:**
- Consumes: `ListRentedBoxes("")` (Task 10), `usage.MeterBoxHours` (Task 5), Task 3's `"<fleet>/<label>"` sweep names, `BoxMetrics.InstanceType` (Task 4).
- Produces: `economics.PriceRentedBoxes(rows []RentedBoxHours) float64` where `RentedBoxHours{Account string; Hours, HourlyUSD float64}` — revenue at each row's captured rate.

- [ ] **Step 1: Failing accrual test** — for a month window, a box provisioned mid-month accrues `min(now, TerminatedAt) - max(monthStart, ProvisionedAt)` in hours onto the account's statement under `box_hours` via the existing `UpsertStatement` delta path (the pass computes the month-to-date total and upserts, same idempotence as the other statement meters — re-running the pass must not double-count: the statement stores the computed MTD value for this meter, not a delta; follow however the pass reconciles `app_months`, which has the same whole-month character, and mirror it exactly).
- [ ] **Step 2: Run → FAIL. Step 3: Implement** in the statements step of `StartEconomicsPass`.
- [ ] **Step 4: Failing revenue/margin test** — dashboard model: a rented box's cost side comes from `RateCard.Boxes` keyed by its sweep name (fall back to a `BoxSpec` synthesized from the catalog row: `HourUSD: row cost` — populate via `InstanceType` match) and its revenue side is `Hours × HourlyUSD`; the account economics table shows the `box_hours` line priced at the captured rate (never `Sheet.InstanceHourUSD`); idle on a rented box attributes to its renter, never smeared (existing `AllocateBox` semantics already do this for a one-tenant box — assert, don't reimplement).
- [ ] **Step 5: Implement + PASS. Gate + commit** — `"economics: box_hours accrual, rented-box margin"`.

### Task 14: pinfra grant + runbook

**Files (in `/home/paulca/github.com/carlosframework/platform-infrastructure`):**
- Create: `flagship/compute-provision.tf` (mould: `tito/object-store.tf`)
- Modify: platform repo `infra/remote-host.md` (managed-fleet section) + `infra/modules/README.md` pointer

**Interfaces:**
- Produces: console box role grants — `ec2:RunInstances/CreateTags/DescribeInstances/TerminateInstances` conditioned on `aws:RequestTag/carlos:managed-fleet` (+ `ec2:ResourceTag` for terminate/describe), `iam:CreateRole/PutRolePolicy/CreateInstanceProfile/AddRoleToInstanceProfile/PassRole/Delete*` scoped to `role/carlos-fleet-*` + `instance-profile/carlos-fleet-*`, and the S3 create/delete pair on `<CARLOS_COMPUTE_BUCKET_PREFIX>-*` (copy the object-store bucket grant block).

- [ ] **Step 1: Author the tf** on a pinfra branch; `tofu validate` + `tofu plan` (plan only — **applies are Paul's**, same queue as pinfra #15).
- [ ] **Step 2: Runbook** — one section: env vars (Task 10's list with example values), the apply-then-set order (grant applied → env set → console restart), and the explicit statement that catalog AMI rows are pinned by an operator per region (the 2026-08-03 floating-AMI lesson), with the command to look up the current Debian arm64 AMI id.
- [ ] **Step 3: Commit both repos; open the pinfra PR.** Queue the apply for Paul in the final report.

---

## Self-review (done at write time)

- Spec coverage: §1 shape → Tasks 2/10; §2 bootstrap → 9; §3 provisioner/authority → 7/8/10/14; §4 catalog/economics → 5/6/13 (+3/4); §5 CLI/console → 11/12; §6 honesty copy → 12; §7 deps → Task 1 (materialization), 3, 4; deletion/retention → 10. Payments, non-AWS providers, x86, reservations, migration: out of scope per spec.
- Placeholders: none knowingly left; Task 1 Step 1 explicitly instructs adapting to the real fixture names rather than inventing a harness.
- Type consistency: `compute.Provisioner`/`BoxRequest` (7) used verbatim in 8/10; `RentedBox`/doors (10) used in 11/13; `buildBoxUserData` (9) in 10; `MeterBoxHours` (5) in 13; `CatalogRow` (6) in 10/13.
