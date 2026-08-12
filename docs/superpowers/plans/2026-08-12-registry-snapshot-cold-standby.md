# Registry Snapshot + Cold-Standby Runbook Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Rung 1 of the HA ladder (spec `2026-08-12-ha-posture-and-multi-upstream-routes-design.md`, Part I): the edge box snapshots its registry to the control bucket every 5 minutes when it changed, EC2 auto-recovery is armed in tofu, and a count=0 standby box + rehearsable runbook land in platform-infrastructure.

**Architecture:** A new `registrySnapshotLoop` in `internal/host/agent.go`'s loop block (the `retentionLoop`/`usageLoop` pattern): a pure pass function snapshots via a new `registry.SnapshotTo` (`VACUUM INTO` on a fresh connection — the modernc WAL-visibility recipe `Fingerprint()` already uses) and writes `control/registry-snapshot.db` + sidecar + pruned generations with the CAS-merge pattern from `usage.UpsertEdgeDay`. Infra: an additive CloudWatch recover alarm in the shared `region-host` module; a standby module instance (count=0) and runbook in platform-infrastructure.

**Tech Stack:** Go, modernc.org/sqlite (pure Go — no cgo anywhere), `release.Store` bucket interface, OpenTofu.

## Global Constraints

- Branch: `ha-snapshot` off `origin/main` in the platform repo; separate branch `edge-standby` in `/home/paulca/github.com/carlosframework/platform-infrastructure`.
- Before every commit: `go build ./... && go vet ./... && go test ./... -count=1` all clean, `GOOS=darwin go build ./...` compiles, `gofmt -l` clean on touched files. Sandbox: `GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off`; go commands may need the sandbox disabled ("read-only file system" is the tell).
- Wire-shape changes are additive; new bucket keys are new content, never a change to existing keys.
- NO merges, NO deploys, NO `tofu apply` — PRs only; applies are queued for Paul.
- Tofu files: run `tofu fmt` on touched files; `tofu validate` needs providers and is NOT expected to run offline — do not fight it.

---

### Task 1: `registry.SnapshotTo`

**Files:**
- Modify: `internal/registry/registry.go` (add one method after `Fingerprint`, ~line 1297)
- Test: `internal/registry/snapshot_test.go` (create)

**Interfaces:**
- Produces: `func (r *Registry) SnapshotTo(path string) error` — writes a consistent single-file copy of the registry DB to `path` (which must not exist).

- [ ] **Step 1: Write the failing test**

```go
package registry

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSnapshotToProducesOpenableCopy(t *testing.T) {
	dir := t.TempDir()
	reg, err := Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	if err := reg.Upsert(Route{Host: "a.example.com", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready"}); err != nil {
		t.Fatal(err)
	}

	out := filepath.Join(dir, "snap.db")
	if err := reg.SnapshotTo(out); err != nil {
		t.Fatal(err)
	}

	copyReg, err := Open(out)
	if err != nil {
		t.Fatalf("open snapshot: %v", err)
	}
	defer copyReg.Close()
	rt, err := copyReg.Get("a.example.com")
	if err != nil {
		t.Fatal(err)
	}
	if rt.Addr != "10.0.0.1:3000" {
		t.Fatalf("snapshot route addr = %q, want 10.0.0.1:3000", rt.Addr)
	}
}

func TestSnapshotToRefusesExistingTarget(t *testing.T) {
	dir := t.TempDir()
	reg, err := Open(filepath.Join(dir, "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Close()
	out := filepath.Join(dir, "snap.db")
	if err := os.WriteFile(out, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := reg.SnapshotTo(out); err == nil {
		t.Fatal("SnapshotTo over an existing file: want error, got nil")
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/registry/ -run TestSnapshotTo -count=1`
Expected: FAIL — `reg.SnapshotTo undefined`.

- [ ] **Step 3: Implement**

Add after `Fingerprint` in `internal/registry/registry.go`:

