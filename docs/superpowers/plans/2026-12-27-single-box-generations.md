# Storage Generations on Single Boxes Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A box that serves HA instances alone can run them in storage generations, exactly as a group member does.

**Architecture:** The switch `CARLOS_HA_GENERATIONS` gets a third value, `single`, for fixed boxes. On it, a fixed box runs the take a group member runs today, unchanged. It needs one more storage permission, and a lowest release that the box enforces for itself.

**Tech Stack:** Go: `internal/activator`, `internal/lease`, `internal/host`, `internal/hostenv`, `internal/version`; OpenTofu: `infra/modules/region-host`.

**Spec:** `docs/superpowers/specs/2026-12-26-ha-conversion-offline-design.md` §4. **GEN** is `docs/superpowers/specs/2026-11-12-region-ha-storage-generations-design.md`. Two earlier versions of this plan are in the branch's history: writing on in the same generation, and copying at sleep. Neither is to be built.

## Global Constraints

- Every take owns the generation named after its own lock number. The take itself (`internal/lease/gentake.go`, `genstart.go`) isn't changed.
- An instance whose lock is plain stays plain on a `single` box, with today's requests.
- `on` and `fast` keep today's meaning, on members and on fixed boxes.
- `single` is set only on dev, for test instances, until #2176 is settled and #2178 is fixed. The flagship waits for Paul.
- No new user-facing copy. Runbook text goes through `copy-review`.
- Census: every change here to a file in scope (`AGENTS.md`, "The census") needs a proposal and an independent reviewer's approval before the merge. That includes `infra/`.
- Run targeted tests while building. CI runs the full suite. Commit subjects under 80 characters.

## Decisions in this plan

1. **`single` is set by hand.** A box can't tell reliably that it is alone. If another box serves the region too, the lock still decides who runs.
2. **An instance with no lock yet starts in generations on a `single` box.** That's how the drill gets one. If its place in the bucket already holds data, the wake is refused, as on any HA box.
3. **`single` includes `fast`.** After a crash the same box takes over once it has proved the old process gone, without waiting for the lease to run out.
4. **The update unit isn't changed.** It can run `carlos.prev` without asking about generations. A new check there would have to run the binary just installed, which may be the broken one, and that would remove the last way back that doesn't depend on it. Instead, the switch goes on only when every installed binary has the feature and no update is in progress (Task 3). From then on the floor lets nothing else in, so `carlos.prev` always has it too.
5. **The wake keeps the copy.** It costs about half a second at the median (design §4). The slow tail is #1781.

## Review Focus

- **`single` is removed while instances still have a `head.json`:** they can't start anywhere. The runbook must say so, and the box must warn. → Task 2
- **A box is rolled back, by an update, a recovery or a person:** no build that would refuse these instances may be activated. → Task 2
- **The switch goes on before the permission:** a wake that has something to copy must fail before `head.json` changes, and work once the permission is there. A first wake has nothing to copy and succeeds. → Task 3
- **The agent dies, then the instance is woken by the new agent:** it takes over at once, with every row that reached the store. → Task 3
- **`single` is set on a group member by mistake.** → Task 2

---

### Task 1: Permission to copy exact versions

**Files:**
- Modify: `infra/modules/region-host/main.tf` (`host_buckets`), `infra/modules/region-host/group_iam.tf`, `infra/modules/region-host/variables.tf`
- Test: `infra/modules/region-host/tests/store_versioning.tftest.hcl`

**Interfaces:**
- Produces: variable `single_box_generations` (bool, default false), and `local.replica_ltx_objects = "${var.data_bucket_arn}/instances/*/????/????????????????-????????????????.ltx"`. True adds one statement to a **fixed** box's role: `s3:GetObjectVersion` on that ARN alone.

- [ ] **Step 1: Write the failing tests.** Off: the policy equals today's. On: exactly that one statement more, with no deployment-bucket resource. On with `group_config` set: refused by a validation, since a group already has it. The group member's policy is the same in every case.
- [ ] **Step 2:** Run `tofu -chdir=infra/modules/region-host init -backend=false -input=false`, with `TF_CLI_CONFIG_FILE` at the pinned mirror as `.amadan/opentofu.sh` sets it. Then `tofu -chdir=infra/modules/region-host test -filter=tests/store_versioning.tftest.hcl`. Expected: FAIL, no such variable.
- [ ] **Step 3: Implement.** Share the ARN, not the statement: the member's also covers its bootstrap objects. Correct the comment "Only a group member takes a generation".
- [ ] **Step 4:** Same command. Expected: PASS.
- [ ] **Step 5: Commit** `infra: let a fixed box copy exact backup versions (#2161)`

### Task 2: The switch, and the lowest release

**Files:**
- Modify: `internal/activator/hawake.go`, `internal/activator/haadopt.go`, `internal/activator/haforward.go`, `internal/lease/ha.go`, `internal/lease/legacytake.go`, `internal/host/edgesfile.go` (`takesGenerationsLocks`), `internal/host/genfloor.go`, `internal/host/proxyfeature.go` (`requiredFeatures`, `featureRefusal`), `internal/host/guardexec.go`, `internal/host/agent.go`, `internal/hostenv/hostenv.go`, `internal/hostenv/group.go`, `internal/version/features.go`, `commands_test.go` (the `version --json` golden)
- Test: beside each; extend `TestGenerationsSwitchParse`, `TestOptionAOnlyEligibleBoxesTakeGenerationsLocks`, `TestEdgesFileRefusesGenerationsLockCapability`, `TestGenerationsGuardArmed`, `TestGenerationsFloorIsSticky`, `TestGenerationsAllowsPrevVerb`, `TestGuardExecRecoveryPassesOverPrevBelowGenerations`, `TestGenerationsSwitchHostEnv`

