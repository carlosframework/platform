# Multi-region ingress, plan 1 of 2: writer map + cert distribution

> **For agentic workers:** REQUIRED SUB-SKILL: Use
> superpowers:subagent-driven-development (recommended) or
> superpowers:executing-plans to implement this plan task-by-task. Steps
> use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Ship spec stages 1–2 (writer map fixes + elected-issuer cert
distribution), fully dormant on today's single-box deployments.

**Architecture:** Per-box snapshot keys close #158; the releases prune
moves behind a new housekeeper lease (same election pattern as the status
publisher); cert issuance stays exactly today's autocert machinery but
only the housekeeper mints, publishing cert material and HTTP-01 tokens
through the control bucket so every edge can serve both. Plan 2
(backhaul + steering, spec Parts 3–4) starts only after this plan merges.

**Tech Stack:** Go (platform repo), existing `release.Store` bucket
interface, `golang.org/x/crypto/acme/autocert` (already vendored via
edge), existing fake-store test harness.

## Global Constraints

- Spec: `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`.
  Key shapes verbatim from it: `control/registry-snapshot/<box>.db`,
  `control/registry-snapshot/<box>.json`,
  `control/registry-snapshots/<box>/<stamp>.db`, `control/certs/**`,
  `control/housekeeper-lease/lock.json` (Task 3's RULED replacement for the
  original `control/housekeeper.json` sketch — see Task 3).
- **Wire-shape changes are additive.** Old fixed snapshot keys are NOT
  deleted by this plan; deletion happens after both deployments roll
  (recorded in the rollout notes, not code).
- **`control/serial` stays console-written.** Nothing in this plan may
  write it. The certs mirror refreshes on its own 30s list-poll.
- **One election pattern.** The housekeeper reuses the status publisher's
  election approach (CAS-lease in the bucket, renew at half-TTL); no new
  election mechanism.
- **The fleet store door ACL never includes `control/certs/**` or
  `control/edge-mesh-key`** — Task 6 pins this with a permanent test.
- Gate before every commit: `go build ./... && go vet ./... &&
  go test ./... -count=1` plus `gofmt -l` clean on touched files, with
  `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`
  (sandbox may need disabling — "read-only file system" is the tell).
- Tests that shell out to the carlos binary build env through
  `carlosTestEnv` and set `cmd.Dir` to a scratch dir (standing rule; no
  task here should need it, but fix loops sometimes reach for the CLI).
- Production channel names are pinned in
  `internal/release/laddercheck_test.go` — nothing here may alter ladder
  behaviour.

## File Structure

- `internal/host/snapshot_loop.go` — per-box key derivation (Task 1)
- `internal/host/snapshot_loop_test.go` — updated + two-box test (Task 1)
- `docs/superpowers/specs/2026-08-20-bucket-writer-audit.md` — audit
  deliverable (Task 2)
- `internal/host/housekeeper.go` + `_test.go` — the lease (Task 3)
- `internal/host/agent.go` — retention call gated by housekeeper (Task 3)
- `internal/edge/certsync.go` + `_test.go` — publishing cache wrapper +
  edge mirror (Tasks 4–5)
- `internal/edge/edge.go` — issuer gating + mirror wiring + challenge
  route (Tasks 4–5)