```go
// SnapshotTo writes a consistent single-file copy of the registry to path
// via VACUUM INTO on a fresh connection — same fresh-connection recipe as
// Fingerprint (modernc WAL visibility). VACUUM INTO refuses an existing
// target, which is the safety we want: callers stage into a temp dir.
func (r *Registry) SnapshotTo(path string) error {
	db, err := sql.Open("sqlite", r.path)
	if err != nil {
		return err
	}
	defer db.Close()
	_, err = db.Exec(`VACUUM INTO ?`, path)
	return err
}
```

(`database/sql` is already imported. If modernc rejects the bound parameter for VACUUM INTO — possible, some pragmas refuse placeholders — fall back to `fmt.Sprintf("VACUUM INTO %q", path)`; `fmt` is already imported and the path is process-internal, never user input. The test proves whichever form works.)

- [ ] **Step 4: Run to verify pass**

Run: `go test ./internal/registry/ -run TestSnapshotTo -count=1`
Expected: PASS (both tests).

- [ ] **Step 5: Commit**

```bash
git add internal/registry/registry.go internal/registry/snapshot_test.go
git commit -m "registry: SnapshotTo — consistent VACUUM INTO copy for the snapshot pass"
```

---

### Task 2: snapshot pass (pure function)

**Files:**
- Create: `internal/host/snapshot_loop.go`
- Test: `internal/host/snapshot_loop_test.go`

**Interfaces:**
- Consumes: `registry.SnapshotTo` (Task 1); `release.Store` (`internal/release/store.go:42` — `Get` returns `(body, etag, error)` with `os.ErrNotExist`-wrapped not-found; `Put(ctx, key, body, ifMatch)`: `ifMatch==""` is create-only, non-empty is replace-only, races are `release.ErrCASConflict`; `List(ctx, prefix)`; `Delete` idempotent).
- Produces: `func registrySnapshotPass(ctx context.Context, s release.Store, reg *registry.Registry, box string, now time.Time, lastFP *string) error` and the key constants below — Task 3 wires the loop; the pinfra runbook (Task 6) names the keys.

- [ ] **Step 1: Write the failing test**

```go
package host

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

func snapTestRegistry(t *testing.T) *registry.Registry {
	t.Helper()
	reg, err := registry.Open(filepath.Join(t.TempDir(), "registry.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { reg.Close() })
	if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	return reg
}

func TestSnapshotPassWritesCurrentSidecarAndGeneration(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)
	at := time.Date(2026, 8, 12, 3, 0, 0, 0, time.UTC)

	var lastFP string
	if err := registrySnapshotPass(ctx, s, reg, "box1", at, &lastFP); err != nil {
		t.Fatal(err)
	}

	raw, _, err := s.Get(ctx, snapshotKey)
	if err != nil {
		t.Fatalf("current snapshot missing: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("current snapshot is empty")
	}

	metaRaw, _, err := s.Get(ctx, snapshotMetaKey)
	if err != nil {
		t.Fatalf("sidecar missing: %v", err)
	}
	var meta snapshotMeta
	if err := json.Unmarshal(metaRaw, &meta); err != nil {
		t.Fatal(err)
	}
	if meta.V != 1 || meta.Box != "box1" || meta.Fingerprint == "" || meta.Bytes != len(raw) {
		t.Fatalf("sidecar = %+v (snapshot %d bytes)", meta, len(raw))
	}
	if lastFP != meta.Fingerprint {
		t.Fatalf("lastFP %q not updated to %q", lastFP, meta.Fingerprint)
	}

	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 1 || gens[0] != snapshotGenPrefix+"20260812T030000Z.db" {
		t.Fatalf("generations = %v", gens)
	}
}

func TestSnapshotPassSkipsWhenFingerprintUnchanged(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)
	at := time.Date(2026, 8, 12, 3, 0, 0, 0, time.UTC)

	var lastFP string
	if err := registrySnapshotPass(ctx, s, reg, "box1", at, &lastFP); err != nil {
		t.Fatal(err)
	}
	if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(5*time.Minute), &lastFP); err != nil {
		t.Fatal(err)
	}
	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 1 {
		t.Fatalf("unchanged registry grew generations: %v", gens)
	}

	// A registry change makes the next pass write again.
	if err := reg.Upsert(registry.Route{Host: "b.example.com", Kind: "service", Addr: "10.0.0.2:3000", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(10*time.Minute), &lastFP); err != nil {
		t.Fatal(err)
	}
	gens, err = s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != 2 {
		t.Fatalf("changed registry did not write a new generation: %v", gens)
	}
}

func TestSnapshotPassPrunesGenerationsBeyondKeep(t *testing.T) {
	s := release.NewDirStore(t.TempDir())
	ctx := context.Background()
	reg := snapTestRegistry(t)
	at := time.Date(2026, 8, 12, 0, 0, 0, 0, time.UTC)

	var lastFP string
	for i := 0; i < snapshotKeep+3; i++ {
		// Change the registry each round so no pass skips.
		if err := reg.Upsert(registry.Route{Host: "a.example.com", Kind: "service", Addr: "10.0.0.1:3000", Status: "ready", Version: string(rune('a' + i))}); err != nil {
			t.Fatal(err)
		}
		if err := registrySnapshotPass(ctx, s, reg, "box1", at.Add(time.Duration(i)*5*time.Minute), &lastFP); err != nil {
			t.Fatal(err)
		}
	}
	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		t.Fatal(err)
	}
	if len(gens) != snapshotKeep {
		t.Fatalf("kept %d generations, want %d: %v", len(gens), snapshotKeep, gens)
	}
	// The survivors must be the newest ones: the earliest kept stamp is round 3's.
	if gens[0] != snapshotGenPrefix+"20260812T001500Z.db" {
		t.Fatalf("oldest kept generation = %q, want the round-3 stamp", gens[0])
	}
}
```

