# Instance sizes (#329) Implementation Plan (plan 3 of 3)

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make the four named sizes (`small`, `standard`, `large`, `xlarge`) real on the box: every validator takes them, every start path runs at the instance's effective size, growth reaches a running instance live, memory shrinks wait for a cold start, and the operator sees the size in force and how much of each box is committed.

**Architecture:** `internal/cgroup`'s size table (names from plan 1) becomes the source of every number. The activator's tier seam (`ExecBackend.tier`, `GenTier`) reads the registry `size` column (plan 1) before the build's tier, so run, sidecar, seed, cmd, parent, generation and the claim snapshot all carry the effective size with no per-path change. Root gains `POST /size` and `GET /size` (slice, then serving generation unit, then read-back), as legacy verbs: under host claims they answer 503 and a new size waits for the next start (spec §5.4 rev 8). The activator owns live changes under the same per-entry operation set as swaps, sets the captured `Gen.Tier` from root's read-back, and blocks swaps while a change is in flight or unsettled. Boxes publish `mem_total_mib` in their edges file and a committed figure in their status snapshot; the console's policy door refuses a size above a quarter of the smallest box and reports the committed figure.

**Tech Stack:** Go, systemd (`set-property --runtime`, `show`), cgroup v2, SQLite registry, S3-compatible store.

**Spec:** `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md` (rev 9, approved; §0 rulings 9 to 11 and §3a apply; ruling 9 leaves sizes under claims unchanged: a new size waits for the next start). Brief: `docs/superpowers/plans/2026-10-21-instance-policy-PLAN-BRIEF.md`. Read §5 and the §9 dispositions R1-1, R1-2, R1-3, R2-1, R3-1 before simplifying anything.

## Global Constraints

- Go; module `github.com/carlosframework/platform`. Leave `GOCACHE` at its default. Scratch under `$TMPDIR`. Socket tests: `TMPDIR=/tmp/g`.
- Local tests are targeted: only touched packages, with `-run`. Never `make test`, never the whole console or host suite locally; CI runs the full gate (`.amadan/test-gate.sh`).
- Parallel tests: new tests in `internal/host`, `internal/activator`, `internal/console` call `t.Parallel()` unless they set env, cwd, umask, log output or package vars, reach `edge.SecureUnixListen`, or listen on TCP (activator). No test depends on another having run. A new console or root test slower than a few seconds refreshes `.amadan/test-weights.tsv` with `.amadan/test-weights.sh`.
- Cross-compile: CI builds darwin and windows. Linux-only syscalls in `internal/host` or `internal/instancectl` need `//go:build linux` and a `!linux` stub.
- Root code changes end with a census task (Task 13) in the #369 approval flow (AGENTS.md "The census: an approval, not a decision"): `make census-card`, a CLAIMS file, `make census-propose NAME=<branch> CLAIMS=<file>`, the card shown to Paul. The chain manifest loads the overlay after `ci-speed-activator`, `securelisten-337`, plan 1's and plan 2's.
- Request budget (spec §3a, ruling 11): sizes add no store request in steady state. `mem_total_mib` rides the edges file's gated write (on change only); the activator's live-size loop reads the local registry, never the store; the console reads boxes and edges files only on a size change. Task 8 pins the box side with a counting-store test that fails on any increase.
- Production-wired witnesses: claim and root behaviour is tested through the real control service, units and wiring, not fixtures or sleeps.
- Privileged tests: `//go:build linux && rootrunner`, run with `~/.cache/tmp/claude-1001/own/after236/root-runner.py --worktree DIR --pkg ./internal/x --run REGEX` with the sandbox off; read `root-runner-contract.md` beside the script.
- User-facing strings go through Task 14 (copy review) before merge. Plain English, no em dashes. Internal error fragments and JSON keys are not copy.
- No tenant names in code, tests or comments: `shop-a.example.com`, `10.0.5.20`.
- Commits per task, ending with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Nothing is on by default: with an empty `size` column, every unit, slice and probe line, and every swap's raise and restore, is byte-identical to main (Task 12). The swap max rule applies only with an operator size (Task 4, spec §5.4 rev 8).
- Under host claims there is no live size change (spec §5.4 rev 8): the legacy control verbs answer 503 there, and a new size, growth included, takes effect at the host's next start (Tasks 5, 6).
- No below-tier warning anywhere (spec §5.2 rev 8 drops it): the console cannot see a build's `children` bit, and no task here implements one.
- The size table, verbatim from spec §5.1 (`MemoryHigh` is always `HighOf(max) = max / 10 * 9`):

  | size | MemoryMax (bytes) | MemoryHigh | CPUQuota | CPUWeight | IOWeight |
  |---|---|---|---|---|---|
  | small | 268435456 | 241591905 | 50% | 50 | 50 |
  | standard | 536870912 | 483183819 | 100% | 100 | 100 |
  | large | 1073741824 | 966367638 | 200% | 100 | 100 |
  | xlarge | 2147483648 | 1932735276 | 400% | 200 | 200 |

## Consumed from plan 1 (pinned in the brief)