- `internal/edge/store_door_test.go` (or the door's existing test file) —
  ACL guard (Task 6)
- `internal/edge/certsync_e2e_test.go` — two-edge proof (Task 7)

---

### Task 1: Per-box registry snapshot keys (closes #158)

**Files:**
- Modify: `internal/host/snapshot_loop.go` (consts at lines 24–26; every
  use of them in `registrySnapshotPass`, `seedSnapshotFingerprint`,
  `readSnapshotMeta`)
- Test: `internal/host/snapshot_loop_test.go`

**Interfaces:**
- Consumes: existing `registrySnapshotPass(ctx, s, reg, box, now, lastFP)`
  — the `box` parameter already exists and becomes the key discriminator.
- Produces: `snapshotDBKey(box string) string`,
  `snapshotMetaKey(box string) string`,
  `snapshotGenPrefix(box string) string` — Task 7's e2e and the DR
  runbook update rely on these exact shapes.

- [ ] **Step 1: Write the failing tests** — replace fixed-key
  expectations and add the two-box isolation test:

```go
func TestSnapshotKeysArePerBox(t *testing.T) {
	if got, want := snapshotDBKey("annie"), "control/registry-snapshot/annie.db"; got != want {
		t.Fatalf("db key = %q, want %q", got, want)
	}
	if got, want := snapshotMetaKey("annie"), "control/registry-snapshot/annie.json"; got != want {
		t.Fatalf("meta key = %q, want %q", got, want)
	}
	if got, want := snapshotGenPrefix("annie"), "control/registry-snapshots/annie/"; got != want {
		t.Fatalf("gen prefix = %q, want %q", got, want)
	}
}

func TestTwoBoxesSnapshotWithoutColliding(t *testing.T) {
	s := newFakeStore(t) // the fake used by the existing pass tests
	regA, regB := scratchRegistry(t), scratchRegistry(t)
	var fpA, fpB string
	now := time.Date(2026, 8, 20, 12, 0, 0, 0, time.UTC)
	if err := registrySnapshotPass(context.Background(), s, regA, "annie", now, &fpA); err != nil {
		t.Fatal(err)
	}
	if err := registrySnapshotPass(context.Background(), s, regB, "betty", now, &fpB); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{
		"control/registry-snapshot/annie.db", "control/registry-snapshot/annie.json",
		"control/registry-snapshot/betty.db", "control/registry-snapshot/betty.json",
	} {
		if _, err := s.Get(context.Background(), key); err != nil {
			t.Fatalf("missing %s: %v", key, err)
		}
	}
	// betty's pass must not have disturbed annie's generations.
	gens, err := s.List(context.Background(), "control/registry-snapshots/annie/")
	if err != nil || len(gens) != 1 {
		t.Fatalf("annie generations = %v, %v; want exactly 1", gens, err)
	}
}
```

(Adopt the existing test file's fake-store and scratch-registry helpers —
they exist for the current pass tests; do not invent new ones.)

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/host/ -run 'TestSnapshotKeys|TestTwoBoxes' -count=1`
Expected: FAIL — `snapshotDBKey` undefined.

- [ ] **Step 3: Implement.** Replace the three consts with:

```go
// Per-box keys (spec 2026-08-20 Part 1, closes #158): every platform box
// snapshots ITS OWN registry under its own name; boxes never contend.
// The pre-multi-region fixed keys ("control/registry-snapshot.db" etc.)
// are still present in production buckets until both deployments roll —
// they are abandoned, not rewritten; deletion is a rollout step, not code.
func snapshotDBKey(box string) string   { return "control/registry-snapshot/" + box + ".db" }
func snapshotMetaKey(box string) string { return "control/registry-snapshot/" + box + ".json" }
func snapshotGenPrefix(box string) string {
	return "control/registry-snapshots/" + box + "/"
}
```

Thread `box` to every call site inside the pass, the generation prune
(which now lists `snapshotGenPrefix(box)`), `seedSnapshotFingerprint`
(reads own box's sidecar — takes `box string` as a new parameter), and
`readSnapshotMeta` (same). The foreign-box "OVERWRITING a snapshot
written by box …" guard becomes unreachable for differently-named boxes;
keep it — same-named boxes (a rebuilt standby reusing the dead box's
name per the runbook) still hit it, and that is exactly when it should
be loud.

- [ ] **Step 4: Run the focused tests, then the package**

Run: `go test ./internal/host/ -count=1`
Expected: PASS, including all pre-existing snapshot tests updated to the
per-box shapes.

- [ ] **Step 5: Commit**

```bash
git add internal/host/snapshot_loop.go internal/host/snapshot_loop_test.go
git commit -m "host: per-box registry snapshot keys — boxes never contend (#158)"
```

**Cross-repo deliverable (report, don't do):** the DR runbook
(`teamtito/carlos-infrastructure/RUNBOOK-edge-failover.md`) parses these
keys; its update is a separate PR listed in this plan's rollout notes.
The controller opens it after this plan's platform PR merges. Flagship
has no DR runbook (spec records the gap).

---

### Task 2: Bucket-writer audit (stage-1 deliverable)

**Files:**
- Create: `docs/superpowers/specs/2026-08-20-bucket-writer-audit.md`

**Interfaces:**
- Consumes: nothing from other tasks (pure survey; do it against the
  Task-1 tree).
- Produces: the audit table later tasks and plan 2 cite; any writer
  discovered outside the spec's table gets a ruling row here.

- [ ] **Step 1: Enumerate every bucket write.** Survey, verbatim recipe:

```bash
grep -rn "\.Put(\|\.Delete(\|putReplacing(" internal/ --include='*.go' | grep -v _test
```

For each call site record: file:line, the key/prefix written, which
process runs it (console / every box / housekeeper / edge), and the
spec ruling that covers it. Known-expected rows (verify, don't assume):
`usage/edge/<box>/days/` (already box-scoped — `internal/usage/edge.go:40`),
`usage/census/` + `usage/storage/` + statements (console's
`economicspass.go` — console-only, fine), status publisher (elected),
snapshots (Task 1), retention deletes (Task 3), records/domains/serial
(console).

- [ ] **Step 2: Write the audit doc.** One table, same columns as the
  spec's writer map, one row per call site, each with a ruling of:
  `console-only` | `per-box keys` | `housekeeper` | `elected already` |
  `NEEDS RULING`. A `NEEDS RULING` row is a finding: stop and surface it
  to the controller rather than inventing a ruling.

- [ ] **Step 3: Commit**

```bash
git add docs/superpowers/specs/2026-08-20-bucket-writer-audit.md
git commit -m "docs: bucket-writer audit — every write call site ruled for N boxes"
```

---

### Task 3: Housekeeper lease; releases prune moves behind it

**RULED (Paul, 2026-08-20, superseding the original sketch):** the
housekeeper reuses `internal/lease.Acquire` — the SAME mechanism the
status publisher elects with (audit row: lss3.Leaser lock at
`<status-prefix>/status-lease/lock.json`) — on its own path. No
store-CAS lease, no `control/housekeeper.json`, no 90s TTL: the lease
package's fixed 15-minute TTL is accepted (a dead housekeeper hands over
in <=15min; renewals run ~30 days early and the prune is idempotent, so
nothing cares). The original sketch below this ruling is VOID where it
conflicts.

**Files:**
- Create: `internal/host/housekeeper.go`
- Test: `internal/host/housekeeper_test.go`
- Modify: `internal/host/agent.go` (the tick that calls
  `retentionPass` — find it with `grep -n retentionPass internal/host/agent.go`)

**Interfaces:**
- Consumes: `retentionPass(ctx, store, pub, reg)` from
  `internal/host/retention.go:26` (unchanged signature);
  `lease.Acquire` exactly as the status publisher consumes it — read
  `internal/host/agent.go:1895` and its surrounding
  acquire/hold/release/skip structure FIRST and mirror it, including
  `shouldSkipPublisherElection`-style fleet-box short-circuiting if the
  status path has one.
- Produces: `housekeeperHeld() bool` — a cheap, non-blocking check the
  agent tick (and Task 4's edge issuance gate) can consult; backed by a
  long-lived acquire/renew loop like the publisher lease, at prefix
  `control/housekeeper-lease` in the DEPLOYMENT bucket (lock lands at
  `control/housekeeper-lease/lock.json`).

- [ ] **Step 1: Read the publisher's election end-to-end** —
  `agent.go:1895` region, `internal/lease` `Acquire`(:187)/`Held.Release`(:233)/
  `startRenewer`(:109), and how the status loop degrades when NOT held.
  Your housekeeper must degrade the same way: not-held is a normal,
  quiet state (debug-level at most), never an error loop.

- [ ] **Step 2: Failing test.** Test what is unit-testable without a
  live S3: the gating. Structure `housekeeper.go` so the
  election-transport is injected the way the status path does it (or via
  a small seam), and write tests proving: (a) when the seam reports
  held, `runHousekeeperDuties` invokes the prune callback exactly once
  per tick; (b) when not held, the callback is never invoked and no
  error is logged; (c) a fleet-shaped box (the publisher's skip
  condition) never even attempts acquisition. If the existing lease
  package has a test harness for lock behaviour (check
  `internal/lease/*_test.go`), reuse it for one acquire/contend test;
  if it only tests against real S3-compatible backends, do NOT invent a
  fake S3 — the gating tests plus the shared mechanism's own coverage
  suffice, and you note that boundary in your report.

- [ ] **Step 3: Implement** `housekeeper.go`: a `startHousekeeper`
  mirroring the publisher's acquire/renew/release lifecycle on
  `control/housekeeper-lease`, exposing `housekeeperHeld() bool`
  (atomic flag maintained by the loop), plus `runHousekeeperDuties`
  taking the duty callbacks. Gate `retentionPass` in `agent.go` behind
  it: held → prune as today; not held → skip quietly. Single-box
  deployments always hold within one acquire round — provably inert.

- [ ] **Step 4: Full package test** `go test ./internal/host/ -count=1`.

- [ ] **Step 5: Commit**

```bash
git add internal/host/housekeeper.go internal/host/housekeeper_test.go internal/host/agent.go
git commit -m "host: housekeeper via the one lease mechanism; prune single-holder"
```

---

### Task 4: Issuer-side cert publishing (housekeeper mints, bucket carries)

**Files:**
- Create: `internal/edge/certsync.go`
- Test: `internal/edge/certsync_test.go`
- Modify: `internal/edge/edge.go` (autocert manager construction at
  ~line 1765; `RunWithActivatorReady`'s HTTP-01 handler wiring ~1222)

**Interfaces:**
- Consumes: `acquireHousekeeper` (Task 3) via a
  `held func() bool` closure the host layer already knows how to
  provide (edge receives it as a field, mirroring how existing
  host-owned knobs reach edge construction — follow the pattern of the
  edge's existing config fields); the edge's bucket store handle.
- Produces: `publishingCache{inner autocert.Cache, s release.Store}`
  satisfying `autocert.Cache`; bucket key shape
  `certKey(name string) = "control/certs/" + name` — Task 5's mirror
  and Task 6's ACL test rely on it.

Key facts for the implementer (verified against the vendored autocert):
`autocert.Manager` writes EVERYTHING through its `Cache` — account key,
per-host cert+key PEM under the host name, and HTTP-01 challenge
responses under `<token-path>+http-01` (cluster support is the
documented purpose). Wrapping the cache captures certs AND tokens with
zero autocert forks.

- [ ] **Step 1: Failing tests:**

```go
func TestPublishingCacheMirrorsPutsToBucket(t *testing.T) {
	s := newFakeStore(t)
	pc := &publishingCache{inner: autocert.DirCache(t.TempDir()), s: s}
	if err := pc.Put(context.Background(), "example.com", []byte("PEM")); err != nil {
		t.Fatal(err)
	}
	got, err := s.Get(context.Background(), "control/certs/example.com")
	if err != nil || string(got) != "PEM" {
		t.Fatalf("bucket copy = %q, %v", got, err)
	}
	// Local cache also holds it (autocert's own read path keeps working).
	if b, err := pc.Get(context.Background(), "example.com"); err != nil || string(b) != "PEM" {
		t.Fatalf("local copy = %q, %v", b, err)
	}
}

func TestPublishingCacheDeleteRemovesBucketCopy(t *testing.T) {
	s := newFakeStore(t)
	pc := &publishingCache{inner: autocert.DirCache(t.TempDir()), s: s}
	_ = pc.Put(context.Background(), "tok+http-01", []byte("challenge"))
	if err := pc.Delete(context.Background(), "tok+http-01"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(context.Background(), "control/certs/tok+http-01"); err == nil {
		t.Fatal("token must be deleted from bucket after validation")
	}
}
```

- [ ] **Step 2: Verify failure**, then **Step 3: implement** —
  `publishingCache` methods delegate to `inner` first (local durability),
  then best-effort mirror to the bucket with `putReplacing`/`Delete`; a
  bucket error logs loudly (`certsync: bucket publish failed for %q`)
  and does NOT fail the autocert operation (local issuance must survive
  bucket blips; the 30s mirror poll self-heals). The account key entry
  (`acme_account+key`) is mirrored like everything else — a failed-over
  housekeeper reuses the account instead of registering a new one.

- [ ] **Step 4: Gate issuance on the housekeeper.** In `edge.go` where
  the manager's `HostPolicy` is set, wrap: when `e.housekeeperHeld()` is
  false, return a sentinel `errNotIssuer` from HostPolicy — autocert
  then refuses new orders on non-issuers, while `GetCertificate` still
  serves anything already in cache/mirror (Task 5). Single-box
  deployments always hold → behaviour identical to today. Renewals run
  only where orders can start, so only on the issuer.

- [ ] **Step 5: Package gate + commit**

```bash
go test ./internal/edge/ -count=1
git add internal/edge/certsync.go internal/edge/certsync_test.go internal/edge/edge.go
git commit -m "edge: housekeeper-gated issuance, certs+tokens published to bucket"
```

---

### Task 5: Edge mirror — serve certs and challenges everywhere

**Files:**
- Modify: `internal/edge/certsync.go` (mirror type), `internal/edge/edge.go`
  (GetCertificate layering at `wrapGetCertificate` — `wildcard.go:665` —
  and the HTTP-01 path)
- Test: `internal/edge/certsync_test.go`

**Interfaces:**
- Consumes: `certKey` shape from Task 4.
- Produces: `certMirror` with `Refresh(ctx) error` (30s loop),
  `Cert(name string) ([]byte, bool)`, `Challenge(token string) ([]byte,
  bool)` — Task 7 exercises all three.

- [ ] **Step 1: Failing tests:**

```go
func TestCertMirrorServesBucketCert(t *testing.T) {
	s := newFakeStore(t)
	_ = putReplacing(context.Background(), s, "control/certs/example.com", []byte("PEM"))
	m := newCertMirror(s)
	if err := m.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if b, ok := m.Cert("example.com"); !ok || string(b) != "PEM" {
		t.Fatalf("mirror cert = %q, %v", b, ok)
	}
}

func TestCertMirrorServesChallengeTokens(t *testing.T) {
	s := newFakeStore(t)
	_ = putReplacing(context.Background(), s, "control/certs/.well-known/acme-challenge/tok+http-01", []byte("resp"))
	m := newCertMirror(s)
	_ = m.Refresh(context.Background())
	if b, ok := m.Challenge("tok"); !ok || string(b) != "resp" {
		t.Fatalf("challenge = %q, %v", b, ok)
	}
}
```

(The exact cache key autocert uses for HTTP-01 entries must be read from
the vendored source in Step 3 — the `+http-01` suffix is stable; the
path prefix in the key mirrors the request path. Pin the REAL observed
key shape in these tests during implementation, not this plan's guess —
then update `Challenge()` to match. This is the one place the plan
defers to the vendored code on purpose; getting it wrong fails Task 7
loudly.)

- [ ] **Step 2: Verify failure. Step 3: implement** — `certMirror` holds
  a `map[string][]byte` behind a `sync.RWMutex`, rebuilt by `Refresh`
  from `s.List("control/certs/")` + gets (list-then-get; sizes are small
  and renewals rare — no delta cleverness). A refresh error keeps the
  last-good map (degrade-not-die, the edge's standing pattern). Start a
  30s refresh loop next to the edge's existing background loops.

- [ ] **Step 4: Wire serving.** `GetCertificate` layering becomes:
  wildcard → local autocert → mirror (parse PEM with
  `tls.X509KeyPair`, cache the parsed `tls.Certificate` keyed by
  mirror-map generation so parsing isn't per-handshake). HTTP-01: in the
  handler where autocert's `HTTPHandler` is consulted (`edge.go` ~1222),
  fall back to `mirror.Challenge(token)` when local autocert has no
  answer. Non-issuer edges thereby answer any edge's challenges.

- [ ] **Step 5: Package gate + commit**

```bash
go test ./internal/edge/ -count=1
git add internal/edge/certsync.go internal/edge/certsync_test.go internal/edge/edge.go internal/edge/wildcard.go
git commit -m "edge: cert mirror — every edge serves every cert and challenge"
```

---

### Task 6: Door ACL guard — keys never leave through the fleet door

**Files:**
- Test: add to the store door's existing ACL test file (find with
  `grep -rln "store/o\|door" internal/edge/*_test.go`)

**Interfaces:** consumes the door's existing test harness; produces the
permanent guard the spec promises.

- [ ] **Step 1: Write the test** (goes straight to green if the ACL is
  the allowlist the spec says it is — that's fine; it's a tripwire, and
  the review gate checks it FAILS if the allowlist is loosened):

```go
func TestDoorNeverServesCertMaterial(t *testing.T) {
	// Use the door test harness's authenticated fleet client.
	for _, key := range []string{
		"control/certs/example.com",
		"control/certs/acme_account+key",
		"control/edge-mesh-key",
		"control/housekeeper.json",
	} {
		resp := doorGet(t, key) // harness's existing helper for authed reads
		if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusNotFound {
			t.Fatalf("door served %s: %d — cert material must never transit the door", key, resp.StatusCode)
		}
	}
}
```

Also assert the `dirs`/`list` verbs refuse `prefix=control/certs/`.
Adapt helper names to the harness's actual ones; do not weaken the
assertion to "not 200".

- [ ] **Step 2: Run** `go test ./internal/edge/ -run DoorNever -count=1`
  → PASS (or a real finding — surface it, don't paper it).

- [ ] **Step 3: Commit**

```bash
git add internal/edge/
git commit -m "edge: door ACL tripwire — cert material never transits the fleet door"
```

---

### Task 7: Two-edge e2e — mint on one, serve on the other

**Files:**
- Create: `internal/edge/certsync_e2e_test.go`

**Interfaces:** consumes everything above; pattern-match the existing
in-process e2e harnesses (`tunnel_e2e_test.go`, `fleet_e2e_test.go`) for
fake-ACME and dual-edge scaffolding.

- [ ] **Step 1: Write the test:** one fake store; edge A with
  `housekeeperHeld = () => true` and a fake ACME CA (the wildcard tests
  already carry one — reuse it); edge B with `housekeeperHeld = () =>
  false` and the same store. Drive: A mints `app.example.test` (fake CA
  validates via HTTP-01 against **B's** handler — the challenge-anywhere
  proof); then a TLS handshake against **B** with SNI `app.example.test`
  succeeds using the mirrored cert after one `Refresh`. Assert B started
  zero ACME orders (fake CA order counter), and that A's
  `errNotIssuer`-gated twin refuses to mint when `held` is false.

- [ ] **Step 2: Run** `go test ./internal/edge/ -run CertSyncE2E -count=1 -v`
  → PASS, output pristine.

- [ ] **Step 3: Full gate + commit**

```bash
go build ./... && go vet ./... && go test ./... -count=1
git add internal/edge/certsync_e2e_test.go
git commit -m "edge: e2e — issuer mints, every edge serves cert and challenge"
```

---

### Task 8: Spec/rollout bookkeeping

**Files:**
- Modify: `docs/superpowers/specs/2026-08-20-multi-region-ingress-design.md`
  (mark stage 1–2 rows as implemented-dormant; the 30s-poll amendment is
  already in)
- Modify: `docs/superpowers/plans/2026-08-20-multi-region-writer-map-and-certs.md`
  (rollout notes section below filled with actuals)

- [ ] **Step 1:** Record in the plan's rollout notes: (a) old fixed
  snapshot keys still live in both buckets — delete after both
  deployments run this build (one `aws s3 rm` pair per bucket, listed
  verbatim); (b) the teamtito runbook PR (key-shape update §Step 0/3)
  is owed when THAT DEPLOYMENT rolls this build (see rollout note 2 — the earlier "same moment as deletion" phrasing was the bug); (c) #158 closes on merge — comment
  linking the audit doc; pinfra #15's blocker note gets updated.
- [ ] **Step 2:** Full gate, commit `docs: stage 1-2 rollout notes`.

---

## Rollout notes (filled by Task 8 at execution)

Synthesized from the SDD ledger (`progress.md`) across all seven
implementation tasks and their reviews. This plan ships stages 1-2
dormant; nothing below is armed by merging this branch — it is the
checklist for the rollout that follows.

1. **Delete the old fixed snapshot keys — only after BOTH deployments run
   this build.** Task 1 (`b466af4`) replaced the fixed
   `control/registry-snapshot.{db,json}` + `control/registry-snapshots/`
   keys with per-box ones; the old keys are abandoned in place, not
   migrated, and stay live in both deployment buckets until every box in
   both deployments has converged onto a release containing this branch.

   **Verify first, per deployment** (no CLI/console surface for this
   today, so it's a direct-bucket check, consistent with CLAUDE.md's
   carve-out for platform-internal infra work):

   ```bash
   aws --profile keymail s3 ls s3://carlos-flagship-271376211898/control/registry-snapshot/
   aws --profile titogo s3 ls s3://carlos-tito-platform-665106592142/control/registry-snapshot/
   ```

   Expect exactly one `<box>.db` + one `<box>.json` per box currently live
   in that deployment (a single-box deployment shows one pair). Open each
   `.json` and eyeball its `Box`/`CreatedAt` fields match the box that
   should have written it before touching anything below.

   **Deletion — do NOT use `s3 rm --recursive` on
   `control/registry-snapshots/`.** S3 prefixes are not directories:
   `--recursive` on that prefix deletes everything under it, including the
   NEW per-box generation trees at `control/registry-snapshots/<box>/<stamp>.db`
   — and the precondition above ("both deployments run this build")
   guarantees those trees hold live, real DR history at exactly the moment
   this step runs. A recursive delete here destroys precisely what the
   per-box scheme exists to protect. Instead, list only the DIRECT
   children of the prefix (the old flat `<stamp>.db` objects have no
   further `/` in their key; the new per-box trees do) with a delimited
   list, review that the output is old flat keys only — `CommonPrefixes`
   in the same listing are the per-box trees, and must not appear in what
   gets deleted — then delete exactly those keys plus the two fixed
   top-level keys:

   ```bash
   # flagship (carlos-flagship-271376211898)
   BUCKET=carlos-flagship-271376211898
   # Review: Contents = old flat <stamp>.db keys to delete. CommonPrefixes
   # (query separately) = per-box trees to LEAVE ALONE.
   aws --profile keymail s3api list-objects-v2 --bucket "$BUCKET" \
     --prefix control/registry-snapshots/ --delimiter / \
     --query 'Contents[].Key' --output text
   aws --profile keymail s3api list-objects-v2 --bucket "$BUCKET" \
     --prefix control/registry-snapshots/ --delimiter / \
     --query 'CommonPrefixes[].Prefix' --output text
   # Delete only the direct-child keys the first query listed:
   aws --profile keymail s3api list-objects-v2 --bucket "$BUCKET" \
     --prefix control/registry-snapshots/ --delimiter / \
     --query 'Contents[].Key' --output text | tr '\t' '\n' | \
     while read -r key; do
       # "None" is what the AWS CLI's --output text prints for an empty
       # Contents[].Key result (not an empty string) — without this guard
       # an already-empty prefix runs `aws s3 rm s3://$BUCKET/None`.
       [ -n "$key" ] && [ "$key" != "None" ] && aws --profile keymail s3 rm "s3://$BUCKET/$key"
     done
   aws --profile keymail s3 rm "s3://$BUCKET/control/registry-snapshot.db"
   aws --profile keymail s3 rm "s3://$BUCKET/control/registry-snapshot.json"

   # tito (carlos-tito-platform-665106592142)
   BUCKET=carlos-tito-platform-665106592142
   aws --profile titogo s3api list-objects-v2 --bucket "$BUCKET" \
     --prefix control/registry-snapshots/ --delimiter / \
     --query 'Contents[].Key' --output text
   aws --profile titogo s3api list-objects-v2 --bucket "$BUCKET" \
     --prefix control/registry-snapshots/ --delimiter / \
     --query 'CommonPrefixes[].Prefix' --output text
   aws --profile titogo s3api list-objects-v2 --bucket "$BUCKET" \
     --prefix control/registry-snapshots/ --delimiter / \
     --query 'Contents[].Key' --output text | tr '\t' '\n' | \
     while read -r key; do
       # Same "None" guard as the flagship loop above — the AWS CLI prints
       # the literal string "None" for an empty Contents[].Key, not "".
       [ -n "$key" ] && [ "$key" != "None" ] && aws --profile titogo s3 rm "s3://$BUCKET/$key"
     done
   aws --profile titogo s3 rm "s3://$BUCKET/control/registry-snapshot.db"
   aws --profile titogo s3 rm "s3://$BUCKET/control/registry-snapshot.json"
   ```

2. **teamtito runbook flips to the new key shapes when TITO rolls this
   build — not when both deployments have** (spec :91-93 is the ruling;
   this note previously said "same window as the deletion", which
   contradicted it and is corrected here). New keys and the runbook update
   land in the same PR per the spec: the moment tito's deployment runs a
   binary containing Task 1, its boxes stop writing the old fixed keys —
   an operator following a runbook that still names the old keys during a
   restore in that window would restore a stale (frozen, no-longer-updated)
   snapshot instead of the live per-box one. The runbook must therefore
   name the new keys as of tito's own rollout, independent of flagship's.
   Only the old-key DELETION (note 1 above) waits for BOTH deployments —
   deleting is destructive and irreversible, flipping a runbook's key names
   is not. Two content requirements beyond the key rename, both from the
   ledger:
   - **Step 0 ordering rule**: restore-before-agent-start /
     machine-id-reuse — a rebuilt standby must be restored from the dead
     box's snapshot BEFORE the agent starts and mints a fresh machine id,
     or it seeds its own empty registry under a new box label instead of
     inheriting the dead box's key.
   - **The agent-log "OVERWRITING a snapshot written by box …" line is NO
     LONGER a clobber signal** for a runbook reader once keys are per-box:
     it now only fires for a same-named box reusing a dead box's label
     (the intended restore path), not for two different boxes colliding —
     that collision is structurally impossible post-Task-1. The runbook
     should say so explicitly so an operator doesn't panic at a line that
     is now expected, not alarming.
   - Flagship has no DR runbook today — this gap is recorded in the spec,
     not hidden; the teamtito PR only touches tito's runbook.

3. **Never deploy Task 4's issuer gate without Task 5's mirror.** The
   HostPolicy gate (`errNotIssuer` on non-issuers) and the cert/challenge
   mirror are two halves of one mechanism — a box running only the gate
   with no mirror to serve from has a no-TLS window for exactly as long as
   it isn't the issuer. Roll both in the same build, same deploy. (Task 4
   T8 rollout rule, promoted from review.)

4. **Drop `CARLOS_DEPLOYMENT_BUCKET` on grandfathered fleet boxes (the
   Pi) before this rolls.** `internal/edge/certsync.go`'s `armCertIssuance`
   comment: a fleet box (`CARLOS_FLEET` set) that still carries a
   deployment-bucket env from before the fleet-placement cutover reads
   `control/certs/**` directly over its own IAM and is gated + mirrored
   like any other non-issuer edge — "a transition state, resolved by the
   rollout dropping that env." Until that env is dropped, the Pi is a real
   (if inert) reader of cert material outside the intended fleet-door
   boundary. Task 4 fix-round-1 residual.

5. **Don't let a pubkey-less bucket-backed box become housekeeper.** The
   host-level housekeeper election (`internal/host/housekeeper.go`) has no
   visibility into `CARLOS_RELEASE_PUBKEY` — a box with a deployment bucket
   but no release pubkey CAN win the housekeeper lease at the host layer,
   while its edge layer (`enableStaticFromEnv`) leaves `staticStore` nil for
   want of a pubkey, which makes `armCertIssuance` treat it as "no
   deployment store": it issues and serves its OWN certs unconditionally,
   outside the gate entirely, orphaned from the shared mechanism — a second
   uncoordinated ACME order stream running alongside whichever box the
   deployment actually intends as issuer, defeating the one-elected-issuer
   invariant. No code fix landed this round (Task 4 fix-round-1 residual,
   tagged T8); the rollout mitigation is operational: audit every box's env
   before arming a second housekeeper-eligible box, and exclude (or hand a
   pubkey to) any bucket-backed box that lacks one. Related: a standalone
   `carlos edge` (run outside the agent — `IssuerGate` is nil, which
   `issuerGate()` reads as "ungated") on a bucket-backed box is ALSO
   ungated and ALSO publishes to `control/certs/**` unconditionally, the
   same orphaned-second-issuer failure mode by a different door — don't run
   a bare `carlos edge` against a deployment bucket on a multi-edge
   deployment; ruling tracked in issue #244.

6. **Check `carlos-agent`'s systemd `TimeoutStopSec` covers the shutdown
   chain (pinfra).** Housekeeper stand-down now runs AFTER `svc.Shutdown`
   in `agent.go`'s post-drain block (`stopHousekeeper()` called after the
   60s-bounded `svc.Shutdown`), so a full stop can take up to ~80s
   (60s child-shutdown budget + the housekeeper's own stand-down/lease
   handling). If the unit's `TimeoutStopSec` is shorter, systemd SIGKILLs
   mid-stand-down, stranding the housekeeper lease for up to its 15-minute
   TTL instead of releasing it cleanly. Verify the pinfra unit file before
   rolling to a second box. (Task 3 review, ledgered.)

7. **Retention coverage narrows to the housekeeper's app set the moment a
   second box arms.** `retentionPass` protects whatever apps are pinned in
   the CALLING box's own registry (`internal/host/retention.go`) — today,
   with one box, that registry is the deployment's whole app set. The
   instant a second box exists and the housekeeper lease can move to it,
   prune coverage narrows to whichever box currently holds the lease and
   its own registry's view, not the deployment-wide union. Protection
   never gets WEAKER (idempotent, keep-newest-N, fails toward keeping
   data) but coverage can miss apps the current holder's registry doesn't
   know about. Future fix, ordering matters: **union the pins across every
   box's registry BEFORE enumerating the bucket for deletion candidates**,
   not after — this is a real fix owed before arming a second box's
   housekeeper eligibility in production, not merely a documentation note.
   (Task 3 review, "concern-1" restated for rollout.)

8. **#241 (restore-verify per-box keys) must land before a second platform
   box arms `carlos-hibernate-verify.timer`.** The bucket-writer audit
   found `control/restore-verify.json` is a single fixed key whose
   `Merge` step deterministically drops any host not in the CALLING box's
   own fleet view on every publish — not a race, a guaranteed clobber the
   moment two boxes with different hibernating-instance sets both publish.
   Ruled per-box keys (`control/restore-verify/<box>.json`, snapshots'
   shape); implementation deferred to #241, gate: land it before stage 5
   (arming a second box). Note the timer being INSTALLED on every box
   (`internal/host/units/carlos-hibernate-verify.timer`) is not the same as
   it being ARMED/enabled — it's not in the bootstrap `enabledUnits` set
   today, which is the margin that makes "land #241 before a second box
   arms it" an operational gate rather than an already-blown deadline.

9. **tls-alpn-01 is not end-to-end proven — residual, not a blocker.**
   Task 7's two-edge e2e (`f7e67fe`) proves challenge-anywhere over
   http-01 only; tls-alpn-01 is autocert's PREFERRED challenge type, so
   the headline "challenge-anywhere e2e-proven" claim is true only of the
   second-choice path in production. Real unit coverage exists — four
   named tests in `internal/edge/certsync_test.go`:
   `TestMirrorAnswersAnotherEdgesALPNValidation`,
   `TestMirrorALPNReadThroughOnlyForServedHosts`,
   `TestMirrorNeverServesATokenCertToAnOrdinaryHello`,
   `TestALPNTokenCertIsReadLiveNotFromTheSnapshot` — but not an e2e path.
   Carried forward rather than looped on; worth an e2e pass before or
   during stage 5 (arming flagship AU).

10. **Issuer observability gap: which box holds the housekeeper lease has
    no readout beyond one agent log line.** `internal/host/housekeeper.go`
    logs `"agent: housekeeper: lease acquired — this box runs the
    deployment's global duties"` on acquisition and nothing else durable —
    no status-heartbeat field, no CLI/console surface. An operator asking
    "which box is minting certs right now" today has to grep agent logs on
    a specific box, which is exactly the box-local-only gap CLAUDE.md's
    operate-via-API-and-CLI rule calls out. Task 4's review flagged three
    issue-worthy items together, all tagged (T8), none filed as numbered
    issues yet — the controller should decide whether to file them before
    or alongside the stage-2 rollout:
    - which-box-is-issuer observability (a `held` bool on the status
      heartbeat) — the one described above;
    - `domains` package's `hostCertExpiry` reads blank on non-issuer boxes
      (it reads the local `DirCache` directly — `internal/domains/reconcile.go:446,452,724`
      — which is empty on a box that never issues locally; it needs to
      consult the mirror too);
    - spent ACME-challenge token litter has no TTL sweep on the mirror
      side — tokens are deleted from the bucket after validation by the
      issuer, but a crashed order's token has no independent expiry check
      from the mirror's perspective.

**Issue comments** (drafted here; the controller posts them — see the
task-8 report for the exact text of each).