**Interfaces:**
- Produces:

```go
type generationsMode struct {
	Eligible bool // takes generations locks
	Fast     bool // the fast rows
	Single   bool // a fixed box on "single"
}
func generationsModeOf(getenv func(string) string) generationsMode // replaces generationsEligible

// AcquireOptions: take a generations lock over an absent lock only. A lock
// already in generations keeps its format, as now, and so does a plain one.
GenerationsFirstWake bool
// The wake sets:  GenerationsOn = mode.Eligible && !mode.Single
//                 GenerationsFirstWake = mode.Single
// for both acquireHALease and AcquireHAForDuty. Adoption passes neither, as now.

// genfloor.go; the agent calls it once, just before runAgent:
func warnSingleSwitchRemoved(etcDir string, getenv func(string) string, logf func(string, ...any))

version.FeatureReplicaGenerationsSingle1 = "replica-generations-single-1"
// sticky record: /etc/carlos/ha-generations-single-floor, written wherever
// ha-generations-floor is written today, when the switch is single
```

- [ ] **Step 1: Write the failing tests**
  - Mode table: `single` on a fixed box is all three; on a group member, none. `on` and `fast` are unchanged for both.
  - Acquire with `GenerationsFirstWake`: absent → generations lock; plain marker → plain lock; generations marker → generations lock. A first wake that loses its conditional write and then reads a plain marker writes a plain lock. The option survives `AcquireHAForDuty`'s merging, and does nothing on a box that isn't eligible.
  - `hostenv`: `Fetch` and `AssembleGroup` refuse `single` once they have set `BoxReference` to `group`. `Seed` refuses it, since it writes a group's parameters. `Assemble` drops `BoxReference` and can't tell, so it accepts the value and leaves the refusal to `Fetch`. A fixed box's own host.env isn't built by any of them, and nothing refuses it there.
  - A `single` box doesn't publish `refuses-generations-lock-1`. A fixed box on `on` still does.
  - Floor: with `single` set, or its record present, a binary without the new feature is refused on stage, restore, recovery, `generations-allows-prev` and guard-exec. With `on` or `fast`, one with only `replica-generations-1` is still allowed.
  - `warnSingleSwitchRemoved`, with the record present and the switch at anything but `single`, logs `ALERT: storage generations: CARLOS_HA_GENERATIONS is no longer single; instances with head.json cannot start here`. It says nothing on `single`, or without the record.
- [ ] **Step 2:** Run `go test . ./internal/activator ./internal/lease ./internal/host ./internal/hostenv ./internal/version -run 'Generations|OptionA|GuardExec|Version|Features' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** An older build with the generations feature reads `single` as off and refuses every generations lock. That's safe for the data and takes the instances offline, so the floor is there for them.
- [ ] **Step 4:** Same command. Expected: PASS.
- [ ] **Step 5: Commit** `host, activator: let a single box take generations (#2161)`

### Task 3: Prove it, release it, drill it on dev

**Files:**
- Modify: `internal/activator/hagenerations_test.go`, `docs/region-ha-runbook.md`

- [ ] **Step 1: Write the tests,** all on a `single` box. They pass on Task 2's code, so show that each can fail: make the change named, see it fail, put it back.

| Test | What it shows | The change that must fail it |
|---|---|---|
| `TestSingleBoxGenerations` | First wake, rows, clean sleep, wake (`kept local`), rows; then a new agent process over the same disk and store, with the lease still running and the old app proved gone: it wakes at once. Three generations, every row that reached the store | `single` read as `on` |
| `TestSingleBoxLeavesPlainInstancesAlone` | An instance made plain with the switch off, then `single` set: its wake and its sleep make the same lock, `head.json` and files requests as with the switch off (background replication requests left out), and there is no `head.json` | `GenerationsOn` set from `mode.Eligible` alone |
| `TestSingleBoxWithoutThePermission` | A generation with rows, released cleanly, then `FailNext("COPY", 403)`: the wake tries the copy and fails, `head.json` is unchanged, and the release is settled. The next wake serves every row | the copy's error ignored |

- [ ] **Step 2:** Run `go test ./internal/activator -run 'SingleBox' -count=1`. Expected: PASS, and one FAIL for each change in the table.
- [ ] **Step 3: Runbook, through `copy-review`.** What it must say:
  - The `single` value, what it adds to a wake, and that the permission comes before the switch.
  - Every box able to serve the region, and the console, must be at or above `generations_floor`'s release.
  - The switch-on, with releases held (the #421 lock on dev): check that no update is requested or staged and that `/opt/carlos/system/router/journal.json` is absent; check that the guard binary, `carlos` and `carlos.prev` all report the new feature; set the switch and restart the agent; wait for the adopt pass to write `/etc/carlos/ha-generations-single-floor`; then make both checks again before any new HA instance is created there.
  - Never to remove the switch while any instance there has a `head.json`.
- [ ] **Step 4:** Census proposal and approval. Astra reviews the branch's diff. Merge and release on Paul's word. The switch and the permission are off everywhere, so the release changes nothing by itself.
- [ ] **Step 5: Dev drill, on Paul's go and under the #421 lock,** on the one-box UK region with new test instances. Show Paul the permission's plan first. Then set `single`, and check:
  - ten wakes after a clean sleep, timed against ten of a plain HA instance created on the same box before the switch;
  - the app, the agent and the box each killed, with every row that reached the store back;
  - a build without the feature refused at stage. `carlos.prev` stays a good one: its refusal is tested in Task 2 with the real verb over a temporary directory, never on the box;
  - a restore to a moment inside an earlier generation.

  Post the results on #2161. Leave the switch on there for the conversion's own dev work.