- [ ] **Step 2: Run to verify failure**

Run: `go test ./internal/host/ -run TestSnapshotPass -count=1`
Expected: FAIL — `registrySnapshotPass`, `snapshotKey` etc. undefined.

- [ ] **Step 3: Implement `internal/host/snapshot_loop.go`**

```go
package host

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"time"

	"math/rand/v2"

	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/release"
)

// The cold-standby spec (2026-08-12 HA posture, Part I rung 1): the current
// snapshot at a fixed key a runbook can name, a sidecar describing it, and a
// short tail of prior generations. All under control/ beside control/serial;
// platform boxes write direct S3, so no store-door ACL is involved.
const (
	snapshotKey       = "control/registry-snapshot.db"
	snapshotMetaKey   = "control/registry-snapshot.json"
	snapshotGenPrefix = "control/registry-snapshots/"
	snapshotKeep      = 8
	snapshotStamp     = "20060102T150405Z"
)

type snapshotMeta struct {
	V           int       `json:"v"`
	Box         string    `json:"box"`
	Fingerprint string    `json:"fingerprint"`
	CreatedAt   time.Time `json:"created_at"`
	Bytes       int       `json:"bytes"`
}

// registrySnapshotPass snapshots the registry into the bucket when its
// fingerprint moved since *lastFP. One pass; the loop owns cadence. *lastFP
// is updated only after every write (including pruning) succeeded, so a
// partial failure is retried whole next tick.
func registrySnapshotPass(ctx context.Context, s release.Store, reg *registry.Registry, box string, now time.Time, lastFP *string) error {
	fp, err := reg.Fingerprint()
	if err != nil {
		return fmt.Errorf("snapshot: fingerprint: %w", err)
	}
	if fp == *lastFP {
		return nil
	}

	dir, err := os.MkdirTemp("", "carlos-registry-snapshot")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	file := filepath.Join(dir, "registry.db")
	if err := reg.SnapshotTo(file); err != nil {
		return fmt.Errorf("snapshot: vacuum: %w", err)
	}
	body, err := os.ReadFile(file)
	if err != nil {
		return err
	}

	// Generation first (create-only — a stamp collision is a real conflict),
	// then current + sidecar (replace with the CAS-retry recipe
	// usage.UpsertEdgeDay uses), then prune.
	genKey := snapshotGenPrefix + now.UTC().Format(snapshotStamp) + ".db"
	if _, err := s.Put(ctx, genKey, body, ""); err != nil && !errors.Is(err, release.ErrCASConflict) {
		return fmt.Errorf("snapshot: put %s: %w", genKey, err)
	}
	if err := putReplacing(ctx, s, snapshotKey, body); err != nil {
		return err
	}
	meta := snapshotMeta{V: 1, Box: box, Fingerprint: fp, CreatedAt: now.UTC(), Bytes: len(body)}
	metaRaw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	if err := putReplacing(ctx, s, snapshotMetaKey, metaRaw); err != nil {
		return err
	}

	gens, err := s.List(ctx, snapshotGenPrefix)
	if err != nil {
		return fmt.Errorf("snapshot: list generations: %w", err)
	}
	sort.Strings(gens) // stamps are lexically chronological
	for len(gens) > snapshotKeep {
		if err := s.Delete(ctx, gens[0]); err != nil {
			return fmt.Errorf("snapshot: prune %s: %w", gens[0], err)
		}
		gens = gens[1:]
	}

	*lastFP = fp
	return nil
}

// putReplacing writes key regardless of prior state: create-only when
// absent, etag-replace when present, re-reading on a lost race. Three
// attempts, like usage.UpsertEdgeDay.
func putReplacing(ctx context.Context, s release.Store, key string, body []byte) error {
	for attempt := 0; attempt < 3; attempt++ {
		_, etag, err := s.Get(ctx, key)
		switch {
		case errors.Is(err, os.ErrNotExist):
			etag = ""
		case err != nil:
			return fmt.Errorf("snapshot: get %s: %w", key, err)
		}
		if _, err := s.Put(ctx, key, body, etag); err == nil {
			return nil
		} else if !errors.Is(err, release.ErrCASConflict) {
			return fmt.Errorf("snapshot: put %s: %w", key, err)
		}
	}
	return fmt.Errorf("snapshot: %s: lost CAS race three times", key)
}

// registrySnapshotLoop runs the pass every 5 minutes + jitter, forever.
// Platform-box-only, like retentionLoop: a fleet box's registry is not the
// deployment's control plane. Wired in Task 3; rand is used there.
var _ = rand.N[time.Duration] // placeholder reference removed in Task 3
var _ = log.Printf            // placeholder reference removed in Task 3
```