- `cgroup.Size{Name; Limit; Shares}`, `cgroup.Sizes` (order small, standard, large, xlarge), `cgroup.SizeByName(name) (Size, bool)`, `cgroup.SizeOf(l Limit) (Size, bool)`.
- `registry.Route.Size string` (`routes.size`, `''` = the build's tier) and `(*Registry).SetPolicy(host, egressAllow, size string, expiresAt int64) error`.
- The policy door `PUT /api/cli/apps/{account}/{app}/policy` (`handleAPIPolicyPut`, `internal/console/apipolicy.go`) and its reply `{policy, etag, not_checked, stale_overrides}`, to which Task 9 adds `committed`; the CLI's `apps set --size` and `instances set --size` (`apps_policy.go`, `appsSetRun`, `instancesSetRun`).
- `provision.ReconcileConfig.PolicyChanged func(host string)`: called after each converge of a row's policy columns (Task 7 sets it to `NoteSize`).

Not in this plan: `carlos apps show` (plan 1). There is no below-tier CLI warning: spec §5.2 rev 8 drops it, so no plan implements one.

## Sitting after plan 2 in `internal/instancectl`

This plan is built after plan 2. Plan 2 adds an `IPAddressAllow=` write to every start path (`handleStart` for run and sidecar, `handleSeed`, `startGen`, `handleCmd`, `ClaimUnits.start`), immediately after the tier step and before `systemctl start`, and a `POST /egress` route. This plan sits after that egress step: it neither moves it nor edits those bodies around it. It changes, in those files, only:
- `server.go` `parseRequest` (the `v.tier` switch, ~381-392) and `Handler` (two new routes beside plan 2's `/egress`, ~323-331);
- `server.go` `sliceTier` (~443-454), refactored with identical output;
- `gen.go` `startGen` (one line before `writeGenDropIn`, ~145) and `removeGenFiles` (~83-101);
- `claimunit.go` `claimTier` (~67-73).
Plan 2's egress write sits after the tier block in `startGen` (~161-166) and `handleStart` (~503-516); this plan's one line in `startGen` sits before `writeGenDropIn` (~145), above both. `handleStart`, `handleSeed` and `handleCmd` bodies are untouched here, and the populated-slice skips (`gen.go:161`, `server.go:511`, `cmd.go:84`) stay exactly as they are (R1-1).

## Review Focus

1. A generation number reused after a cold start must not inherit a previous generation unit's `set-property --runtime` memory (systemd keeps it in `/run/systemd/system.control/<unit>.d/` until reboot, and it outranks the generation drop-in). Test in Task 5.
2. A `size` column holding a name this binary does not know (a newer console, a hand edit) starts the instance at the build's tier and logs once; it never refuses a spawn. Test in Task 3.
3. A live change for a host that is asleep, waking, a worker, or flat sends nothing and leaves the change for the next start (shown as pending). Test in Task 6.
4. Setting a size back to the one in force while a memory shrink is pending sends only the CPU and IO write needed and clears the pending mark. Test in Task 6.
5. A `/size` naming a generation that is not active is refused before any write, so no control drop-in is left for a unit that is not running. Test in Task 5.

---

### Task 1: The size table drives every cgroup number

**Files:**
- Modify: `internal/cgroup/cgroup.go:84-123` (`TierDefault`, `TierChildren`, `SharesOf`)
- Modify: `internal/cgroup/gen.go:61-77` (`ValidParentLimit`)
- Modify: `internal/cgroup/strict_linux.go:216` (`prepareStrict`), `internal/cgroup/strict_gen_linux.go:162` (`PrepareGen`)
- Test: `internal/cgroup/cgroup_test.go` (beside `TestTiers`, ~389), `internal/cgroup/gen_test.go`, `internal/cgroup/strict_linux_test.go:96`, `internal/cgroup/strict_gen_linux_test.go`

**Interfaces:**
- Consumes: plan 1's `Size`, `Sizes`, `SizeByName`, `SizeOf`.
- Produces: `TierDefault == mustSize("standard").Limit`, `TierChildren == mustSize("large").Limit` (names kept for existing callers); `SharesOf(l Limit) Shares` = `SizeOf(l).Shares`, else standard's shares; `ValidParentLimit(l Limit) bool` = one size or the sum of any two; `func MaxLimit(a, b Limit) Limit` (the larger `MemoryMax`).

- [ ] **Step 1: Write the failing tests**

```go
func TestSizeTableIsTheSpecsBytes(t *testing.T) {
	want := map[string]struct{ max, high int64; sh Shares }{
		"small":    {268435456, 241591905, Shares{CPUWeight: 50, CPUQuotaPercent: 50, IOWeight: 50}},
		"standard": {536870912, 483183819, Shares{CPUWeight: 100, CPUQuotaPercent: 100, IOWeight: 100}},
		"large":    {1073741824, 966367638, Shares{CPUWeight: 100, CPUQuotaPercent: 200, IOWeight: 100}},
		"xlarge":   {2147483648, 1932735276, Shares{CPUWeight: 200, CPUQuotaPercent: 400, IOWeight: 200}},
	}
	// names in order small, standard, large, xlarge; each row's MemoryMax,
	// HighOf(MemoryMax), Shares and SharesOf(row.Limit) equal want[name];
	// SizeOf(row.Limit) returns the row.
}
func TestTiersAreTheirSizesByteForByte(t *testing.T) // TierDefault == standard.Limit, TierChildren == large.Limit, SharesOf(TierChildren) == {100,200,100}, SharesOf(TierDefault) == {100,100,100}
func TestSharesOfANonSizeIsStandards(t *testing.T)   // SharesOf(Limit{MemoryMax: 7}) == standard's shares
func TestValidParentLimitIsOneSizeOrTwo(t *testing.T)
// accepts every row and every pairwise sum: 256, 512, 768, 1024, 1280, 1536, 2048, 2304, 2560, 3072, 4096 MiB
// refuses 0, 7, 384 MiB, 3584 MiB, 6144 MiB
func TestMaxLimit(t *testing.T) // MaxLimit(TierDefault, TierChildren) == TierChildren both ways round
```

The two strict validators (spec §5.3 rev 8: `prepareStrict`, `strict_linux.go:216`, behind `PrepareStrict` and `PrepareStrictParent`; `PrepareGen`, `strict_gen_linux.go:162`) take exactly one size, never a sum:

```go
// strict_linux_test.go, beside TestStrictRejectsUnavailableManagerHostAndTier (which stays as it is)
func TestPrepareStrictTakesEverySize(t *testing.T)
// m := &Manager{root: "/sys/fs/cgroup"}; for each of Sizes: PrepareStrict("x.example", size.Limit)
// is not ErrStrictRefused (it reaches the state checks); Limit{MemoryMax: 7} and the 768 MiB sum
// (805306368) are ErrStrictRefused, through PrepareStrict and PrepareStrictParent alike.
// strict_gen_linux_test.go, beside TestPrepareGenWritesTheFullTier
func TestPrepareGenWritesEverySize(t *testing.T)
// the TestPrepareGenWritesTheFullTier fixture over the four sizes: the child's files equal
// tierExpected(size.Limit, "1"); PrepareGen(n, Limit{MemoryMax: 805306368}) is ErrStrictRefused.
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/cgroup/ -run 'TestSizeTable|TestTiersAre|TestSharesOf|TestValidParentLimit|TestMaxLimit|TestStrictRejects|TestPrepareStrictTakesEverySize|TestPrepareGen'`
Expected: FAIL (small and xlarge refused by `ValidParentLimit`, strict validators; `MaxLimit` undefined).

- [ ] **Step 3: Implement**

Plan 1's `Sizes` rows are literals (its Task 2, pinned by `TestSizesTableIsLiteral`); keep them so, and check them against the Global Constraints table. Only then derive the other way: `TierDefault`/`TierChildren` from the table (an unexported `mustSize(name) Size` that panics at init on a missing row). Go orders package initialization by dependency, so `Sizes` is initialized first; a `Sizes` row written as `TierDefault` or `SharesOf(...)` would make this an initialization cycle and the package would not compile (Astra plan R1-10). `SharesOf` looks up `SizeOf(l)`. `ValidParentLimit` loops over `Sizes` twice. Strict: replace `limit != TierDefault && limit != TierChildren` with `_, ok := SizeOf(limit); !ok` in both places. `applyLimit` and `HighOf` are unchanged.

- [ ] **Step 4: Run them to see them pass, plus the package's existing tier tests**

Run: `go vet ./internal/cgroup/ && go test ./internal/cgroup/ -run 'Size|Tier|Shares|ValidParent|MaxLimit|Strict|PrepareGen|StartChild'` (`go vet` fails on an initialization cycle; `TestSizesTableIsLiteral` from plan 1 runs under `Size`)
Expected: PASS.

- [ ] **Step 5: Commit** (`cgroup: the size table drives tiers, shares and every limit validator`)

### Task 2: Root's validators take the table

**Files:**
- Modify: `internal/instancectl/server.go:381-392` (`parseRequest`'s `v.tier` switch)
- Modify: `internal/instancectl/claimunit.go:67-73` (`claimTier`)
- Modify: `internal/host/claimlaunch_root.go:163-165` (`claimLaunchTier`)
- Modify: `internal/host/claimroleassembly.go:119-133` (`claimIsolatedPaths`)
- Test: `internal/instancectl/server_test.go` (beside `TestStartSetsTheTierThenStartsThenReadsTheInvocation`, ~152), `internal/instancectl/server_gen_test.go`, `internal/instancectl/claimunit_test.go`, `internal/host/claimlaunch_root_test.go`, `internal/host/claimlaunch_transport_test.go:205-220`

**Interfaces:**
- Consumes: `cgroup.SizeOf`, `cgroup.ValidParentLimit` (Task 1).
- Produces: each validator accepts exactly the four sizes' `MemoryMax`; `/parent` accepts one size or the sum of two (already via `ValidParentLimit`).

- [ ] **Step 1: Write the failing tests**

```go
func TestStartTakesEverySize(t *testing.T) {
	// table over the four sizes: POST /start?host=bill-2.example.com&role=run&memory_max=<max>
	// first systemctl line is exactly:
	// small:  "set-property --runtime carlos-instances-bill\\x2d2.example.com.slice MemoryMax=268435456 MemoryHigh=241591905 MemorySwapMax=268435456 CPUWeight=50 CPUQuota=50% IOWeight=50"
	// xlarge: "... MemoryMax=2147483648 MemoryHigh=1932735276 MemorySwapMax=2147483648 CPUWeight=200 CPUQuota=400% IOWeight=200"
	// standard and large: the lines TestStartSetsTheTier... and TestStartReportsSystemctlFailureAs502 already pin
}
```
Add to `TestStartRefusesBadInputsWithoutCallingSystemctl`: `memory_max=805306368` (768 MiB, a sum, not a size) is 400. Add a `/parent?memory_max=805306368` case that is 204, and `/parent?memory_max=402653184` (384 MiB) that is 400. In `claimunit_test.go`: `claimTier` accepts the four and refuses 805306368. In `claimlaunch_root_test.go`: `claimLaunchTier` likewise. In `claimlaunch_transport_test.go`'s `claimIsolatedPaths` table: small and xlarge succeed with `MemoryMax` carried through; `"not a tier"` (7) and a new `"a sum"` (805306368) refuse with `hostbox.ErrRoleLaunchShape`.

- [ ] **Step 2: Run them to see them fail**

Run: `TMPDIR=/tmp/g go test ./internal/instancectl/ -run 'TestStartTakesEverySize|TestStartRefusesBadInputs|Parent|ClaimTier'` and `go test ./internal/host/ -run 'ClaimLaunchTier|ClaimIsolatedPaths'`
Expected: FAIL on small and xlarge.

- [ ] **Step 3: Implement**

Each validator becomes `_, ok := cgroup.SizeOf(cgroup.Limit{MemoryMax: n})`. `parseRequest` keeps its error text `memory_max %d is not a platform tier`.

- [ ] **Step 4: Run them to see them pass** (same commands). Expected: PASS.

- [ ] **Step 5: Commit** (`instancectl, host: every tier validator takes the size table`)

### Task 3: The effective size is the box's tier source

**Files:**
- Modify: `internal/activator/backend_exec.go:417-423` (`tier`), `internal/activator/genbackend.go:279-286` (`GenTier`)
- Create: `internal/activator/size.go` (`SizedLimit`, `EffectiveSize`)
- Modify: `internal/host/claimunit_inputs.go:74` (the bound unit's `Limit: cgroup.TierDefault`)
- Test: `internal/activator/backend_exec_test.go` (beside `TestExecBackendTierSeam`, ~29), `internal/activator/genbackend_test.go` (~245), `internal/activator/claim_snapshot_test.go` (or the file holding the snapshot's tests), `internal/host/claimunit_inputs_test.go` (create if absent)

**Interfaces:**
- Consumes: `registry.Route.Size` (plan 1), `cgroup.SizeByName`.
- Produces:
  - `func SizedLimit(rt registry.Route, fallback cgroup.Limit) cgroup.Limit`: `SizeByName(rt.Size).Limit` when `rt.Size` names a row, else `fallback`. An unknown non-empty name logs once per host and value (`activator: %s: size %q is not one this box knows; using the build's tier`) and returns `fallback`.
  - `func (b *ExecBackend) EffectiveSize(rt registry.Route, build string) cgroup.Size`: `SizeOf(b.GenTier(rt, build))`, standard if no row matches.
  - `tier(rt)` = `SizedLimit(rt, <Tier seam or TierDefault>)`; `GenTier(rt, build)` = `SizedLimit(rt, <TierOf seam, else tier>)`. `SplitBackend.GenTier` delegates unchanged.

Every caller of `b.tier(rt)` and `GenTier` (run, sidecar, seed, cmd, parent via captured `Gen.Tier`, generation, `claim_snapshot.go:229`) now carries the effective size with no change of its own. `memtier.go` stays the build's tier.

- [ ] **Step 1: Write the failing tests**

```go
func TestTierSeamPrefersTheSizeColumn(t *testing.T) {
	t.Parallel()
	b := &ExecBackend{Tier: func(registry.Route) cgroup.Limit { return cgroup.TierChildren }}
	// rt.Size "" -> TierChildren; "small" -> 256 MiB; "xlarge" -> 2 GiB;
	// "xxlarge" -> TierChildren (and a log line)
}
func TestGenTierPrefersTheSizeColumnOverTheBuild(t *testing.T) // TierOf returns TierDefault for v2; rt.Size "large" -> TierChildren; "" -> TierDefault
func TestClaimSnapshotCarriesTheEffectiveSize(t *testing.T)    // out.Limit for rt.Size "small" is 256 MiB, for "" is the Tier seam's
func TestClaimBoundSnapshotCarriesTheSizeColumn(t *testing.T)  // claimBoundSnapshot: rt.Size "xlarge" -> 2 GiB; "" -> TierDefault (unchanged)
```

- [ ] **Step 2: Run them to see them fail**

Run: `go test ./internal/activator/ -run 'TierSeamPrefers|GenTierPrefers|ClaimSnapshotCarries'` and `go test ./internal/host/ -run ClaimBoundSnapshotCarries`
Expected: FAIL.

- [ ] **Step 3: Implement** `SizedLimit`, `EffectiveSize`, and the two seam changes; in `claimBoundSnapshot` replace `cgroup.TierDefault` with `activator.SizedLimit(rt, cgroup.TierDefault)`. The bound path's fallback stays `TierDefault`, not the build's tier: that keeps it byte-identical with no policy.

- [ ] **Step 4: Run them to see them pass**, plus `go test ./internal/activator/ -run 'Tier'` and `go test ./internal/host/ -run 'MemTier|ClaimBound'`. Expected: PASS.

- [ ] **Step 5: Commit** (`activator: the size column is the tier source for every spawn and the claim snapshot`)

### Task 4: With an operator size (now or at the incumbent's start), a swap's successor starts at the larger size

**Files:**
- Modify: `internal/activator/swap.go:493-506` (the captured tiers: `succTier` at 501, `m.gen.Tier` at 506)
- Test: `internal/activator/swap_overlap_test.go` (a new test beside `TestSwapOverlapUsesEachArtifactsTier`, which is **not** changed)

**Interfaces:**
- Consumes: `cgroup.MaxLimit` (Task 1), `GenTier` (Task 3), `registry.Route.Size` (plan 1).
- Produces: `succTier := gb.GenTier(rt, at.Build)`; then `if rt.Size != "" || incumbent.Tier != gb.GenTier(rt, incumbent.Build) { succTier = cgroup.MaxLimit(succTier, incumbent.Tier) }`; `m.gen.Tier = succTier`. The raise is `OverlapLimit(incumbent.Tier, succTier)` as today; the restore (`leaveSet`, `retryParentRestoreLocked`) is unchanged, so with an operator size it never lowers memory.

Spec §5.4 rev 8: the max rule applies only when the host has an operator-set size (its registry `size` is non-empty) **or the incumbent runs at a size other than its own build's tier** (an operator size was in force at its start, or it was grown live, and has since been cleared: without this a cleared size would let a swap lower memory). With no operator size each artifact keeps its own tier exactly as on main, so a release that drops `children` still restores to 512 MiB at the swap and a host with no policy is byte-identical (Task 12). `rt` is the entry's route at the swap, whose `Size` Task 6 keeps current.

- [ ] **Step 1: Write the failing test**

```go
func TestSwapSuccessorStartsAtTheLargerSizeOnlyWithAnOperatorSize(t *testing.T) {
	t.Parallel()
	// (a) route Size "large", incumbent captured at TierDefault (grown by the operator; the size
	//     column now makes GenTier(v2) 1 GiB): successor 1 GiB, raise 512 MiB + 1 GiB, restore 1 GiB.
	// (b) route Size "standard", incumbent captured at 2 GiB (grown live to xlarge, Task 6, then the
	//     operator chose standard): successor 2 GiB, raise 2 GiB + 2 GiB, restore 2 GiB; the shrink
	//     waits for a cold start.
	// (c) route Size "", f.b.tiers v1 = TierChildren, v2 = TierDefault: successor 512 MiB,
	//     raise 1 GiB + 512 MiB, restore 512 MiB (main's behaviour, the same events as
	//     TestSwapOverlapUsesEachArtifactsTier/switched).
	// (d) route Size "" (the operator cleared it), incumbent captured at 2 GiB while its build's
	//     tier is TierDefault (grown live, then cleared): successor 2 GiB, raise 2 GiB + 2 GiB,
	//     restore 2 GiB; never a lowering restore. The shrink waits for a cold start.
}
```

- [ ] **Step 2: Run to see it fail**: `go test ./internal/activator/ -run 'TestSwapOverlapUsesEachArtifactsTier|TestSwapSuccessorStartsAtTheLarger'`. Expected: the new test FAILS on (a) and (b); `TestSwapOverlapUsesEachArtifactsTier` PASSES unchanged.

- [ ] **Step 3: Implement** the conditional at `swap.go:501-506`, with a comment citing spec §5.4 (rev 8) and R1-3: why it is conditional (a host with no policy stays byte-identical) and why it never lowers memory when it applies.

- [ ] **Step 4: Run** `go test ./internal/activator/ -run 'Swap'`. Expected: PASS, with `TestSwapOverlapUsesEachArtifactsTier` untouched.

- [ ] **Step 5: Commit** (`activator: with an operator size, a swap's successor starts at the larger of its size and the incumbent's`)

### Task 5: Root's `/size` verbs

**Files:**
- Create: `internal/instancectl/size.go` (`handleSize`, `handleSizeReadBack`, `parseSizeShow`)
- Modify: `internal/instancectl/server.go:323-331` (`Handler`: `POST /size`, `GET /size`, both through `claimAwareLegacy`), `server.go:443-454` (`sliceTier` becomes `sliceSize` plus a wrapper), `server.go:~73-76` (new field `ControlDropInDir`, default `/run/systemd/system.control` at ~193)
- Modify: `internal/instancectl/gen.go:83-101` (`removeGenFiles`), `gen.go:~145` (`startGen`, before `writeGenDropIn`)
- Modify: `internal/instancectl/client.go` (two methods beside `Parent`, ~317)
- Test: `internal/instancectl/size_test.go` (create), `internal/instancectl/server_gen_test.go`, `internal/instancectl/client_test.go`

**Interfaces:**
- Consumes: `cgroup.SizeByName`, `cgroup.SizeOf`, `cgroup.HighOf`.
- Produces:
  - `type SizeReadBack struct { SliceMemoryMax int64 \`json:"slice_memory_max"\`; CPUQuotaPercent int \`json:"cpu_quota_percent"\`; CPUWeight int \`json:"cpu_weight"\`; IOWeight int \`json:"io_weight"\`; UnitMemoryMax int64 \`json:"unit_memory_max,omitempty"\` }`
  - `func sliceSize(ctx, systemctl, host string, mem cgroup.Limit, sh cgroup.Shares) error`; `sliceTier(ctx, systemctl, host, tier)` = `sliceSize(..., tier, cgroup.SharesOf(tier))`, output unchanged.
  - `POST /size?host=&size=<name>&memory_max=<n>[&gen=<n>]` → 200 with `SizeReadBack`; `GET /size?host=[&gen=<n>]` → 200 with `SizeReadBack`.
  - `var ErrSizeRefused = errors.New("instance control: size refused before any write")`
  - `func (c *Client) Size(ctx context.Context, host string, gen uint64, size string, memoryMax int64) (SizeReadBack, error)`: 400, 409 and 503 wrap `ErrSizeRefused`. 503 is `claimAwareLegacy`'s answer with host claims on: **under claims there is no live change** (spec §5.4 rev 8), growth included, and the new size lands at the host's next start (shown as pending). A live verb for claim mode is follow-up work, not this plan's.
  - `func (c *Client) ReadSize(ctx context.Context, host string, gen uint64) (SizeReadBack, error)`: 400, 409 and 503 wrap `ErrSizeRefused`, as `Size`'s do (under claims the activator's first call is this read, Task 6).
  - `func SliceControlGroup(host string) string` in `names.go`: `path.Join(parentSlices, SliceName(host))`, for the agent's read in Task 7.

`handleSize`, in order:
1. Validate: host shape; `size` names a row; `memory_max` is some row's `MemoryMax`; `gen`, if present, is a positive canonical integer and `showValue(ActiveState, GenUnitName(host, gen)) == "active"`. Any failure: 400 (shape) or 409 (inactive generation), no write.
2. If `slicePopulated(host)`: read `MemoryMax` of the slice, and of the generation unit when `gen` is set; refuse 409 `memory never shrinks while the slice is populated` if `memory_max` is below either. Memory never shrinks while anything runs (R1-3); the activator never asks, and root refuses anyway.
3. `sliceSize(host, Limit{memory_max}, size.Shares)`. Failure: 502.
4. With `gen`: `set-property --runtime <gen unit> MemoryMax=<n> MemoryHigh=<HighOf> MemorySwapMax=<n>`. Failure: 502 (the slice may be written: the activator marks the host unsettled).
5. Read back with `systemctl show -p MemoryMax -p CPUQuotaPerSecUSec -p CPUWeight -p IOWeight <slice>` and, with `gen`, `show -p MemoryMax <unit>`; reply 200.

`parseSizeShow` maps `CPUQuotaPerSecUSec` `500ms`/`1s`/`2s`/`4s` to 50/100/200/400 and anything else (including `infinity`) to 0; `MemoryMax=infinity` is 0.

`startGen` removes `<ControlDropInDir>/<unit>.d` before `writeGenDropIn`, and `removeGenFiles` removes it with the other files; an empty `ControlDropInDir` skips both (tests). Systemd keeps a `set-property --runtime` on a unit until reboot, and it outranks the generation's own drop-in, so a reused generation number would otherwise start at an old size.

- [ ] **Step 1: Write the failing tests** (`fakeCtl` from `server_test.go:20`, `newServer` from `:96`)

```go
func TestSizeGrowsTheSliceThenTheGenerationThenReadsBack(t *testing.T)
// fakeCtl answers ActiveState=active for the gen unit, populated cgroup.events,
// slice MemoryMax=536870912 and unit MemoryMax=536870912 for the pre-check, and show output for the read-back.
// POST /size?host=shop-a.example.com&size=large&memory_max=1073741824&gen=3
// systemctl calls, in order, include exactly:
//  "set-property --runtime carlos-instances-shop\\x2da.example.com.slice MemoryMax=1073741824 MemoryHigh=966367638 MemorySwapMax=1073741824 CPUWeight=100 CPUQuota=200% IOWeight=100"
//  "set-property --runtime <GenUnitName(host,3)> MemoryMax=1073741824 MemoryHigh=966367638 MemorySwapMax=1073741824"
// reply decodes to the read-back the fake returned.
func TestSizeShrinksCPUWithMemoryHeld(t *testing.T)
// populated, slice at 1 GiB: size=small&memory_max=1073741824 writes
// "... MemoryMax=1073741824 MemoryHigh=966367638 MemorySwapMax=1073741824 CPUWeight=50 CPUQuota=50% IOWeight=50"
func TestSizeRefusesAMemoryShrinkWhilePopulated(t *testing.T) // slice at 1 GiB, memory_max=536870912 -> 409, no set-property
func TestSizeRefusesAnInactiveGeneration(t *testing.T)         // ActiveState=inactive -> 409, no set-property
func TestSizeRefusesBadInputs(t *testing.T)                    // size=huge, memory_max=805306368, gen=0, gen=03, bad host -> 400, no systemctl
func TestSizeUnitWriteFailureIs502(t *testing.T)               // slice write ok, unit write fails -> 502
func TestSizeReadBackParsesSystemd(t *testing.T)               // parseSizeShow table: 500ms/1s/2s/4s/infinity, MemoryMax=infinity
func TestStartGenClearsAStaleControlDropIn(t *testing.T)       // a file under <ControlDropInDir>/<unit>.d is gone before the drop-in is written; removeGenFiles removes it too
func TestClientSizeMapsRefusalsToErrSizeRefused(t *testing.T)  // Size and ReadSize: 400, 409 and 503 (claims on) -> errors.Is(err, ErrSizeRefused); 502 -> not
```

- [ ] **Step 2: Run to see them fail**: `TMPDIR=/tmp/g go test ./internal/instancectl/ -run 'TestSize|TestStartGenClears|TestClientSize'`. Expected: FAIL.

- [ ] **Step 3: Implement** as described above. Log one line per applied change: `instance-control: %s: size %s memory.max=%d (gen %d)`.

- [ ] **Step 4: Run** the step 2 command, plus `-run 'TestStart|Gen|Parent'` for the existing golden lines. Expected: PASS, with the existing `sliceTier` lines unchanged.

- [ ] **Step 5: Commit** (`instancectl: POST and GET /size, slice then serving generation, read back`)

### Task 6: The activator applies live changes

**Files:**
- Modify: `internal/activator/opset.go:72-87` (`opSet`), `opset.go:~108` (`joinOps` also waits on `resizeDone`), `opset.go:681-689` (`releasable` refuses while `resizing`), `opset.go:710-716` (`reapCurrentGen`'s generations-off proof refuses while `resizing`)
- Modify: `internal/activator/control.go` (new `SizeControl` beside `GenControl`, ~46), `internal/activator/containment.go:276-286` (`sizeControl()` beside `genControl()`; `errSizeNotLive` in the error block at ~16)
- Modify: `internal/activator/activator.go:469` (`actEntry`: `sizeSeen string`, `sizeSeenSet bool`, `sizeDirty bool`), `activator.go:4189-4206` (`finishPendingStops` calls `retrySizeLocked(e)` after `retryParentRestoreLocked(e)`)
- Modify: `internal/activator/swap.go:467-471` (admission refuses while a change is in flight or unsettled)
- Modify: `internal/activator/size.go` (Task 3's file), `internal/activator/containment.go` (ExecBackend's `SizeBackend` methods, beside `ParentLimit` ~365), `internal/activator/genbackend.go` (`SplitBackend` delegation, beside ~369)
- Test: `internal/activator/size_live_test.go` (create), `internal/activator/swap_fixture_test.go` (the fake gains `SizeBackend`), `internal/activator/containment_test.go` (`fakeSizeControl`, Astra plan R8-2)

**Interfaces:**
- Consumes: `Client.Size`, `Client.ReadSize`, `ErrSizeRefused`, `SizeReadBack` (Task 5); `EffectiveSize`, `SizedLimit` (Task 3); `cgroup.MaxLimit` (Task 1).
- Produces:
  - `opSet` gains `resizing bool`, `resizeDone chan struct{}`, `sizeUnsettled bool`.
  - A pending stop is unreleasable while `e.ops.resizing` (Astra plan R8-1), with generations on and off. `joinOps` waits for `resizeDone` only up to `opJoinBound` (`opset.go:137`); after that the stop pends and the sweep's `reapCurrentGen` finishes it, so both of its proofs refuse while a resize runs: `releasable` (`opset.go:681`, generations on, and stop()'s own check at `activator.go:4163`) reads `resizing` under `a.mu` beside `restoring` and returns false; the generations-off closure in `reapCurrentGen` (`opset.go:711`) becomes `!a.resizeInFlight(e) && a.sidecarsExited(e, true) && a.stopHostProven(e)`, where `func (a *Service) resizeInFlight(e *actEntry) bool` reads `e.ops.resizing` under `a.mu`. The resize writes the host's slice, which a later instance of the host would share, so the lease is held until it returns. `retrySizeLocked` already skips an entry that is not `actAwake`, so no new resize starts on a stopping entry.
  - `type SizeBackend interface { ResizeLive(ctx context.Context, rt registry.Route, gen uint64, size cgroup.Size, memoryMax int64) (instancectl.SizeReadBack, error); ReadSize(ctx context.Context, rt registry.Route, gen uint64) (instancectl.SizeReadBack, error) }`. `ExecBackend` implements it for `LayoutNested` only, through `sizeControl()`: `ResizeLive` calls `sc.Size(ctx, rt.Host, gen, size.Name, memoryMax)`, `ReadSize` calls `sc.ReadSize(ctx, rt.Host, gen)`. Any other layout, or a `sizeControl()` refusal, returns `errSizeNotLive`.
  - `type SizeControl interface { Size(ctx context.Context, host string, gen uint64, size string, memoryMax int64) (instancectl.SizeReadBack, error); ReadSize(ctx context.Context, host string, gen uint64) (instancectl.SizeReadBack, error) }` in `control.go`, with `var _ SizeControl = (*instancectl.Client)(nil)` (Task 5's two methods). It is a separate interface, as `StagedExeControl` is, and `GenControl` is unchanged: `genControl()` returns `GenControl` (`containment.go:277`), whose method set (`control.go:38-45`) has no size verb, so a call through it does not compile (Astra plan R8-2).
  - `func (b *ExecBackend) sizeControl() (SizeControl, error)`: `b.Control` asserted to `SizeControl`; nil or not one → `errSizeNotLive`, the refusal arm (nothing written, the change waits for the next start, no unsettled mark). `var errSizeNotLive = errors.New("activator: no live size change for this host")`.
  - Fakes: `GenControl`'s three fakes (`fakeGenControl`, `containment_test.go:21`; `exeControl`, `swap_nested_test.go:85`; `identityControl`, `identity_test.go:333`) need no new method, since `GenControl` does not change. One new fake gains both: `type fakeSizeControl struct{ fakeGenControl; rb instancectl.SizeReadBack; err error }` in `containment_test.go`, recording `size <host> <gen> <name> <mem>` and `readsize <host> <gen>`. The swap fixture's backend fake gains `SizeBackend` directly (it is a backend, not a control channel).
  - `func (a *Service) NoteSize(host string)`: sets `sizeDirty` on the entry, if any. It never blocks.
  - `func genUnitOf(rt registry.Route, g Gen) uint64` (`size.go`): `g.N` when the entry runs in a real generation unit (`!g.Worker && linksCanonical(rt, g)`, `canonlink.go:27`: the generation bound a socket of its own, so `startRole` started it through `GenControl`), else `0`. A `canonicalGen` handle (`generations.go:168`) is numbered on the ordinary run path even with generations off (`activator.go:1870`), but there is no unit by that number: root's `/size` with that `gen` would check a unit that does not exist and answer 409 (Astra plan R1-8). `0` is root's run-template path: the slice alone.
  - `type SizeState struct { Gen uint64; Raised bool; Unsettled bool; Want cgroup.Size }`; `func (a *Service) SizeState(host string) (SizeState, bool)`: false unless awake and not a worker. `Gen` is `genUnitOf(e.route, e.gen)`.
  - Swap admission: `if len(e.ops.members) > 0 || e.ops.raised || e.ops.resizing || e.ops.sizeUnsettled { return errSwapBusy }`.

`retrySizeLocked(e)` (caller holds `a.mu`), patterned on `retryParentRestoreLocked`:

```
skip unless: a.entries[e.host]==e, e.state==actAwake, !e.worker, e.route.Kind=="instance",
             no members, !raised, !restoring, !resizing, backend is a SizeBackend
if !e.sizeSeenSet { e.sizeSeen, e.sizeSeenSet = e.route.Size, true }   // the wake's fresh row
mark resizing + resizeDone; snapshot rt := e.route, g := e.gen, unsettled := e.ops.sizeUnsettled, dirty
unit := genUnitOf(rt, g)                                                // 0 = the run template: the slice alone (Astra plan R1-8)
go (off a.mu):
  fresh := a.Routes.Get(rt.Host) (nil Routes: rt); a read error ends the pass (retried next sweep)
  if !unsettled && !dirty && fresh.Size == e.sizeSeen: done             // no operator change: no call, ever
  rb, err := ReadSize(rt, unit)                                         // what the slice and unit hold now
    ErrSizeRefused or errSizeNotLive: as the refusal arm below; any other error: end the pass, unsettled unchanged
  observed := Limit{rb.SliceMemoryMax}; if unit > 0 { observed = MaxLimit(observed, Limit{rb.UnitMemoryMax}) }
  want := EffectiveSize(fresh, g.Build)
  mem := MaxLimit(want.Limit, observed)                                 // never below anything observed (R1-3, Astra plan R1-9)
  rb, err = ResizeLive(fresh, unit, want, mem.MemoryMax)                // also brings a lagging unit up to the slice
under a.mu:
  err == nil: settled := unit == 0 || rb.UnitMemoryMax == rb.SliceMemoryMax
              if settled { clear e.ops.sizeUnsettled; if e.gen.N == g.N { e.gen.Tier = Limit{rb.UnitMemoryMax, or rb.SliceMemoryMax when unit == 0} } }   // R2-1: from read-back, never from the request
              else { e.ops.sizeUnsettled = true }
              e.sizeSeen, e.route.Size = fresh.Size, fresh.Size; clear dirty
  errors.Is(err, ErrSizeRefused) or errSizeNotLive: clear dirty and record sizeSeen AND set e.route.Size = fresh.Size (nothing written; the change waits for the next start, and the next start, including an overlap swap's successor at swap.go:482, must size from it, Astra plan R6-1); e.gen.Tier and sizeUnsettled UNCHANGED: a refusal proves nothing about the limits already on the host
  any other error: e.ops.sizeUnsettled = true (slice may be written; no swap starts until a write settles it)
  clear resizing; close(resizeDone)
```

`unsettled` (Astra plan R1-9) is cleared only by a successful write whose read-back shows the slice and the serving unit at one `MemoryMax`, never by a read alone and never by a refusal. While it is set, the next pass retries even with no operator change (the `done` check above), sizing the write from the larger of the two observed figures, so a policy reversed after a partial growth (slice grown to xlarge, the unit write failed, the size set back to standard) brings the unit up to the slice rather than asking root for a shrink it refuses; and swap admission keeps refusing (`errSwapBusy`) until then, so a swap never sizes its parent from a captured tier below what the slice already holds.

The activator never sends a change while a parent is raised: a change that arrives mid-swap waits, because `retrySizeLocked` skips until the set is empty and the restore has succeeded. A change with no operator involvement (a release that changes the build's tier) sends nothing live: `sizeSeen` only moves when the column does. Under host claims the first call (`ReadSize`) is answered 503 → `ErrSizeRefused`: nothing is written, `sizeSeen` records the column, and the size takes effect at the next start (no live change under claims, spec §5.4 rev 8). An agent-cleared column (an expired or unverifiable policy, plan 1) is an ordinary change to `''`: `want` is the build's tier and `MaxLimit` keeps memory where it is, so only CPU and IO move live.

- [ ] **Step 1: Write the failing tests** (swap fixture; the fake records `size:<name>/<mem>/<gen>` and `readsize:<gen>` events and returns scripted read-backs; "gen 1" is a real generation unit, generations on and its own socket, unless a test says otherwise; every write is preceded by its `readsize`)

```go
func TestLiveGrowthWritesSliceAndUnitAndCapturesTheReadBack(t *testing.T)
// awake at gen 1, Tier 512 MiB; route row Size "" -> "large"; NoteSize; sweep:
// events "readsize:1" (slice and unit 536870912) then "size:large/1073741824/1"; fake read-back slice and unit 1073741824;
// afterwards Current(host).Tier == TierChildren, SizeState.Unsettled false.
func TestLiveGrowthWithGenerationsOffUsesTheRunTemplate(t *testing.T)
// Astra plan R1-8. Activator with generations off: the awake entry's handle is canonicalGen (N > 0, the
// route's own socket). The fake answers any nonzero gen with ErrSizeRefused (root's 409 for a unit that
// does not exist). Size "" -> "large": events "readsize:0", "size:large/1073741824/0"; read-back slice
// 1073741824; SizeState.Gen == 0, Unsettled false; Want large and no pending mark.
func TestLiveChangeWaitsForTheSwapToRestore(t *testing.T)
// swap held mid-overlap (genGate); NoteSize; sweep: no size event; release the swap;
// next sweep: exactly one size event, after the restore event.
func TestARefusedLiveResizeStillReachesTheNextSwap(t *testing.T) {
	// flat instance, route Size standard; operator sets xlarge; ReadSize -> errSizeNotLive
	// then an overlap swap: the successor starts at 2 GiB (raise incumbent + 2 GiB), not 512 MiB
}
func TestSwapRefusedWhileResizingOrUnsettled(t *testing.T)
// fake ResizeLive returns a 502-style error -> SizeState.Unsettled; Swap -> errSwapBusy (abandoned);
// next sweep with no operator change: readsize and size are sent again; a read-back with slice == unit
// -> Unsettled false, Gen.Tier from the read-back; Swap proceeds.
func TestPolicyReversalAfterAPartialGrowthStaysUnsettled(t *testing.T)
// Astra plan R1-9. Gen 1 at 512 MiB; Size "" -> "xlarge"; ResizeLive fails 502-style (the slice was
// written, the unit was not) -> Unsettled. Size -> "standard", NoteSize. Next sweep: readsize:1 answers
// slice 2147483648, unit 536870912; the write is "size:standard/2147483648/1" (the larger observed figure,
// never 536870912); its read-back slice and unit 2147483648 -> Unsettled false, Current.Tier 2 GiB; a Swap
// then raises from 2 GiB and restores to 2 GiB (never below the slice). Variant: the fake refuses that
// write with ErrSizeRefused -> Unsettled stays true and Swap -> errSwapBusy; a refusal never settles.
func TestMemoryShrinkSendsOnlyCPUAndIOAndStaysPending(t *testing.T)
// captured 1 GiB, Size "large" -> "small": event "size:small/1073741824/1" (memory held);
// SizeState.Want is small; Current.Tier stays 1 GiB.
func TestSizeBackToTheOneInForceClearsPending(t *testing.T)
// from the previous state, Size -> "large": event "size:large/1073741824/1"; Want large.
func TestNoLiveCallWithoutAnOperatorChange(t *testing.T)
// Size "" throughout, build tier changes v1 -> v2 by a swap: no size or readsize event, ever.
func TestNoLiveCallForAsleepWorkerOrFlat(t *testing.T)
// entry asleep, a worker, or ResizeLive returning errSizeNotLive: no unsettled mark, no retry storm (one call at most).
func TestNoLiveChangeUnderClaims(t *testing.T)
// ReadSize and ResizeLive returning an error wrapping ErrSizeRefused (root's 503 under claims), Size "" -> "xlarge":
// one readsize call and no size call, no unsettled mark, Current.Tier unchanged, SizeState.Want xlarge (pending); no second call on
// the next sweep; the next spawn (a wake after sleep) carries 2 GiB.
func TestJoinOpsWaitsForAResizeInFlight(t *testing.T)
// ResizeLive gated; a stop joins and returns only after the gate opens.
func TestPendingStopKeepsTheLeaseWhileAResizeRuns(t *testing.T)
// Astra plan R8-1. Not t.Parallel (sets opJoinBound). Subtests "generations on" and "generations off":
// awakeForBarrier(t, gens) (opset_test.go:58); x.a.backend = a fakeBackend wrapper implementing SizeBackend
// whose ReadSize answers slice 536870912 and whose ResizeLive signals entered and blocks on a gate;
// opJoinBound = 100 * time.Millisecond. NoteSize(host); sweepOnce; wait for entered.
// rep := x.b.lastRep(); Bounce(host); waitFor e.pendingStop (joinOps passed opJoinBound).
// sweepOnce; waitFor a reapCurrentGen pass to finish (!e.genReaping after it was set);
//   rep.isClosed() false, e.pendingStop true, e.ops.resizing true. Twice, so a second sweep cannot release it either.
// open the gate; waitFor !e.ops.resizing; sweepOnce; waitFor rep.isClosed.
// Without the fix, the first sweep releases the lease with the resize still running.
func TestExecBackendSizesThroughSizeControl(t *testing.T)
// Astra plan R8-2, containment_test.go. nestedBackend(t, ctl, &fakeUnit{}) with b.Control = fakeSizeControl{...}:
// ReadSize(rt, 3) then ResizeLive(rt, 3, large, 1073741824) -> calls "readsize h.example.com 3\nsize h.example.com 3 large 1073741824",
// each returning the fake's read-back. b.Control = fakeGenControl{ctl} (no size verbs) -> both errors.Is(err, errSizeNotLive), no call.
// A fenced layout (built as instancekey_test.go:866-885 builds one) -> errSizeNotLive, no call.
```

- [ ] **Step 2: Run to see them fail**: `go test ./internal/activator/ -run 'LiveGrowth|LiveChangeWaits|SwapRefusedWhileResizing|PolicyReversalAfterAPartialGrowth|MemoryShrink|SizeBack|NoLiveCall|NoLiveChangeUnderClaims|JoinOpsWaitsForAResize|PendingStopKeepsTheLeaseWhileAResize|ExecBackendSizesThroughSizeControl'`. Expected: FAIL.

- [ ] **Step 3: Implement** as above. `ExecBackend.ResizeLive`/`ReadSize` mirror `ParentLimit`'s layout switch (`containment.go:365-386`), calling through `sizeControl()`, not `genControl()`, and without `ParentLimit`'s `GenContainment` refusal (gen 0 is the run template's slice).

- [ ] **Step 4: Run** the step 2 command and `go test ./internal/activator/ -run 'Swap|Restore|Join|Barrier|Pending'`. Expected: PASS.

- [ ] **Step 5: Commit** (`activator: live size changes under the operation set; captured tier from read-back; unsettled hosts start no swap`)

### Task 7: The agent wires sizes and reports them

**Files:**
- Modify: `internal/host/agent.go` (~1560-1605, where the agent builds `provision.ReconcileConfig`): set `cfg.PolicyChanged` to the armed `Service`'s `NoteSize` (plan 1's hook, called after each converge of a row's policy columns; an egress-only change makes a harmless no-op pass)
- Modify: `internal/host/agent.go` (~405-430, where the `ExecBackend` and activator `Service` are built: store `armedSizeSource`), `agent.go:3857` (status metrics: `SizeCommittedMiB`)
- Create: `internal/host/sizestatus.go` (`armedSizeSource`, `readSizeInForce`, `sizeCell`, `sizeCommittedMiB`)
- Modify: `internal/host/layoutleg.go:182-216` (`layoutStatusReport` fills `RowLayout.Size` for activator-managed rows)
- Modify: `internal/status/snapshot.go:230-237` (`RowLayout.Size string \`json:"size,omitempty"\``), BoxMetrics (~469-600: `SizeCommittedMiB *int64 \`json:"size_committed_mib,omitempty"\``)
- Test: `internal/host/sizestatus_test.go` (create), `internal/host/layoutleg_test.go` (or the file holding `layoutStatusReport` tests)

**Interfaces:**
- Consumes: `Service.SizeState`, `Service.NoteSize`, `ExecBackend.EffectiveSize` (Tasks 3, 6), `instancectl.SliceControlGroup`, `instancectl.GenUnitName`, `provision.ReconcileConfig.PolicyChanged` (plan 1).
- Produces:
  - `var armedSizeSource atomic.Pointer[sizeSource]`; `type sizeSource struct { svc *activator.Service; backend *activator.ExecBackend; cgroupRoot string }`
  - `func readSizeInForce(cgroupRoot, host string, gen uint64) (cgroup.Size, bool)`: `memory.max` of the generation unit's cgroup when `gen > 0` and it exists, else of the slice; matched by `cgroup.SizeOf` on memory alone (spec §5.4 "Read-back"). Not a row, or unreadable: false.
  - `func sizeCell(inForce cgroup.Size, ok bool, st activator.SizeState) string`: `swap` while `st.Raised`; `?` when `!ok`; `inForce.Name` when it equals `st.Want.Name`; else `inForce.Name + ">" + st.Want.Name`. Rows not awake, flat rows and workers: `-`.
  - `func sizeCommittedMiB(src *sizeSource, routes []registry.Route) *int64`: the sum of `EffectiveSize(rt, current build).Limit.MemoryMax >> 20` over awake instance entries; nil with no source armed.

The read is of cgroupfs, which is what systemd wrote and the kernel holds: a read-back, not intent. It is the agent's own read (no root call per status tick).

- [ ] **Step 1: Write the failing tests**

```go
func TestSizeCell(t *testing.T) // table: raised -> "swap"; !ok -> "?"; large/large -> "large"; large in force, want small -> "large>small"; standard in force, want xlarge -> "standard>xlarge"
func TestReadSizeInForcePrefersTheServingUnit(t *testing.T)
// fixture tree under t.TempDir(): <slice>/memory.max=2147483648 (raised), <slice>/<gen unit>/memory.max=1073741824 -> large;
// no gen dir -> the slice's; "max" -> false
func TestLayoutReportCarriesSize(t *testing.T) // an armed source whose SizeState says awake gen 2 -> RowLayout.Size from the fixture; an asleep row -> "-"
func TestSizeCommittedSumsAwakeEffectiveSizes(t *testing.T) // two awake (small, xlarge) and one asleep (large) -> 256+2048 = 2304
```

- [ ] **Step 2: Run to see them fail**: `go test ./internal/host/ -run 'SizeCell|ReadSizeInForce|LayoutReportCarriesSize|SizeCommitted'`. Expected: FAIL.

- [ ] **Step 3: Implement**; set `cfg.PolicyChanged` to call `NoteSize` on the armed source's `Service` (nil-safe before it is armed) and store `armedSizeSource` once the `Service` exists (`cgroupRoot` `/sys/fs/cgroup`).

- [ ] **Step 4: Run** the step 2 command. Expected: PASS. Cross-compile check: `GOOS=darwin go build ./internal/host/ && GOOS=windows go build ./internal/host/`.

- [ ] **Step 5: Commit** (`host: size changes nudge the activator; status carries the size in force and the committed figure`)

### Task 8: `mem_total_mib` in the edges file

**Files:**
- Modify: `internal/host/edgesfile.go:229-330` (`edgesFile.MemTotalMiB int64 \`json:"mem_total_mib,omitempty"\``, top level, beside plan 2's `addrs`), `edgesfile.go:~826` (`edgesFileLoop`'s `ident`: set once from `capacityMiB(readMemBytes, ...)`'s memory half)
- Modify: `internal/edgesfile/snapshot.go:28-99` (`PlacementView.MemTotalMiB int64 \`json:"mem_total_mib"\``)
- Test: `internal/host/edgesfile_test.go`, `internal/edgesfile/snapshot_test.go`

**Interfaces:**
- Produces: `PlacementView.MemTotalMiB` (0 = missing or unreadable), read by Task 9.

The field is part of the write gate (`edgesfile.go:659-668`) because only `Headroom` is cleared from the gate copy, so a changed total rewrites the file. It does not depend on region HA or on headroom freshness (Astra R2-2).

- [ ] **Step 1: Write the failing tests**

```go
func TestEdgesFilePublishesMemTotal(t *testing.T)     // ident.MemTotalMiB = 3884 -> the written JSON has "mem_total_mib":3884 at top level, with region HA off (no headroom)
func TestEdgesFileMemTotalIsInTheGate(t *testing.T)   // same file, total changes 3884 -> 7820 -> a second write; unchanged -> none
func TestPlacementViewReadsMemTotal(t *testing.T)     // parse; absent -> 0
// The §3a box budget for sizes, pinned (ruling 11). Fails on any increase.
func TestSizesAddNoBoxStoreRequests(t *testing.T)
// a counting store under the edges write pass: 288 passes (one day) with constant routes and
// ident.MemTotalMiB 3884 make exactly the requests the same 288 passes make with MemTotalMiB 0
// (the field adds none); a changed total adds exactly one Put. (The activator's live-size loop
// takes no store at all: Task 6's retrySizeLocked reads a.Routes, the local registry.)
```

- [ ] **Step 2: Run to see them fail**: `go test ./internal/host/ -run 'EdgesFile.*MemTotal|TestSizesAddNoBoxStoreRequests' && go test ./internal/edgesfile/ -run PlacementViewReadsMemTotal`. Expected: FAIL.

- [ ] **Step 3: Implement.**

- [ ] **Step 4: Run** the step 2 command and `go test ./internal/host/ -run EdgesFile`. Expected: PASS.

- [ ] **Step 5: Commit** (`host: publish mem_total_mib in the edges file`)

### Task 9: The console's quarter-of-a-box refusal and committed report

**Files:**
- Create: `internal/console/policysize.go` (`sizeBoxes`, `sizeCapacityCheck`, `sizeCommitted`)
- Modify: `internal/console/apipolicy.go` `handleAPIPolicyPut` (plan 1): after shape validation and before `checkEgressGrant` and the audit write, for a change that sets `default_size` or a `size` value other than `default`, call `sizeCapacityCheck`; on success, add `committed` to the reply
- Test: `internal/console/policysize_test.go` (create)

**Interfaces:**
- Consumes: `PlacementView.MemTotalMiB` (Task 8), `BoxMetrics.SizeCommittedMiB` (Task 7), `readEdgesSnapshot` (`instancesplacement.go:82`), `status.LoadBoxesComplete` (`internal/status/fleet.go:234`), `status.BoxStale` with `status.SnapshotPeriod`, `registry.ListFleets` and `ListFleetBoxes` (`internal/registry/fleets.go:230,445`) through `s.openPassRegistry()`, `s.homeRegionIn` (`apiinstancemove.go:306`).
- Produces:
  - `type sizeBox struct { Box, Region string; TotalMiB int64 }` (`TotalMiB 0` = unknown)
  - `func (s *Server) sizeBoxes(ctx context.Context, acct *Account, recs []provision.Record) (boxes []sizeBox, complete bool, err error)`. **The eligible boxes come from the box listings, not from edges files** (Astra plan R2-5): the platform boxes of `status.LoadBoxesComplete(ctx, s.cfg.Releases)` that are not stale, plus the `active` `FleetBox` rows of every fleet whose `Account` is the app's account (fleet boxes never publish an edges file, `edgesfile.go:803`, so their totals are unknown). With records, a platform box counts when `s.homeRegionIn(b.Region) == s.homeRegionIn(rec.Region)` for one of them, or when an edges file lists it serving one of the records' hosts (stale or not); a fleet box of the account always counts. With no records (an app default on an app with no instances yet), every eligible box. **Then the totals are joined:** one `readEdgesSnapshot`, matched on the file's `Box` to the listing's label (the same join plan 2's `not_checked` makes); a box with no file, an unreadable file or no `mem_total_mib` gets `TotalMiB 0`. `complete` is false when `LoadBoxesComplete` says incomplete, the registry or a fleet's roster cannot be read, or the edges listing fails.
  - `func (s *Server) sizeCapacityCheck(ctx context.Context, acct *Account, recs []provision.Record, size cgroup.Size) error`: for a size above `standard`, refuses (409, the door's refusal shape) when `!complete` (string 3) or when any box in the set has `TotalMiB == 0`, naming the first such box by label order (string 2); for any size, refuses when `size.Limit.MemoryMax >> 20 > TotalMiB / 4` for the smallest known total, naming that box and its total (string 1). `small` and `standard` are never refused for an unknown total. Reads happen only on a size change (spec §3a).
  - `type sizeCommittedBox struct { Box string \`json:"box"\`; CommittedMiB int64 \`json:"committed_mib"\`; TotalMiB int64 \`json:"total_mib"\`; FreeMiB int64 \`json:"free_mib"\` }`; `func (s *Server) sizeCommitted(ctx context.Context, boxes []string) []sizeCommittedBox` from each box's status snapshot (`SizeCommittedMiB`, `MemTotalBytes`, `MemAvailBytes`); a box without them is left out. Information, never a gate.

Placement (`boxchoice`) is unchanged.

- [ ] **Step 1: Write the failing tests**

```go
func TestSizeCapacityRefusesAboveAQuarterOfTheSmallestBox(t *testing.T)
// boxes 3884 and 7820 MiB serving the app: xlarge (2048 > 971) refused naming the 3884 box and "3884";
// large (1024 > 971) refused; standard passes.
func TestSizeCapacityRefusesAboveStandardWhenATotalIsMissing(t *testing.T) // one box with no mem_total_mib: large refused naming it; standard and small pass
func TestSizeCapacityRefusesAboveStandardOnAnIncompleteSnapshot(t *testing.T) // an unreadable edges file: large refused; standard passes
func TestSizeCapacityRefusesForAnEligibleBoxWithNoEdgesFile(t *testing.T)
// Astra plan R2-5: box-a has a fresh status report in the app's region and no edges file at all;
// box-b publishes mem_total_mib 65536. large refused naming box-a (string 2); standard and small pass.
// The same with box-a's status report stale and serving nothing: large passes (box-b, 1024 <= 16384).
func TestSizeBoxesComeFromTheListingsNotTheEdgesFiles(t *testing.T)
// an active fleet box of the app's account (no edges file) is in the set with TotalMiB 0; a detached one
// and another account's fleet box are not; a platform box in another region that serves nothing is not;
// one serving a host is, even when its status is stale
func TestSizeCapacityRefusesAboveStandardWhenTheBoxListingIsIncomplete(t *testing.T)
// LoadBoxesComplete reports incomplete (an unreadable status report): large refused (string 3); standard passes
func TestSizeCommittedReportsEachBox(t *testing.T) // status snapshot with size_committed_mib 2304, total 3884 MiB, avail 1200 MiB -> {box, 2304, 3884, 1200}
func TestPolicyDoorRefusesAnOversizeBeforeTheAuditWrite(t *testing.T) // through plan 1's door: refused change writes no audit event and no policy object
```

- [ ] **Step 2: Run to see them fail**: `go test ./internal/console/ -run 'SizeCapacity|SizeBoxes|SizeCommitted|PolicyDoorRefusesAnOversize'`. Expected: FAIL. (Tests build status reports with `status.Box` JSON under `status/boxes/`, fleets with `reg.CreateFleet` and `AddFleetBox`, and edges files under `control/edges/`, on the fixture's `DirStore`.)

- [ ] **Step 3: Implement.** Refusal texts are Task 14's strings 1-3.

- [ ] **Step 4: Run** the step 2 command. Expected: PASS.

- [ ] **Step 5: Commit** (`console: refuse a size above a quarter of the smallest box; report each box's committed figure`)

### Task 10: SIZE on screen

**Files:**
- Modify: `internal/console/apistatuslayout.go:22-32` (`apiStatusLayoutRow.Size string \`json:"size,omitempty"\``), `:111-115` (copy `rl.Size`)
- Modify: `status_instances.go:212-250` (`printStatusLayout`: a `SIZE` column after `LAYOUT`; one footnote when any cell holds `>`)
- Modify: `apps_policy.go` (plan 1; `apiAppPolicy` gains `Committed []sizeCommittedBox \`json:"committed,omitempty"\``) and the `--size` success paths of `appsSetRun` (`apps_updates.go`) and `instancesSetRun` (`instances_updates.go`): print the reply's `committed` lines with `printSizeCommitted`
- Test: `status_instances_test.go` (or the file holding `printStatusLayout` tests), `internal/console/apistatuslayout_test.go`

**Interfaces:**
- Consumes: `RowLayout.Size` (Task 7), `sizeCommittedBox` (Task 9).
- Produces: `func printSizeCommitted(w io.Writer, boxes []sizeCommittedBox)` (CLI side decodes its own copy of the struct).

Heading with this plan alone: `BOX  HOST  LAYOUT  SIZE  REASON`. With plan 2's `EGRESS` merged: `BOX  HOST  LAYOUT  SIZE  EGRESS  REASON`. An empty `Size` from an older box prints `-`. `instances list` does not gain SIZE (its table is already thirteen columns; spec §10 leaves this to the builder).

- [ ] **Step 1: Write the failing tests**

```go
func TestStatusLayoutShowsSize(t *testing.T)
// rows with Size "large", "large>small", "swap", "" -> cells large, large>small, swap, -;
// heading exactly "BOX  HOST  LAYOUT  SIZE  REASON"; the pending footnote appears once, only when a ">" cell exists
func TestStatusLayoutDoorCarriesSize(t *testing.T) // a box snapshot row with size "xlarge" reaches the door's JSON
func TestPrintSizeCommitted(t *testing.T)           // one line per box, Task 14's string 5 with 2304, 3884, 1200
```

- [ ] **Step 2: Run to see them fail**: `go test . -run 'StatusLayoutShowsSize|PrintSizeCommitted' && go test ./internal/console/ -run StatusLayoutDoorCarriesSize`. Expected: FAIL.

- [ ] **Step 3: Implement.** Strings are Task 14's 4-6, verbatim once approved.

- [ ] **Step 4: Run** the step 2 command. Expected: PASS.

- [ ] **Step 5: Commit** (`cli: SIZE in status --layout; committed figures after a size change`)

### Task 11: Production-wired witnesses on the root runner

**Files:**
- Create: `internal/instancectl/size_rootrunner_linux_test.go` (`//go:build linux && rootrunner`)
- Modify: `internal/host/plan14_installed_launch_root_linux_test.go` (a size parameter to `plan14InstalledClaimLaunch`, ~149) and `internal/host/claimlaunch_transport_test.go:120` (`TestClaimRoleLaunchEndToEndThroughTheRootProtocol` over small and xlarge)

**Interfaces:**
- Consumes: everything above, through the real control service and units.

- [ ] **Step 1: Write the witnesses**

```go
func TestSizesThroughEveryStartPathRootRunner(t *testing.T)
// for small and xlarge, through the real Server and systemd: run, generation, seed, sidecar, cmd.
// After each start: `systemctl show -p MemoryMax -p MemoryHigh -p CPUQuotaPerSecUSec -p CPUWeight -p IOWeight <slice>`
// equals the table row (small: 268435456, 241591905, 500ms, 50, 50; xlarge: 2147483648, 1932735276, 4s, 200, 200).
func TestLiveGrowthReachesTheServingGenerationsOwnCapRootRunner(t *testing.T)
// a generation started standard; POST /size large with gen: the unit's MemoryMax is 1073741824 and its
// cgroup memory.max reads 1073741824; a process allocating 700 MiB in it survives.
func TestMemoryShrinkLeavesARunningProcessAloneRootRunner(t *testing.T)
// generation at large holding 700 MiB; POST /size small with memory_max=1073741824: the process lives;
// a POST with memory_max=268435456 is 409; stop, cold start at small: slice MemoryMax 268435456.
func TestReusedGenerationNumberStartsAtItsOwnSizeRootRunner(t *testing.T)
// gen 1 grown to xlarge live, stopped; gen 1 started again at standard: the unit's MemoryMax is 536870912.
```
In `plan14InstalledClaimLaunch`, run the installed launch once with the route's `Size` set to `small` and once to `xlarge`, and assert the slice's `MemoryMax` read back from systemd. In the transport end-to-end test, set `MemoryMax` from the two sizes and assert root accepted and the reserved role carries it.

- [ ] **Step 2: Run** with the sandbox off:
`~/.cache/tmp/claude-1001/own/after236/root-runner.py --worktree $PWD --pkg ./internal/instancectl --run 'RootRunner$'` and `--pkg ./internal/host --run 'TestPlan14InstalledClaimLaunchRootRunner'`; locally `go test ./internal/host/ -run TestClaimRoleLaunchEndToEndThroughTheRootProtocol`.
Expected: PASS. A failure here is a defect in Tasks 2-6, fixed there.

- [ ] **Step 3: Commit** (`sizes: root-runner witnesses for every start path, live growth, shrink and the claim launch`)

### Task 12: The byte-identical proof

**Files:**
- Create: `internal/instancectl/size_identical_test.go`, `internal/activator/size_identical_test.go`

- [ ] **Step 1: Write the tests** (they should pass at once; they pin the claim)

```go
func TestNoSizeColumnIsByteIdenticalToMain(t *testing.T)
// instancectl: for TierDefault and TierChildren, sliceTier's set-property line, GenDropIn(host, 3, tier)
// and /parent's line equal literal strings copied from main at the plan's base commit
// (e.g. "MemoryMax=536870912 MemoryHigh=483183819 MemorySwapMax=536870912 CPUWeight=100 CPUQuota=100% IOWeight=100").
func TestNoSizeColumnSendsNoLiveCall(t *testing.T)
// activator: a wake, a swap and ten sweeps with Size "" make no size or readsize call, and every
// spawn's tier equals the Tier/TierOf seam's.
func TestNoSizeColumnSwapIsMains(t *testing.T)
// activator: Size "", a swap from a children build (v1) to one without (v2): raise 1 GiB + 512 MiB,
// restore 512 MiB, successor at 512 MiB, exactly main's events (spec §5.4 rev 8: no exception).
```
There is no exception to state: with no operator size every swap is main's (Task 4).

- [ ] **Step 2: Run** `TMPDIR=/tmp/g go test ./internal/instancectl/ -run NoSizeColumn && go test ./internal/activator/ -run 'NoSizeColumn|TestSwapOverlapUsesEachArtifactsTier'`. Expected: PASS.

- [ ] **Step 3: Commit** (`sizes: prove an empty size column is byte-identical to main`)

### Task 13: The census, as an approval (#369), with the new root reads as decisions

The flow is AGENTS.md "The census: an approval, not a decision". `NAME` is the branch this plan is built on (`instance-policy-3-sizes` unless built elsewhere); the overlay joins `internal/provision/testdata/plan14-root-reads-chain.tsv` after plan 2's, so it loads after `ci-speed-activator`, `securelisten-337` and every chained overlay. `plan14_root_reads_test.go` is not edited by hand.

**Files:**
- Scratch (not committed): `$TMPDIR/census-claims-instance-policy-3.tsv`
- Created by the tool, or by hand for the decision rows: `internal/provision/testdata/plan14-root-reads-instance-policy-3-sizes.tsv`, its chain line, `docs/superpowers/notes/census-proposal-instance-policy-3-sizes.md`

- [ ] **Step 1: Read the card.** `make census-card`. Expected approval classes (`body`, `sites`, `envelope`): `parseRequest`, `claimTier`, `sliceTier`/`sliceSize`, `claimLaunchTier`, `claimIsolatedPaths`, `claimBoundSnapshot`, `prepareStrict`, `PrepareGen`, `ValidParentLimit`, `SharesOf` (the same reads, or none, in edited bodies) and the re-pinned packages (`internal/cgroup`, `internal/instancectl`, `internal/host`, `internal/activator`, `internal/status`, `internal/edgesfile`). Expected decision classes (`new` or `reads`): `instancectl` `handleSize` and `handleSizeReadBack` (root: `systemctl show` of a slice and a generation unit, a `cgroup.events` read); `startGen` and `removeGenFiles` (a new kind of root action: removing `/run/systemd/system.control/<unit>.d`, keyed by a validated unit name); `host` `readSizeInForce` (the agent's cgroupfs read, J4).
- [ ] **Step 2: Write the CLAIMS file** for the approval-class units (`<file>:<unit><TAB><what changed; no read added, or which>`), and **write the decision rows by hand** in the chained overlays' shape, each with its executing identity and proposed disposition.
- [ ] **Step 3: Propose.** `make census-propose NAME=instance-policy-3-sizes CLAIMS=$TMPDIR/census-claims-instance-policy-3.tsv`: the overlay (rows `rev3=census-ruling-instance-policy-3-sizes`), the fingerprints, re-pins, seal, chain line and card, with the census checked clean.
- [ ] **Step 4: Ask.** The card goes to Paul (approve or hold) for the approval rows; the decision rows go to #280 with the card, for the census owner's ruling. Record both on #280: who, when, the tip. Merge waits for them.
- [ ] **Step 5: Run** `go test ./internal/provision/ -run '^TestPlan14RootReadCensus$' -count=1`. Expected: PASS.
- [ ] **Step 6: Commit** (`census: instance-policy-3 sizes, for approval and ruling (#280, #369)`). Rerun Step 3 with the same `NAME` after any later code change. Delete the scratch CLAIMS file.

### Task 14: Copy review

Collect every user-facing string from Tasks 9 and 10 and run the `copy-review` skill before merge. Apply the approved text verbatim, and re-run the tests that pin it.

| # | Where | Draft |
|---|---|---|
| 1 | door refusal, `sizeCapacityCheck` | `%s is more than a quarter of the memory on %s (%d MiB). Choose a smaller size.` |
| 2 | door refusal, missing total | `%s does not publish its memory total, so only small and standard can be set. Upgrade the box, then try again.` (the second sentence fits a platform box on an older release; a fleet box never publishes one, so for it the review should choose the wording) |
| 3 | door refusal, incomplete read | `Could not read every box's memory total, so only small and standard can be set. Try again in a minute.` |
| 4 | `status --layout` heading | `BOX  HOST  LAYOUT  SIZE  REASON` (with plan 2: `... SIZE  EGRESS  REASON`) |
| 5 | CLI after a size change, per box | `%s: %d MiB committed to awake instances, of %d MiB. %d MiB free.` |
| 6 | `status --layout` footnote | `A size after > takes effect when the instance next starts cold. Restart the instance to apply it now.` |

The cell words `swap`, `-` and `?` are reviewed with string 4. Root's `/size` error texts and the activator's log lines are internal and not reviewed.

- [ ] **Step 1:** Invoke `copy-review` with the table; wait for the result.
- [ ] **Step 2:** Apply it; run `go test . -run 'StatusLayoutShowsSize|PrintSizeCommitted' && go test ./internal/console/ -run 'SizeCapacity'`. Expected: PASS.
- [ ] **Step 3: Commit** (`sizes: approved copy`)

## Self-review (after Astra plan R1)

Spec coverage is unchanged (§5.1 table, §5.4 growth, never-shrink and the swap rule). Names checked: `genUnitOf` is defined in Task 6 and used for `ResizeLive`, `ReadSize` and `SizeState.Gen`, which Task 7's `readSizeInForce` reads; `Client.ReadSize` maps refusals as Task 6 expects; `SetPolicy`'s fourth argument matches plan 1 and the brief (this plan never calls it). No new copy.

## Review dispositions (Astra plan R1)

| Finding | What changed |
|---|---|
| R1-8 (P1) logical generation numbers block live growth | Task 6: `genUnitOf` sends `gen=0` (root's run-template path, the slice alone) unless the entry runs in a real generation unit (`linksCanonical`), and the slice limit is read before every write. Test: `TestLiveGrowthWithGenerationsOffUsesTheRunTemplate`. |
| R1-9 (P1) partial growth then a reversal permits a lowering swap | Task 6: every write is sized from the larger of the observed slice and unit limits; `sizeUnsettled` clears only on a write whose read-back shows slice and unit equal, never on a read or a refusal; swap admission keeps refusing until then. Task 5: `ReadSize` maps refusals to `ErrSizeRefused`. Test: `TestPolicyReversalAfterAPartialGrowthStaysUnsettled`. |
| R1-10 (P1) size-table initialization cycle | Task 1: plan 1's literal `Sizes` rows stay literal; only the tiers and `SharesOf` are derived, from the table; `go vet` and plan 1's `TestSizesTableIsLiteral` run in Step 4. |

## Self-review (after spec rev 9 and Astra plan R2)

Spec coverage: §5.5's refusal now covers every box an app can be placed on, not only those with an edges file (Task 9); ruling 9 changes nothing for sizes (under claims a new size waits for the next start, Tasks 5 and 6 as before); ruling 11 and §3a: sizes add no steady-state request (Task 8's counting test; the console reads only on a size change). Names: `sizeBoxes(ctx, acct, recs) ([]sizeBox, bool, error)` and `sizeCapacityCheck(ctx, acct, recs, size)` are used the same way in Task 9's interfaces, rules and tests, and plan 1's door calls `sizeCapacityCheck` where plan 1 says (after size validation, before `checkEgressGrant`); `edgesFilePlacementView` is no longer this plan's return type. Cross-plan: the `SIZE` column before `EGRESS` (Task 10) and the `startGen` line above plan 2's egress call are unchanged; plan 2 no longer has a claim-mode source, so nothing here sits beside one. Placeholders: none. Copy: string 2 reworded as a draft, with a note for the review.

## Review dispositions (Astra plan R2 + spec rev 9)

| Finding or ruling | What changed |
|---|---|
| R2-5 (P1) boxes without edges files bypass the missing-total refusal | Task 9: eligible boxes come from the status listing (`status.LoadBoxesComplete`, non-stale) and the account's fleet roster (`ListFleetBoxes`, active), then the published `mem_total_mib` is joined by box name; a box with no file, an unreadable one or no total is unknown and refuses any size above `standard`; an incomplete listing does too. Tests: `TestSizeCapacityRefusesForAnEligibleBoxWithNoEdgesFile` (a box with a status report and no edges file beside a 64 GiB published box), `TestSizeBoxesComeFromTheListingsNotTheEdgesFiles`, `TestSizeCapacityRefusesAboveStandardWhenTheBoxListingIsIncomplete`. |
| Ruling 9 | No change: sizes under claims already wait for the next start. |
| Ruling 11, spec §3a | Global Constraints state the budget; Task 8's `TestSizesAddNoBoxStoreRequests` pins that `mem_total_mib` adds no request. |
| Census (#369) | Task 13 uses the approval flow; the new root units are decision rows written by hand and ruled on #280. |

## Review dispositions (Astra plan R6)

| Finding | Change |
|---|---|
| R6-1 a refused live resize never reaches a flat overlap swap | Task 6: the refusal arm updates `e.route.Size` too, leaving the captured tier and `unsettled` alone. Test `TestARefusedLiveResizeStillReachesTheNextSwap`. |

## Review dispositions (Astra plan R8)

| Finding | Change |
|---|---|
| R8-1 (P1) a timed-out resize join can release the host while its resize still runs | Verified: `joinOps` is bounded (`opset.go:137`), and neither `releasable` (`opset.go:681`) nor the generations-off proof in `reapCurrentGen` (`opset.go:711`) looks at a resize. Task 6: both refuse while `e.ops.resizing` (`releasable` beside `restoring`; the generations-off closure through `resizeInFlight`). Test `TestPendingStopKeepsTheLeaseWhileAResizeRuns`, generations on and off, past `opJoinBound`, through the pending-stop sweep. |
| R8-2 (P1) `GenControl` has no size verb | Verified: `genControl()` returns `GenControl` (`containment.go:277`), whose methods (`control.go:38-45`) have no `Size` or `ReadSize`. Task 6: a separate `SizeControl` interface and `sizeControl()` accessor; `GenControl` and its three fakes are unchanged; a new `fakeSizeControl` gains both methods. Test `TestExecBackendSizesThroughSizeControl`. Task 5 needs no change: `Client.Size` and `Client.ReadSize` already have the signatures `SizeControl` names. |