Note: the two `var _ =` lines exist only if the compiler complains about unused imports before Task 3 lands the loop; if you implement Task 3 in the same session immediately after, omit them and the imports they justify until then. Prefer omitting: keep `log`, `math/rand/v2` out of the import block in this task and add them in Task 3.

- [ ] **Step 4: Run to verify pass**

Run: `go test ./internal/host/ -run TestSnapshotPass -count=1`
Expected: PASS (all three tests).

- [ ] **Step 5: Commit**

```bash
git add internal/host/snapshot_loop.go internal/host/snapshot_loop_test.go
git commit -m "host: registry snapshot pass — current + sidecar + pruned generations under control/"
```

---

### Task 3: wire `registrySnapshotLoop` into the agent

**Files:**
- Modify: `internal/host/snapshot_loop.go` (add the loop func)
- Modify: `internal/host/agent.go:294-308` (one `go` line in the loop block)

**Interfaces:**
- Consumes: `registrySnapshotPass` (Task 2), `openDeployStore` (`internal/host/agent.go:2020`), `shouldSkipPublisherElection` (used by `retentionLoop`, agent.go:1489), `metricsBoxLabel(os.Getenv, readMachineID())` (the box label `usageLoop` uses, `internal/host/usage_loop.go:47`).

- [ ] **Step 1: Add the loop to `snapshot_loop.go`**

```go
// registrySnapshotLoop snapshots the registry to the deployment bucket every
// 5 minutes + jitter when it changed — rung 1 of the HA ladder (cold
// standby restores this file). Platform-box job, retentionLoop's rules:
// skipped on fleet boxes, disabled with a log line when there is no bucket.
func registrySnapshotLoop(reg *registry.Registry) {
	ctx := context.Background()
	if shouldSkipPublisherElection(os.Getenv) {
		log.Printf("agent: registry snapshot loop is a platform-box job — skipped on a fleet box")
		return
	}
	store, err := openDeployStore(ctx)
	if err != nil {
		log.Printf("agent: registry snapshot loop disabled: %v", err)
		return
	}
	box := metricsBoxLabel(os.Getenv, readMachineID())
	log.Printf("agent: registry snapshot loop armed (5min + jitter, %s)", snapshotKey)
	var lastFP string
	delay := time.Minute
	for {
		time.Sleep(delay)
		delay = 5*time.Minute + rand.N(time.Minute)
		if err := registrySnapshotPass(ctx, store, reg, box, time.Now(), &lastFP); err != nil {
			log.Printf("agent: registry snapshot pass: %v", err)
		}
	}
}
```

Add `log`, `math/rand/v2` (import as used by `rand.N` — match `retentionLoop`'s import spelling in agent.go) to the file's imports.

- [ ] **Step 2: Wire into `RunAgent`**

In `internal/host/agent.go`, in the loop block at lines 294-308, directly after `go retentionLoop(reg)`:

```go
go registrySnapshotLoop(reg)
```

- [ ] **Step 3: Full gate**

Run (sandbox off if the toolchain complains):
```bash
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go build ./... && \
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go vet ./... && \
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off go test ./... -count=1 && \
GOCACHE=/tmp/claude-1001/gocache GOFLAGS=-mod=mod GOPROXY=off GOOS=darwin go build ./... && \
gofmt -l internal/host internal/registry
```
Expected: all clean; `gofmt -l` prints nothing for touched files.

- [ ] **Step 4: Commit**

```bash
git add internal/host/snapshot_loop.go internal/host/agent.go
git commit -m "host: arm registry snapshot loop (5min, platform boxes only)"
```

---

### Task 4: EC2 auto-recovery alarm in the region-host module

**Files:**
- Modify: `infra/modules/region-host/main.tf` (append one resource; the instance is `resource "aws_instance" "host"` at main.tf:154, EIP at :178)
- Modify: `infra/modules/region-host/variables.tf` if the module keeps variables there (inspect; otherwise the top of main.tf) — add `enable_auto_recovery`.

**Interfaces:**
- Produces: every `region-host` module instance (both production boxes, dev, and the Task 6 standby) gets a CloudWatch recover alarm by default; `enable_auto_recovery = false` opts out.

- [ ] **Step 1: Add the variable** (default keeps every existing caller unchanged-but-armed after Paul's next apply)

```hcl
variable "enable_auto_recovery" {
  description = "Arm an EC2 auto-recovery alarm on the host (HA ladder rung 0)."
  type        = bool
  default     = true
}
```

- [ ] **Step 2: Add the alarm resource** to `infra/modules/region-host/main.tf`:

```hcl
# HA ladder rung 0 (2026-08-12 spec): system-status failure recovers the
# instance onto healthy hardware, keeping instance id, EIP and volumes.
resource "aws_cloudwatch_metric_alarm" "host_auto_recover" {
  count               = var.enable_auto_recovery ? 1 : 0
  alarm_name          = "${var.name}-auto-recover"
  namespace           = "AWS/EC2"
  metric_name         = "StatusCheckFailed_System"
  statistic           = "Maximum"
  period              = 60
  evaluation_periods  = 2
  threshold           = 1
  comparison_operator = "GreaterThanOrEqualToThreshold"
  alarm_actions       = ["arn:aws:automate:${data.aws_region.current.name}:ec2:recover"]
  dimensions = {
    InstanceId = aws_instance.host.id
  }
}
```

If the module has no `data "aws_region" "current"`, add it:
```hcl
data "aws_region" "current" {}
```

- [ ] **Step 3: Format check**

Run: `tofu fmt infra/modules/region-host/` (or `terraform fmt` if tofu is absent; if neither binary exists, hand-verify two-space HCL alignment).
Expected: no diff output beyond the files just written.

- [ ] **Step 4: Commit**

```bash
git add infra/modules/region-host/
git commit -m "infra: EC2 auto-recovery alarm on region-host boxes (HA rung 0)"
```

Note for the PR body: pinning callers reference this module by `?ref=main`, so the alarm arms on Paul's next apply per deployment — record that as a queued operator action, not something this PR performs.

---

### Task 5: platform PR

- [ ] **Step 1: Re-run the full Task 3 Step 3 gate** (all packages, darwin cross-compile, gofmt). Expected: clean.

- [ ] **Step 2: Push and open the PR**

```bash
git push -u origin ha-snapshot
gh pr create --title "host: registry snapshot to bucket + auto-recovery alarm (HA rung 0/1)" --body "Implements the platform half of Part I of the HA posture spec (PR #154, #153).

- \`registry.SnapshotTo\` — consistent VACUUM INTO copy on a fresh connection
- 5-min snapshot pass: \`control/registry-snapshot.db\` + sidecar + 8 pruned generations, CAS-safe, platform boxes only
- EC2 auto-recovery alarm added to the region-host module (was absent fleet-wide)

Companion PR in platform-infrastructure adds the count=0 standby box + failover runbook. Queued operator action: applies per deployment arm the alarm.

🤖 Generated with [Claude Code](https://claude.com/claude-code)"
```

---

### Task 6: standby box in platform-infrastructure

**Files (repo `/home/paulca/github.com/carlosframework/platform-infrastructure`, branch `edge-standby` off its default branch):**
- Create: `tito/standby-ie.tf`

**Interfaces:**
- Consumes: the `region-host` module exactly as `tito/region-ie.tf:12-28` uses it (source `git::https://github.com/carlosframework/platform.git//infra/modules/region-host?ref=main`).
- Produces: `module.host_ie_standby` with `count = 0` — applying with count=1 is the runbook's step 1.

- [ ] **Step 1: Read `tito/region-ie.tf` in full**, then write `tito/standby-ie.tf` copying its module block exactly, with these deltas:

```hcl
# Cold-standby edge box (HA ladder rung 1, platform spec 2026-08-12).
# count stays 0 in normal operation; the failover runbook (RUNBOOK-edge-
# failover.md) flips it to 1. It reuses host-init.sh so a fresh standby
# converges from the bucket like any new box; promotion is the EIP remap.
module "host_ie_standby" {
  count                 = 0
  source                = "git::https://github.com/carlosframework/platform.git//infra/modules/region-host?ref=main"
  name                  = "carlos-tito-ie-standby"
  sg_description        = "carlos tito IE standby host"
  iam_name              = "carlos-tito-host-ie-standby"
  instance_type         = "t4g.medium"
  root_volume_size      = 40
  user_data             = file("${path.module}/host-init.sh")
  deployment_bucket_arn = module.buckets.deployment_bucket_arn
  data_bucket_arn       = module.buckets.data_bucket_arn
  ssm_parameter_arn     = "arn:aws:ssm:eu-west-1:${local.account}:parameter/carlos/*"
  route53_zone_ids      = ["ZEBE064UEO9O8"]
}
```

Copy any argument present in the live `module "host_ie"` block that this sketch omits, verbatim — the live file wins over this sketch wherever they differ (it may have gained arguments since this plan was written). The module mints its own EIP (`aws_eip.host`, region-host/main.tf:178); the standby's unused EIP while count=1 is a documented few-dollars cost in the runbook, not something to engineer away tonight.

- [ ] **Step 2: Format + commit**

```bash
tofu fmt tito/
git add tito/standby-ie.tf
git commit -m "tito: count=0 cold-standby edge box (HA rung 1)"
```

(Do NOT run `tofu plan`/`apply` — memory records live drift in this repo; targeted-apply discipline is Paul's.)

---

### Task 7: the failover runbook

**Files:**
- Create: `tito/RUNBOOK-edge-failover.md` (platform-infrastructure repo, same branch)

**Interfaces:**
- Consumes: key names from Task 2 (`control/registry-snapshot.db`, `control/registry-snapshot.json`), the standby module from Task 6.

- [ ] **Step 1: Write the runbook** with exactly these sections (prose adjusted to what Task 6 actually shipped; commands verified against the real resource/module names in this repo — read `tito/region-ie.tf`, `tito/outputs.tf`, `tito/dns.tf` first and correct any name below that drifted):

```markdown
# Edge-box failover — carlos-tito-ie (cold standby, HA rung 1)

Scope: the edge box died (hardware, AZ, unbootable). EC2 auto-recovery
(same instance, same volumes) is the first responder and needs nobody;
this runbook is for when the box itself is unrecoverable.

What you lose and don't lose
- Lost: instance state on the dead box's disk that had no Replication
  setting; up to 5 minutes of registry changes (snapshot cadence);
  in-flight requests.
- Not lost: releases/channels/pointers (bucket), the registry as of the
  last snapshot (control/registry-snapshot.db — check
  control/registry-snapshot.json for created_at/fingerprint before
  trusting it), replicated instance DBs, TLS (re-minted).

Steps
1. Provision the standby: in tito/standby-ie.tf set count = 1;
   tofu apply -target=module.host_ie_standby. Wait for SSM to see the
   instance (aws ssm describe-instance-information).
2. Restore the registry BEFORE first adoption: via SSM on the standby —
   systemctl stop carlos-edge.service (if running);
   aws s3 cp s3://<deployment-bucket>/control/registry-snapshot.db /data/registry.db;
   chown carlos:carlos /data/registry.db; then systemctl start
   carlos-edge.service. (host-init.sh + update-platform-binary.sh have
   already armed the path units; verify carlos-stage.path and
   carlos-restart.path are active.)
3. Remap the EIP: aws ec2 disassociate-address --association-id <assoc of
   the dead box's EIP>; aws ec2 associate-address --allocation-id
   <allocation-id from tofu state: module.host_ie.aws_eip.host> 
   --instance-id <standby instance id>. DNS does not change — every
   record points at the EIP.
4. Let convergence run: the standby's 2s serial poll + full pass set
   rebuilds instances from the bucket. Certs re-mint per host on first
   traffic (HTTP-01 now lands on the standby); wildcards via the DNS-01/
   DNSimple path (token at SSM /carlos/dnsimple-token).
5. Verify — never against a cached answer:
   curl -sI --resolve go.tito.io:443:<EIP> https://go.tito.io | grep -i x-carlos-version
   then a console login at console.platform.tito.io, then
   carlos instances against the console API.
6. Afterwards: the old box's row cleanup, standby promotion to primary in
   tofu (rename/moved), and a fresh count=0 standby are follow-up work in
   daylight — record what the rehearsal actually required here.

Rehearsal
Run this end-to-end on the dev deployment (Kass account 640012953448)
before trusting it; record the measured RTO here. Target from the spec:
under 60 minutes.
- Rehearsed: (date, RTO, notes) — NOT YET DONE
```

The tito wrinkle from memory that MUST be reflected when writing step 2: the box carries a second registry at `/data/titogo/registry.db` (titogo's own app DB, holds its auth) — the platform snapshot does NOT cover it; note that titogo's DB restores via its own litestream/Replication path (`tito/litestream-read.tf` is the read side) and the runbook must say so explicitly in "What you lose and don't lose".

- [ ] **Step 2: Commit + PR**

```bash
git add tito/RUNBOOK-edge-failover.md
git commit -m "tito: edge-box cold-standby failover runbook (HA rung 1)"
git push -u origin edge-standby
gh pr create --title "tito: cold-standby edge box + failover runbook (HA rung 1)" --body "Companion to platform PR (registry snapshot pass) — Part I of the HA posture spec (platform PR #154, platform #153).

- count=0 standby region-host module instance
- failover runbook: provision -> restore snapshot -> EIP remap -> converge -> verify
- rehearsal on the dev deployment is the closing condition for rung 1 (queued; needs applies)

NOT applied — no tofu run against live state (recorded drift; targeted applies are Paul's).

🤖 Generated with [Claude Code](https://claude.com/claude-code)"
```

---

## Self-review notes (already applied)

- Spec coverage: snapshot pass (Tasks 1-3), auto-recovery action item (Task 4), standby tofu + runbook incl. tenant-data honesty and titogo second-registry wrinkle (Tasks 6-7). The rehearsal itself needs live applies and is recorded as queued for Paul, not a task here.
- Flagship deployment: its box also uses the region-host module (alarm arms on apply); a flagship standby `.tf` is deliberately not written tonight — tito is the deployment #153 names, and the runbook pattern transfers. Recorded in the pinfra PR body as follow-up.
- Type consistency: `registrySnapshotPass(ctx, s, reg, box, now, &lastFP)` matches between Tasks 2 and 3; key constants named identically in Tasks 2 and 7.
