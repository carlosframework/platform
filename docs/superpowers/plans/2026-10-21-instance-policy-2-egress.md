# Instance policy plan 2 of 3: egress allows (#328) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Root writes an operator-granted `IPAddressAllow=` onto each isolated instance's per-host slice, keeps it equal to policy by read-back, and the fleet can see it in force; the console checks fleet addresses at the grant and reports them afterwards.

**Architecture:** One root object, `instancectl.EgressAsserter`, owns the slice's allow: it takes a desired list from a source, validates it with `egressaddr` and the box's own addresses, compares it with `systemctl show`, and writes only on a difference. Before claims the source is the registry column the agent converges (plan 1). With host claims on, egress is deferred (ruling 9): the source is a constant that closes every slice, so root writes no allow and reports `egress: not yet supported under claims`. Root reads no store for egress at all. Every start path calls the asserter, a 30 s loop and a `POST /egress` nudge re-assert it, and `GET /egress` reports it to the agent, which carries it in the status snapshot. Boxes publish their addresses in the edges file; the console checks a grant against them and re-checks on a `control/edges` generation change and on the change index's 30-minute backstop, never on its own timer (ruling 11).

**Tech Stack:** Go (`net/netip`, `os/exec` systemctl), systemd cgroup BPF firewall, cgroup v2, the deployment store (`release.Store`) and its change index (`release.ChangeWatch`, `release.ETagLister`).

**Spec:** `docs/superpowers/specs/2026-10-21-instance-sizes-and-egress-design.md` (rev 9, approved). Brief: `docs/superpowers/plans/2026-10-21-instance-policy-PLAN-BRIEF.md`. Read §0 (rulings 9 to 11 first), §3a, §4, §9 and §11 before any task. Passages marked "[Deferred by ruling 9]" are not in this build.

## Global Constraints

- Go; module `github.com/carlosframework/platform`. Leave `GOCACHE` at its default. Scratch under `$TMPDIR`. Socket tests (every `internal/instancectl` test that uses `serveOnSocket`): `TMPDIR=/tmp/g`.
- Local tests are targeted: only touched packages, with `-run`. Never `make test`, never the whole console or host suite locally. CI runs the full gate (`.amadan/test-gate.sh`). Exception: the `rootrunner` tests run on the root runner.
- Parallel tests: new tests in `internal/host`, `internal/console` call `t.Parallel()` unless they set env, cwd, umask, log output or package vars, reach `edge.SecureUnixListen`, or listen on TCP. No test depends on another having run. A new console or root test slower than a few seconds refreshes `.amadan/test-weights.tsv` with `.amadan/test-weights.sh`.
- Cross-compile: CI builds darwin and windows. Anything reading cgroupfs or procfs in `internal/instancectl` or `internal/host` that is not already portable gets `//go:build linux` and a `!linux` stub.
- Privileged tests: `//go:build linux && rootrunner`, run with `~/.cache/tmp/claude-1001/own/after236/root-runner.py --worktree <worktree> --pkg ./internal/host --run '<regex>'` with the sandbox off; obey `root-runner-contract.md` beside the script (no network beyond IMDS unless the test says so; clean up every unit, slice drop-in, interface and file it made). List each under "Root-runner acceptance: pending" in the task report.
- Production-wired witnesses: root and claim behaviour is tested through the real control service, installed templates and wiring, never sleeps or stand-in units, except where a task says a fake `Systemctl` is the unit-level test.
- Nothing from a request reaches systemctl as a string (`server.go:30-35`). `POST /egress` carries only a host, validated by `provision.ValidHostShape`; every address root writes comes from the source.
- Nothing is on by default: with no policy object (and no `egress_allow` column value), root writes nothing, and every unit, slice and probe property is byte-identical to main. Root writes only when read-back differs from desired.
- Consume plan 1 only by the names the brief and plan 1's "Interfaces produced" pin: `apppolicy.{Policy,OpenKey,PutIfMatch,Lifetime}`, `egressaddr.{Parse,Allowed,FenceDeny}`, `registry.Route.EgressAllow`, `registry.Route.PolicyExpiresAt` (brief, Astra plan R1-3), `provision.PolicyReadStates`, the door `PUT /api/cli/apps/{account}/{app}/policy`, its `checkEgressGrant(ctx, acct, app, old, next []string) (notChecked []string, status int, msg string)` stub and its `not_checked` reply field, the console's `AppPolicyRowsContext` and `policyHeld` (plan 1 Tasks 8, 9).
- **Claims (ruling 9):** with host claims on, root writes no allow: every assert's desired list is empty, so an allow found on a slice is reset, and the host reports `under_claims` (shown as `egress: not yet supported under claims`). No root code reads the store, verifies a policy, keeps a revision floor or reads an app's `app_id`. Task 6 proves it through the real claim wiring.
- **Request budget (spec §3a, ruling 11):** root reads no store for egress; the agent's nudge and status probe read none; `addrs` rides the edges file's gated write. The console's grant check reads `control/edges/` only on a grant; its report runs on a `control/edges` generation change and on the backstop (at most 48 a day), lists `control/edges/` with ETags, GETs only changed files and reads the live allows from its own table. Steady state with nothing changing, per console per day: at most 48 LISTs and 0 GETs added by this plan. Tasks 8 and 10 pin it with counting-store tests that fail on any increase.
- **Census (#369):** Task 16 uses `make census-card`, a CLAIMS file, `make census-propose NAME=<branch> CLAIMS=<file>` and the card shown to Paul; the chain manifest loads the overlay after `ci-speed-activator`, `securelisten-337` and plan 1's overlay.
- User-facing strings (CLI output, door error messages, alert text, report words) are drafts until Task 17's copy review. Plain English, no em dashes. Internal error fragments and JSON keys are not copy.
- No tenant names: `shop-a.example.com`, `10.0.5.20`, `fd00:5::20`.
- Commit per task, ending with `Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>`.
- Plan 3 (sizes) is built after this plan and touches the same start paths (`handleStart` for run and sidecar, `handleSeed`, `startGen`, `handleCmd`, `ClaimUnits.start`). Plan 2's egress call sits **immediately after the tier step and before `systemctl start`** in each. Plan 3 leaves those bodies and this call alone. In the same files it changes `parseRequest`'s tier check, `sliceTier`'s implementation (identical output), `claimTier`, `removeGenFiles`, two routes beside `/egress` in `Handler`, and one line in `startGen` (a control-drop-in removal before `writeGenDropIn`, above the tier block and this call). Plan 3's `mem_total_mib` edges field sits beside `addrs` in the write gate (Task 8). Plan 3's `SIZE` column goes before `EGRESS` (`BOX  HOST  LAYOUT  SIZE  EGRESS  REASON`, Task 12).
- Sidecar members (`Kind "sidecar"` rows) get no policy (plan 1) and any such row makes the box not wholly nested (Task 5), spec §4.3 rev 8.

## Review Focus

1. **systemd's read-back form differs from what root wrote** (order, `/32` dropped, v6 compressed differently). Expected: no rewrite churn every 30 s. Test: `TestEgressReadBackFormsAreOneSet` (Task 2).
2. **Host claims switched on for a box whose slices already hold allows** (granted while it ran pre-claim). Expected: the first assert or sweep under claims resets every one, nothing is written on a slice that holds nothing, and each host whose row still carries an allow shows `egress: not yet supported under claims`. Tests: `TestEgressUnderClaimsResetsAHeldAllow` (Task 2), `TestClaimEgressIsClosedThroughTheClaimWiring` (Task 6).
3. **A populated slice whose host root cannot name** (a long host's hashed instance id after a restart, before the registry seed). Expected: its allow is reset, never left open on a guess. Test: `TestEgressSweepResetsAnUnattributableSlice` (Task 4).
4. **An operator removes one address while another already granted is now a fleet box's.** Expected: the revoke goes through; only added addresses are checked. Test: `TestEgressGrantChecksOnlyAddedAddresses` (Task 9).
5. **A box with no non-loopback address, and a box whose procfs read fails.** Expected: `"addrs": []` for the first, `"addrs": null` (treated as lacking, grants refused naming it) for the second. Test: `TestEdgesFileAddrsEmptyAndUnreadable` (Task 8).

---

## File structure

| File | Responsibility |
|---|---|
| `internal/host/egress_kernel_rootrunner_linux_test.go` (new) | Task 1: the kernel proof. |
| `internal/instancectl/egress.go` (new) | `EgressAsserter`: desired, validate, read back, write, report, sweep, loop. |
| `internal/instancectl/egress_cgroup_linux.go` / `egress_cgroup_other.go` (new) | Listing populated per-host slices (linux), stub elsewhere. |
| `internal/instancectl/egress_test.go` (new) | Unit tests with `fakeCtl`. |
| `internal/instancectl/server.go`, `gen.go`, `cmd.go`, `claimunit.go`, `client.go` | Start-path calls, routes, client verbs. |
| `internal/instancectl/localaddrs.go` | Export the box address reader for the agent. |
| `internal/host/egress_source.go` (new) | The pre-claim source, the under-claims source, the wholly-nested rail. |
| `internal/host/egress_claim_wiring.go` (new) | The asserter in the claim branch's runtime resources, before the assembly. |
| `internal/host/egress_nudge.go` (new) | Agent: `POST /egress` after a column change. |
| `internal/host/edgesfile.go`, `internal/edgesfile/addrs.go` (new) | `addrs` publication and the console's readers (full, and ETag-cached). |
| `internal/console/egressfleet.go` (new) | Grant-time check, the gated report, alert, conflict set. |
| `internal/status/snapshot.go`, `internal/host/agent.go` | Per-host egress in the box snapshot. |
| `internal/console/apistatuslayout.go`, `apiinstances.go`, `status_instances.go`, `instances_cli.go`, `apimode.go` | Display. |

---

### Task 1: Kernel proof (spec §4.3), before anything is built on it

**Files:**
- Create: `internal/host/egress_kernel_rootrunner_linux_test.go`
- Reuse: `plan14InstalledTenant` (`internal/host/plan14_installed_launch_root_linux_test.go:34-78`, the `?dial=` payload) and its dispatch in `TestMain` (`internal/host/plan14_generation_registry_root_linux_test.go:18-73`, argv `plan14-tenant`).

**Interfaces:**
- Produces: a recorded verdict, `revoke live: yes|no`, `open live: yes|no`, `combines with parent: yes|no`, `slice show is own entries only: yes|no`, in the task report and as a comment at the top of `internal/instancectl/egress.go` when Task 2 creates it. Tasks 2 to 4 branch on it as stated in Step 6.

- [ ] **Step 1: Write `TestRootEgressKernelProof`** (`//go:build linux && rootrunner`). It fails rather than skips without root, systemd as PID 1 or cgroup v2. Setup, all removed in `t.Cleanup`:
  - a dummy link `carlos-egr0` holding `10.0.5.20/32`, `10.0.5.21/32` and `fd00:5::20/128 nodad`; a TCP listener in the test process on each of `10.0.5.20:0`, `10.0.5.21:0` and `[fd00:5::20]:0`. The test reaches no other network (say so in its doc comment, per the contract).
  - the deny line read from the embedded template: the `IPAddressDeny=` line of `unitsFS` `units/carlos-instance@.service`.
  - `host := "egress-proof.example.com"`, `slice := instancectl.SliceName(host)`.
  - `systemctl set-property --runtime carlos-instances.slice IPAddressAllow=10.0.5.21/32` (the resolver allow's stand-in).
- [ ] **Step 2: Assertions, in order** (each reachability check is the tenant's `GET /?dial=<addr>`: 204 reachable, 403 not):
  1. `set-property --runtime <slice> IPAddressAllow=` then `IPAddressAllow=10.0.5.20/32 fd00:5::20/128` **before** the child exists; then `systemd-run --unit=carlos-egress-proof-a --slice=<slice> -p IPAddressDeny=<template list> -E PLAN14_TENANT_SOCKET=<scratch>/a.sock <exe> plan14-tenant`, where `exe` is the test binary's absolute path from `os.Executable()` (the precedent at `internal/host/plan14_installed_launch_root_linux_test.go:207`; `/proc/self/exe` would resolve in systemd's context, not the test's, Astra plan R1-7), and `systemctl show -p ExecStart --value carlos-egress-proof-a` names `exe`. `10.0.5.20`, `fd00:5::20` and `10.0.5.21` are reachable (written before start: the start-path order).
  2. `set-property --runtime <slice> IPAddressAllow=` (reset only) while the child runs: `10.0.5.20` and `fd00:5::20` become unreachable within 2 s (poll every 100 ms; **revoke live**); `10.0.5.21` stays reachable (**combines, not replaces**).
  3. Write `IPAddressAllow=` then `IPAddressAllow=10.0.5.20/32` again while it runs: reachable within 2 s (**open live**).
  4. `systemctl show -p IPAddressAllow --value carlos-egress-proof-a` equals its value before step 1 (the unit's own list is untouched, so `claimEffectiveUnit`, `internal/host/claimunit_effective.go:142-161`, which reads the unit's own property, is not tripped).
  5. `systemctl show -p IPAddressAllow --value <slice>` parses to exactly `{10.0.5.20/32}` (**own entries only**, the parent's `10.0.5.21` is not listed). Log the raw string so Task 2 pins its form.
  6. Isolation at the kernel: a second transient unit in `instancectl.SliceName("other-app.example.com")` and a third directly in `carlos-instances.slice` (the probe's place), both with the same deny and the same `<exe> plan14-tenant`, cannot reach `10.0.5.20` while step 3's allow is in force, and can reach `10.0.5.21`.
- [ ] **Step 3: Cross-compile locally to prove it builds**

Run: `GOOS=linux GOARCH=arm64 go test -c -tags rootrunner -o $TMPDIR/egress-kernel.test ./internal/host && rm $TMPDIR/egress-kernel.test`
Expected: builds.

- [ ] **Step 4: Run on the root runner** (sandbox off)

Run: `~/.cache/tmp/claude-1001/own/after236/root-runner.py --worktree <worktree> --pkg ./internal/host --run '^TestRootEgressKernelProof$'`
Expected: PASS, with the run id recorded in the task report.

- [ ] **Step 5: Record the verdict** as the comment Task 2 places in `egress.go`.
- [ ] **Step 6: What later tasks do on each answer** (decided now, so no task waits on a re-plan):
  - Revoke **not** live: Task 2's `Assert`, after any write that removes an address the slice held, runs `systemctl stop <slice>` (stopping every unit in it; the activator wakes the host again on the next request under the new list), logs it, and reports `State: "failing"` with `Detail: "restarted to close <addr>"` until the next read-back. Task 13's revoke witness then asserts the instance was stopped and the address is unreachable after its next wake.
  - Open **not** live: a grant takes effect at the next start; `Assert` reports `State: "pending"` for a host whose slice is populated and whose held list lacks a desired address after a successful write. Add `"pending"` to Task 2's states and to Task 17's copy.
  - Does **not** combine (the slice allow replaces the parent's): stop. The design is unsound on this systemd; report to the controller before Task 2.
  - Slice `show` lists inherited entries: Task 2's read-back subtracts `InstancesSlice`'s own read-back before comparing.
- [ ] **Step 7: Commit** `git add internal/host/egress_kernel_rootrunner_linux_test.go` with message `egress: kernel proof that a slice allow opens, closes and combines live (#328)`.

---

### Task 2: The root asserter (validation, read-back, write, report)

**Files:**
- Create: `internal/instancectl/egress.go`, `internal/instancectl/egress_test.go`
- Modify: `internal/instancectl/localaddrs.go:120-127` (keep `isLocal`; add the exported reader below)

**Interfaces:**
- Consumes: `egressaddr.Parse(string) (netip.Addr, error)`, `egressaddr.Allowed(netip.Addr) error` (plan 1); `isLocal` (`localaddrs.go:120`); `SliceName` (`names.go:109`); `parseShow` (`server.go:537`).
- Produces (later tasks use exactly these):

```go
// EgressPolicy is one host's desired allow as a source reads it. Root
// validates every entry; a source never pre-filters.
type EgressPolicy struct {
	Allow  []string // entries as stored (the registry column split on spaces)
	Closed string   // non-empty: write no allow; becomes the report's State
	Detail string   // why, when Closed is set; becomes the report's Detail (Astra plan R2-4)
}
// EgressSource reads one host's policy. A non-nil error means "could not read
// it now": the asserter keeps the last policy it read for that host, and with
// none cached it closes the slice (Task 2 Step 3).
type EgressSource func(ctx context.Context, host string) (EgressPolicy, error)

const (
	EgressFailing     = "failing"      // desired and held differ after a write
	EgressUnreadable  = "unreadable"   // the source could not be read, or the policy was malformed
	EgressExpired     = "expired"      // the recorded expiry has passed (plan 1's policy_expires_at)
	EgressNotNested   = "not_nested"   // pre-claim box not wholly nested
	EgressUnderClaims = "under_claims" // host claims on: egress deferred (ruling 9), no allow written
)

// EgressReport is one host's read-back (spec §4.4).
type EgressReport struct {
	Allowed []string `json:"allowed,omitempty"` // what the slice holds, as bare addresses, sorted
	Refused []string `json:"refused,omitempty"` // "<entry>: <reason>"
	State   string   `json:"state,omitempty"`   // "" when held == desired and the policy was read
	Detail  string   `json:"detail,omitempty"`
}

type EgressAsserter struct {
	Systemctl  func(context.Context, ...string) (string, error)
	Source     EgressSource
	LocalAddrs func() ([]netip.Prefix, error)
	CgroupRoot string                   // Task 4's sweep
	Hosts      func() ([]string, error) // Task 4: names for slices at start
	Logf       func(string, ...any)
	// unexported: mu, last map[host]EgressPolicy,
	// reports map[host]EgressReport, names map[iid]host
}
func (e *EgressAsserter) Assert(ctx context.Context, host string) error // start paths, POST /egress and Sweep
func (e *EgressAsserter) Reports() map[string]EgressReport // a copy
func LocalAddresses() ([]netip.Prefix, error) // localPrefixes(fibTriePath, ifInet6Path)
```

A nil `*EgressAsserter` is valid: `Assert` returns nil and does nothing, `Reports` returns nil. That is how `Run` (no host wiring) and every existing test stay byte-identical.

- [ ] **Step 1: Write the failing tests** in `egress_test.go` (fake `Systemctl` recording calls, as `fakeCtl` in `server_test.go:20-90`; a `show -p IPAddressAllow --value <slice>` answer the fake updates when it sees a `set-property` on that slice):
  - `TestEgressNoPolicyWritesNothing`: source returns `EgressPolicy{}`, slice shows `""`; the only call is the `show`; report is `{}`.
  - `TestEgressWritesResetThenList`: source `Allow: {"fd00:5::20", "10.0.5.20", "10.0.5.20"}`; calls are `set-property --runtime carlos-instances-shop-a.example.com.slice IPAddressAllow= IPAddressAllow=10.0.5.20/32 fd00:5::20/128` (one invocation, reset first, as `allowResolvers` at `hardening.go:254-257`); report `Allowed: ["10.0.5.20", "fd00:5::20"]`.
  - `TestEgressRefusesEachBadEntryWithItsReason`: `Allow: {"10.0.5.20", "127.0.0.1", "8.8.8.8", "10.0.5.20:5432", "::ffff:10.0.5.21"}`; written `10.0.5.20/32 10.0.5.21/32` (mapped v4 unmapped to `/32`); `Refused` names `127.0.0.1`, `8.8.8.8`, `10.0.5.20:5432` with `egressaddr`'s reasons.
  - `TestEgressDropsTheBoxsOwnAddress`: `LocalAddrs` returns `10.0.5.20/32`; written only `10.0.5.21/32`; `Refused: ["10.0.5.20: an address of this box (10.0.5.20/32)"]`.
  - `TestEgressClosesWhenTheBoxsAddressesCannotBeRead`: `LocalAddrs` errors; written the reset alone; every entry refused with `this box's addresses could not be read`.
  - `TestEgressMoreThanEightClosesAll`: nine valid entries; reset alone; `State: EgressUnreadable`, `Detail` says more than 8.
  - `TestEgressClosedPolicyResets`: for each of `EgressExpired`, `EgressNotNested`, `EgressUnderClaims`: `Closed` set with `Allow` set and the slice holding `10.0.5.20/32`; reset written; `State` is that word.
  - `TestEgressClosedPolicyCarriesItsDetail` (Astra plan R2-4): `EgressPolicy{Closed: EgressExpired, Detail: "the policy expired at 2026-10-24T00:00:00Z"}` → the report's `State` `expired` and `Detail` that string exactly; a source error `errors.New("registry: locked")` → `Detail` contains `registry: locked`.
  - `TestEgressUnderClaimsResetsAHeldAllow` (Review Focus 2): source answers `EgressPolicy{Closed: EgressUnderClaims}`; a slice holding `10.0.5.20/32` gets the reset alone; a slice holding nothing gets no `set-property` at all (only the `show`); both report `State: under_claims`, no `Allowed`.
  - `TestEgressReadBackFormsAreOneSet` (Review Focus 1): desired `10.0.5.20, fd00:5::20`; show answers `fd00:5:0:0:0:0:0:20/128 10.0.5.20`; no `set-property` call.
  - `TestEgressFailingAfterAWriteThatDoesNotHold`: fake ignores the write; `Assert` returns an error; `State: EgressFailing`; `Allowed` is what show returned.
  - `TestEgressSourceErrorKeepsTheLastPolicy`: first `Assert` with `Allow: {"10.0.5.20"}`, second with a source error; the second writes nothing (held matches the cached policy); `State: EgressUnreadable`, `Allowed: ["10.0.5.20"]`.
  - `TestEgressNoCacheAndSourceErrorCloses`: a fresh asserter (a control-service restart), the source errors, the slice shows `10.0.5.20/32`: the reset is written; `State: EgressUnreadable`; the next `Assert` with a good source writes the allow back.
  - `TestEgressNilAsserterIsANoOp`.
- [ ] **Step 2: Run** `TMPDIR=/tmp/g go test ./internal/instancectl -run 'TestEgress' -count=1`. Expected: FAIL, `EgressAsserter` undefined.
- [ ] **Step 3: Implement** in `egress.go`. `Assert`: read source (error → the cached policy, `State: EgressUnreadable` and `Detail` the error; with no cached policy, want empty: the source is a local file, so a fresh control service that cannot read it closes rather than keeping an allow it cannot vouch for, and reopens on the next good read, within 30 s); `Closed` → want empty, `State` = `Closed`, `Detail` = the policy's `Detail`; else per entry `egressaddr.Parse` then `egressaddr.Allowed` then `isLocal` against `LocalAddrs()`; more than 8 accepted → want empty; want as `a/32` or `a/128`, sorted; read back with `show -p IPAddressAllow --value <slice>`, parse into a set of masked prefixes (bare address = full-length prefix; an unparseable token makes the sets unequal); equal → no write; else one `set-property --runtime <slice> IPAddressAllow= [IPAddressAllow=<want...>]`, read back again, unequal → `EgressFailing` and an error. `Allowed` is the read-back as bare addresses (Task 1 Step 5 decides whether the parent's entries are subtracted). Apply Task 1 Step 6's branches if its verdict requires them. Put Task 1's verdict comment at the top of the file.
- [ ] **Step 4: Run** the Step 2 command. Expected: PASS.
- [ ] **Step 5: Cross-compile** `GOOS=darwin go vet ./internal/instancectl && GOOS=windows go vet ./internal/instancectl`. Expected: clean.
- [ ] **Step 6: Commit** `egress.go`, `egress_test.go`, `localaddrs.go`: `instancectl: the egress asserter (validate, read back, write on difference) (#328)`.

---

### Task 3: Every start path asserts before `systemctl start`

**Files:**
- Modify: `internal/instancectl/server.go` (`Server` struct at 30-153: add `Egress *EgressAsserter`; `handleStart` 461-535, after the tier block at ~503-511; `handleSeed` 574-638, after `setTier` at ~585-588), `gen.go` (`startGen` 120-187, after the tier block at 161-166), `cmd.go` (`handleCmd` 41-115, after the tier block at 84-90), `claimunit.go` (`ClaimUnits` struct 25-37: add `Egress *EgressAsserter`; `start` 136-241, after `sliceTier` at 167-169)
- Test: `internal/instancectl/egress_startpaths_test.go` (new)

**Interfaces:**
- Consumes: `(*EgressAsserter).Assert` (Task 2).
- Produces: `Server.Egress`, `ClaimUnits.Egress` (both `*EgressAsserter`, nil = off).

The populated-slice skips for the tier (sidecar with exe, cmd, gen) stay exactly as they are; the egress assert runs whether or not the tier was skipped. On an `Assert` error the start is refused as a `set-property` failure is today (`502`, body `egress: <err>`; for gen through `fail`, before the start; for the claim path, `start` returns the error before `systemctl start`). The run path's `#292` cancellation check stays after it.

- [ ] **Step 1: Write the failing tests** (fake `Systemctl`; `newServer(t, ctl, func(s *Server){ s.Egress = ... })`, source returning `Allow: {"10.0.5.20"}`): for each of run, sidecar, seed, gen, cmd, `TestEgressAssertedBeforeStart/<role>` asserts the `set-property ... IPAddressAllow=` call comes after the tier call (or its skip) and before `start`; `TestEgressFailureRefusesTheStart/<role>` asserts a fake failing the egress `set-property` yields 502 and no `start` call. `TestClaimUnitStartAssertsEgress` does the same through `ClaimUnits.Start` (fixture as in `claimunit_test.go`). `TestStartTranscriptsUnchangedWithNoPolicy/<role>`: with `Egress` set and an empty source, the transcript equals the transcript with `Egress` nil except for the one `show -p IPAddressAllow` read.
- [ ] **Step 2: Run** `TMPDIR=/tmp/g go test ./internal/instancectl -run 'TestEgressAsserted|TestEgressFailureRefuses|TestClaimUnitStartAssertsEgress|TestStartTranscriptsUnchanged' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement** the five calls and the two fields. Update the `Server` doc comment (`server.go:30-35`) to name the egress allow among root's jobs and keep the request rule.
- [ ] **Step 4: Run** Step 2's command and the existing `TMPDIR=/tmp/g go test ./internal/instancectl -run 'TestStart|TestSeed|TestGen|TestCmd|TestClaimUnit' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `instancectl: assert the egress allow on every start path (#328)`.

---

### Task 4: The 30 s loop, control-service start, `POST /egress` and `GET /egress`

**Files:**
- Modify: `internal/instancectl/egress.go`, `server.go` (`Handler` 306-333; `runWithClaim` 166-222: start the loop beside `go s.diskLoop(ctx)` at 219; `Run`/`RunWithRegistry` 160-164 and `claim.go` `RunWithClaim` take the asserter), `client.go` (new verbs)
- Create: `internal/instancectl/egress_cgroup_linux.go`, `egress_cgroup_other.go`
- Test: `internal/instancectl/egress_test.go`, `client_test.go`

**Interfaces:**
- Produces:

```go
func (e *EgressAsserter) Sweep(ctx context.Context)              // one pass over populated per-host slices
func (e *EgressAsserter) Loop(ctx context.Context, every time.Duration) // Sweep at once, then every `every`
func populatedHostSlices(cgroupRoot string) ([]string, error)    // slice unit names under carlos.slice/carlos-instances.slice with "populated 1"
// routes (not wrapped in claimAwareLegacy: served with claims on too)
//   POST /egress?host=<host>  -> 204, or 502 with the error; 400 on a bad host
//   GET  /egress              -> 200 EgressStatus
type EgressStatus struct { Hosts map[string]EgressReport `json:"hosts"` }
func (c *Client) Egress(ctx context.Context, host string) error
func (c *Client) EgressStatus(ctx context.Context) (EgressStatus, error)
// signatures change (callers only in internal/host/claimstop_run.go):
func RunWithRegistry(args []string, hostApp func(string) (string, string, error), egress *EgressAsserter)
func RunWithClaim(args []string, handler, heldRelease http.Handler, hostApp func(string) (string, string, error), egress *EgressAsserter)
```

Sweep: for each populated slice, name it (`Unescape` of the part between `carlos-instances-` and `.slice` gives the instance id; a name `Assert` or `Hosts` recorded for that id gives the host; an id not starting with `_` is the host itself); then `Assert(ctx, host)`. Neither source reads a store: the pre-claim source reads the local registry file, the under-claims source reads nothing (Task 6), so a sweep costs no request. A slice it cannot name gets `IPAddressAllow=` (reset only, and only when it holds something), logged as `egress: <slice>: no host for this slice; its allow is closed`. `POST /egress` and every start path call `Assert` too. `Loop` seeds names from `Hosts()` once at start (an error is logged, not fatal), sweeps at once, then every `every`; production `every` is 30 s (`DiskEvery`'s value). A host failing three sweeps in a row is logged every sweep while it fails.

- [ ] **Step 1: Write the failing tests:** `TestEgressSweepAssertsEveryPopulatedSlice` (fixture cgroup tree as in `server_test.go`'s `CgroupRoot`; two populated, one `populated 0`; only the two are read back); `TestEgressSweepResetsAnUnattributableSlice` (Review Focus 3: `_shop-a-long...-<hash>` slice, no name known, holds `10.0.5.20/32` → reset alone); `TestEgressRouteAsserts` and `TestEgressRouteRefusesABadHost` (via `newServer`); `TestEgressRoutesServedWithClaimsOn` (`ClaimStop` set: `GET /egress` 200, `POST /start` still 503); `TestClientEgressVerbs` in `client_test.go`.
- [ ] **Step 2: Run** `TMPDIR=/tmp/g go test ./internal/instancectl -run 'TestEgressSweep|TestEgressRoute|TestClientEgress' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**; update `internal/host/claimstop_run.go:36,87` to pass `nil` for now (Tasks 5 and 6 wire them).
- [ ] **Step 4: Run** Step 2's command, then `go build ./... && GOOS=windows go build ./... && GOOS=darwin go build ./...`. Expected: PASS, builds.
- [ ] **Step 5: Commit** `instancectl: re-assert egress every 30 s and on POST /egress; report on GET /egress (#328)`.

---

### Task 5: Pre-claim source and the wholly-nested rail

**Files:**
- Create: `internal/host/egress_source.go`, `internal/host/egress_source_test.go`
- Modify: `internal/host/claimstop_run.go` (`RunInstanceControl` 19-37: build and pass the asserter on the `!hostwrite.Enabled` branch)

**Interfaces:**
- Consumes: `registry.Route.EgressAllow`, `registry.Route.PolicyExpiresAt` (plan 1); `activator.ActivatorManaged`, `activator.Classify`, `activator.LayoutInputs` (`internal/activator/layout.go:63-110`); `layout.JournalPresent` (`internal/layout/journal.go:308`); `openServiceRegistryReadOnly` (as `instanceRegistryHostApp`, `claimstop_run.go:121-140`).
- Produces:

```go
// boxWhollyNested: no row is a sidecar member (IsSidecar, Kind "sidecar":
// outside the layout pass and run flat, spec §4.3 rev 8), and every
// activator.ActivatorManaged row classifies LayoutNested under Classify with
// the layout journal; reason names the first row that fails.
func boxWhollyNested(rows []registry.Route, dataDir string) (ok bool, reason string)
func registryEgressSource(dataDir string, now func() time.Time) instancectl.EgressSource // the registry is a local file: no store read
func registryEgressHosts(dataDir string) func() ([]string, error)
func newEgressAsserter(src instancectl.EgressSource, hosts func() ([]string, error)) *instancectl.EgressAsserter // production Systemctl, LocalAddresses, /sys/fs/cgroup, log.Printf
```

`registryEgressSource` opens the registry read-only per call, lists rows once, applies `boxWhollyNested` (not → `Closed: EgressNotNested`, `Detail` the reason; the source **writes nothing to the registry or the layout tree**), and returns the host's `EgressAllow` split on spaces. No row for the host → `EgressPolicy{}`. A registry open or list error is returned as an error (keep last).

**Expiry** (spec §3, Astra plan R1-3): a row with a non-empty `EgressAllow` whose `PolicyExpiresAt` is `0` or not after `now()` → `Closed: EgressExpired`, `Detail` `the policy expired at <RFC 3339>` (or `no expiry recorded`). The column is the agent's converge of the verified record's `SignedAt + Lifetime` (plan 1 Task 7), so it survives a restart of either service, and an agent that cannot read the store keeps the old allow only until then. The source remembers, per host, the last expiry it returned an allow under; on a registry error, a host whose remembered expiry has passed gets `Closed: EgressExpired` rather than the error (which would keep the last allow).

Spec §4.3 rev 8: a `Kind "sidecar"` row is outside the layout pass (`layoutleg.go:195-200`) and runs flat, so any such row makes the box not wholly nested, whatever `Classify` would say; plan 1 gives sidecar members no policy, so their own columns are empty either way.

- [ ] **Step 1: Write the failing tests:** `TestBoxWhollyNestedTable` (all nested; one flat; one fenced by a journal file in a temp data dir; one foreign; a sidecar member row, which alone makes it false with the reason naming it; an external unflagged socket row, which does not count); `TestRegistryEgressSourceReadsTheColumn` (temp registry via the package's existing registry test helper, row `EgressAllow: "10.0.5.20 fd00:5::20"`, `PolicyExpiresAt` an hour ahead of the injected clock); `TestRegistryEgressSourceClosesOnAMixedBox`; `TestRegistryEgressSourceWritesNothing` (registry file and `layout/` tree byte-identical and mtimes unchanged after a call); `TestRegistryEgressSourceClosesAtTheRecordedExpiry` (expiry ahead → the allow; one second past → `Closed: EgressExpired`; `0` with an allow → `EgressExpired`; a fresh source over the same registry, as after a restart, with the clock past → `EgressExpired`; an allowed read, then the registry made unreadable and the clock moved past the expiry → `EgressExpired`, not an error); `TestPreClaimAllowClosesWhenAStoreOutageOutlastsTheRecord` (production-wired: plan 1's `provision.Reconcile` over a `DirStore` converges a record signed with a test key into a temp registry; the store wrapper then fails every policy read transiently; the clock moves past `SignedAt + apppolicy.Lifetime`; `registryEgressSource` over that registry → `Closed: EgressExpired`).
- [ ] **Step 2: Run** `go test ./internal/host -run 'TestBoxWhollyNested|TestRegistryEgressSource|TestPreClaimAllowCloses' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement**, and in `RunInstanceControl` pass `newEgressAsserter(registryEgressSource(dataDir(), time.Now), registryEgressHosts(dataDir()))` to `RunWithRegistry`.
- [ ] **Step 4: Run** Step 2's command. Expected: PASS.
- [ ] **Step 5: Commit** `host: the pre-claim egress source and the wholly-nested rail (#328)`.

---

### Task 6: Under claims, no allow (ruling 9), through the real claim wiring

**Files:**
- Modify: `internal/host/egress_source.go` (`claimsEgressSource`, `claimsEgressAsserter`), `egress_source_test.go`
- Modify: `internal/host/claimstop_run.go` (claims branch 38-88: the asserter goes into the `ClaimRuntimeResources` value before `withClaimRuntimeResources`, and to `RunWithClaim`), `claimconstruction.go:40-45` (`ClaimRuntimeResources` gains `Egress *instancectl.EgressAsserter`), `claimunit_production.go:34-...` (`bindProductionClaimUnits`: set `base.Egress` from the runtime resources before `base` is wrapped)
- Create: `internal/host/egress_claim_wiring_test.go`

**Interfaces:**
- Consumes: `newEgressAsserter`, `registryEgressHosts` (Task 5); `withClaimRuntimeResources(ctx, r ClaimRuntimeResources)` (`claimconstruction.go:114`), `ensureProductionClaimAssembly`, `bindProductionClaimUnits`; `RunWithClaim` (Task 4).
- Produces:

```go
const claimsEgressDetail = "not yet supported under claims" // REASON renders it as "egress: not yet supported under claims"
// claimsEgressSource answers every host EgressPolicy{Closed: instancectl.EgressUnderClaims,
// Detail: claimsEgressDetail}. It reads nothing: no store, no registry column, no file the agent writes.
func claimsEgressSource() instancectl.EgressSource
// claimsEgressAsserter is newEgressAsserter(claimsEgressSource(), hosts).
func claimsEgressAsserter(hosts func() ([]string, error)) *instancectl.EgressAsserter
```

Rules (spec §0 ruling 9; §3 and §4.3 passages marked deferred are not built):
- `RunInstanceControl`'s claims branch sets `r.Egress = claimsEgressAsserter(registryEgressHosts(dataDir()))` on the `ClaimRuntimeResources` it already builds, before `withClaimRuntimeResources` and so before `ensureProductionClaimAssembly`, `NewProductionRootClaimStop`, `WithProductionClaimLaunch` and `activateClaimRoot` (the order Astra plan R1-5 asked for; the source is constant from construction, so there is no placeholder and no `SetSource`). It passes the same asserter to `RunWithClaim`, which runs its `Loop`. The registry is read only to name slices; its `egress_allow` column is never read under claims.
- Every assert's desired list is empty. A slice holding an allow (a box switched to claims with allows granted before) is reset at its first start path, sweep or `POST /egress`; a slice holding nothing is never written, so a box with no policy is byte-identical. Every report is `State: under_claims`, `Detail: claimsEgressDetail`; Task 11's probe publishes it only for hosts whose row carries an allow.
- Root under claims reads no store for egress and verifies nothing. The claim-mode source (root reading and verifying the signed policy, a revision floor, an authenticated incarnation, durable verified state across restarts) is the follow-up thread ruling 9 names. This plan leaves no seam for it beyond `EgressSource`.

- [ ] **Step 1: Write the failing tests**

`egress_source_test.go`:
  - `TestClaimsEgressSourceClosesEveryHost`: any host → `Closed: under_claims`, `Detail` exactly `claimsEgressDetail`; called 100 times with a counting store and registry beside it, neither is touched (the source takes neither).

`egress_claim_wiring_test.go`:
  - `TestClaimEgressIsInTheRuntimeResourcesBeforeTheAssembly`: the claims branch's construction up to `bindProductionClaimUnits`, with an assembly stub that records `ClaimRuntimeResources.Egress` when it is opened: non-nil, and the same pointer `bindProductionClaimUnits` puts in `ClaimUnits.Egress` and the branch hands to `RunWithClaim`.
  - `TestClaimEgressIsClosedThroughTheClaimWiring` (Review Focus 2; production wiring with a fake `Systemctl` only): a registry row for `shop-a.example.com` carrying `EgressAllow: "10.0.5.20"` and a `PolicyExpiresAt` an hour ahead, a signed policy object granting `10.0.5.20` in the claims store (wrapped in a counting store), the slice showing `10.0.5.20/32`. `ClaimUnits.Start` for the host through the bound units: the only egress write is the reset `set-property --runtime <slice> IPAddressAllow=`, before `systemctl start`; `GET /egress` through `RunWithClaim`'s handler reports `under_claims` with `claimsEgressDetail`; the counting store saw no request under `control/app-policy/`. A second start with the slice now empty makes no `set-property` for egress.
- [ ] **Step 2: Run** `go test ./internal/host -run 'TestClaimsEgressSource|TestClaimEgress' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Comment on `claimsEgressSource`: ruling 9, why nothing is read (the agent is treated as compromised under claims, and the store-reading source is deferred), and that this reset is what closes allows granted before claims were switched on.
- [ ] **Step 4: Run** Step 2's command and `go test ./internal/host -run 'TestClaimUnit|TestBindProductionClaimUnits' -count=1`. Expected: PASS. Cross-compile: `GOOS=darwin go build ./internal/host && GOOS=windows go build ./internal/host`.
- [ ] **Step 5: Commit** `host: under claims root writes no egress allow and says so (#328)`.

---

### Task 7: The agent's prompt `POST /egress`

**Files:**
- Create: `internal/host/egress_nudge.go`, `egress_nudge_test.go`
- Modify: `internal/host/agent.go:455` (start the loop where `eb.Control` is set)

**Interfaces:**
- Consumes: `(*instancectl.Client).Egress` (Task 4); `(*registry.Registry).SnapshotFingerprint`, `List`.
- Produces: `func egressNudgeLoop(ctx context.Context, reg *registry.Registry, c interface{ Egress(context.Context, string) error })` and its testable step `func (n *egressNudger) pass(ctx context.Context, rows []registry.Route)`.

Polls `reg.SnapshotFingerprint()` every `edgesFileWatchInterval` (2 s); `Fingerprint()` would never move, because plan 1 keeps both policy columns out of it and in `snapshotWhenSetCols`. On a change lists rows and calls `Egress(host)` for each row whose `EgressAllow` differs from the value it last nudged (a host first seen with a non-empty value counts as changed). A failed call is logged (throttled as `edgesFileLoop` does) and retried on the next change or pass. This is promptness only: root's own loop is the guarantee, so the agent's crash loses nothing.

- [ ] **Step 1: Failing tests:** `TestEgressNudgeOnlyChangedHosts`, `TestEgressNudgeRevokeToEmpty`, `TestEgressNudgeRetriesAfterAFailure`.
- [ ] **Step 2: Run** `go test ./internal/host -run 'TestEgressNudge' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command. Expected: PASS.
- [ ] **Step 5: Commit** `host: the agent nudges root after an egress column changes (#328)`.

---

### Task 8: Each box publishes `addrs` in its edges file, inside the write gate

**Files:**
- Modify: `internal/host/edgesfile.go` (`edgesFile` 229-359: add `Addrs`; `edgesFileWriteClaims` 420-702: fill it before `gateCopy` at ~678), `internal/edgesfile/edgesfile.go` (reader `File` 68-75: add `Addrs`)
- Create: `internal/edgesfile/addrs.go`, `addrs_test.go`
- Test: `internal/host/edgesfile_test.go`

**Interfaces:**
- Consumes: `instancectl.LocalAddresses` (Task 2).
- Produces:

```go
// internal/host: writer field, never omitted. nil marshals "null" (the read failed),
// an empty non-nil slice "[]" (nothing to publish).
Addrs []string `json:"addrs"`
func boxAddrs(read func() ([]netip.Prefix, error)) []string // non-loopback LOCAL entries; /32 and /128 as bare addresses, wider prefixes as CIDR; sorted

// internal/edgesfile
type AddrInventory struct {
	Boxes      map[string][]netip.Prefix // box -> published addrs (bare address = full-length prefix)
	Unreadable []string                  // keys that could not be read or parsed
	Missing    []string                  // boxes whose file has no addrs (absent or null: an older box, or a failed read)
}
func ReadAddrs(ctx context.Context, s release.Store) (AddrInventory, error) // error: the listing failed (the grant check, Task 9)
func (inv AddrInventory) Holder(a netip.Addr) (box string, ok bool)
// AddrCache keeps each edges file's ETag and parsed addrs between reads.
type AddrCache struct { /* unexported: etag and entry per key */ }
// ReadAddrsCached is ReadAddrs for the report (Task 10, spec §3a): one
// ListETags of control/edges/, a Get only for a key that is new or whose ETag
// changed, cached entries dropped for keys no longer listed. A store that is
// not a release.ETagLister falls back to ReadAddrs, reading every file.
func ReadAddrsCached(ctx context.Context, s release.Store, c *AddrCache) (AddrInventory, error)
```

`addrs` is in `f` before `gateCopy` is marshalled, so an address change rewrites the file on the next due pass, and an unchanged one writes nothing (no added request: spec §3a). Bucketless fleet boxes (`edgesFileLoop` skips them, `edgesfile.go:802-807`) publish nothing; Task 9 names them. Plan 3's `mem_total_mib` field goes beside this one in the gate.

- [ ] **Step 1: Failing tests:** `TestEdgesFileAddrsInTheGate` (same routes, different `boxAddrs` → a second write); `TestEdgesFileAddrsEmptyAndUnreadable` (Review Focus 5); `TestBoxAddrsDropsLoopback` (fib_trie fixture from `hardening_test.go:228-292`'s style: `127.0.0.0/8`, `127.0.0.1/32`, `10.0.1.5/32`, `::1/128`, `fe80::1/128` → `["10.0.1.5", "fe80::1"]`); `TestReadAddrsInventory` (one file with addrs, one without, one null, one unreadable, one unversioned); `TestReadAddrsHolderMatchesPrefixes`; `TestReadAddrsCachedGetsOnlyChangedFiles` (three files; a counting store forwarding `ETagLister`: first read 1 ListETags + 3 Gets; unchanged 1 ListETags + 0 Gets; one file rewritten 1 + 1; one deleted, its box gone from the inventory; a store hiding `ETagLister` reads all three every time); and the box-side budget, `TestEdgesFileAddrsAddNoRequests` (a counting store under the edges write pass: 288 passes with constant routes and constant `boxAddrs` make exactly the requests the same passes make with the `Addrs` field left nil-and-unchanged, so the field adds none; a changed address adds exactly one Put).
- [ ] **Step 2: Run** `go test ./internal/edgesfile -run 'TestReadAddrs' -count=1 && go test ./internal/host -run 'TestEdgesFileAddrs|TestBoxAddrs' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's commands and `go test ./internal/host -run 'TestEdgesFile' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `edges: each box publishes its addresses as addrs, inside the write gate (#328)`.

---

### Task 9: The grant-time fleet check fills `not_checked`

**Files:**
- Create: `internal/console/egressfleet.go`, `egressfleet_test.go`
- Modify: `internal/console/apipolicy.go` (plan 1): fill the body of plan 1's stub `checkEgressGrant(ctx, acct, app, old, next []string) (notChecked []string, status int, msg string)`. The door already calls it after its validation and before its audit and write, whenever the request carries `egress_allow`.

**Interfaces:**
- Consumes: `edgesfile.ReadAddrs`, `AddrInventory.Holder` (Task 8); `s.systemBoxes(ctx, false)` (`apisystemupdate.go:269`); `status.BoxStale`; `doorRefusal` (`domainattach.go:74`).
- Produces:

```go
// egressGrantCheck checks the addresses a grant adds (new minus old) against
// every readable edges file, whatever its age. notChecked: labels of
// non-stale boxes in systemBoxes that publish no edges file.
func (s *Server) egressGrantCheck(ctx context.Context, added []netip.Addr) (notChecked []string, ref *doorRefusal)
```

`checkEgressGrant` parses `next` minus `old` into `added` and calls `egressGrantCheck`; a non-nil `ref` becomes `ref.Status, ref.Msg`, else `notChecked, 0, ""`. Refusals (draft copy, Task 17): an added address a box lists → 409 `10.0.5.20 is an address of box <box>. An egress allow cannot open a box of this fleet.`; any listed file unreadable → 503 `Box <box>'s address list could not be read. Try again in a minute.`; any box `Missing` → 409 `Box <box> does not publish its addresses yet. Upgrade it before granting an egress allow.`; listing failed → 503. Only additions are checked, so a revoke always goes through (decision, spec silent). The door's reply sets `not_checked` to `notChecked` (empty list, not null, when none).

- [ ] **Step 1: Failing tests** (`t.Parallel()`; memory store with edges files and status boxes): `TestEgressGrantRefusesAFleetAddress` (including one listed only in an old edges file whose status is stale), `TestEgressGrantRefusesWhileAFileIsUnreadable`, `TestEgressGrantRefusesAnOlderBox`, `TestEgressGrantNamesBoxesNotChecked`, `TestEgressGrantChecksOnlyAddedAddresses` (Review Focus 4), and through the door: `TestPolicyDoorReplyCarriesNotChecked`, `TestPolicyDoorWritesNothingWhenTheCheckRefuses` (no audit event, no policy object).
- [ ] **Step 2: Run** `go test ./internal/console -run 'TestEgressGrant|TestPolicyDoorReplyCarriesNotChecked|TestPolicyDoorWritesNothingWhenTheCheckRefuses' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's command. Expected: PASS.
- [ ] **Step 5: Commit** `console: check an egress grant against every box's published addresses (#328)`.

---

### Task 10: The console's report (edges generation, backstop, alert, `!`)

**Files:**
- Modify: `internal/console/egressfleet.go`, `egressfleet_test.go`, `claim_workers.go:5-33` (register `StartEgressReport`), `claim_invariant_fixtures_test.go` (its fixture: `claimNonApp("operator alert mail; writes no store object")`), `cmd/console/main.go:497-635` (`go srv.RunClaimWorker(context.Background(), "StartEgressReport")`)
- Modify: `internal/provision/recordview.go` (`func (v *RecordView) Watch() *release.ChangeWatch`, nil-safe: the watch the view was built over)

**Interfaces:**
- Consumes: plan 1's `s.store.AppPolicyRowsContext` and `s.policyHeld()`, `apppolicy.OpenKey`; `edgesfile.ReadAddrsCached`, `AddrCache`, `AddrInventory.Holder` (Task 8); `s.recordView` (`server.go:1185`, set by `SetRecordView` when `CARLOS_CHANGE_INDEX=read`) and its `Watch()`; `release.ChangeIndexBackstop`; `alerting.Page`, `alerting.LevelWarning`; the `noCapacityAlerts` due/failed pattern (`nocapacity.go:59-95`).
- Produces:

```go
func (s *Server) StartEgressReport(ctx context.Context)
func (s *Server) egressReportDue(now time.Time) bool // reads memory only: the lease state, the watch's last observation, the backstop deadline
func (s *Server) egressReportPass(ctx context.Context) error
func (s *Server) egressConflicts() map[string]string // address -> box, from the last pass; nil before one
var pageEgressConflict = alerting.Page
const egressReportTick = 30 * time.Second // an in-memory check; no store request
const egressAlertEvery = 24 * time.Hour
```

Rules (ruling 11, spec §3a and §4.2):
- `StartEgressReport` returns at once when `s.cfg.Releases` is nil. Every `egressReportTick` it calls `egressReportDue`, which makes no request: a pass is due only while this console is the policy writer (`s.policyHeld()`; a console that is not the writer has nothing current to report), at least one row of `AppPolicyRowsContext` carries a non-empty allow (read from the console's own database, decoded with `OpenKey`; no bucket read), and one of: no pass has run in this holding; `watch.Gen("control/edges")` differs from the generation marked at the last pass (the watch is the record view's, kept current by the run sweep's `Refresh`; the report never polls it itself); or `release.ChangeIndexBackstop + rand.N(release.ChangeIndexBackstop/10)` has passed since the last pass (30 to 33 minutes, at most 48 a day). A nil or unusable watch leaves only the first pass and the backstop. The 15-minute timer of earlier revisions is gone.
- A pass marks the edges generation before it reads, then `ReadAddrsCached(ctx, s.cfg.Releases, &s.egressAddrs)` (one `ListETags`, a `Get` only for a changed file), then checks every live allow against `Holder`. For each allowed address a box holds it raises one alert per (account, app, address) per `egressAlertEvery` per console process, slot given back on a failed send. The allow stays in force. `egressConflicts()` is replaced whole at the end of a pass.
- Draft alert copy (Task 17): subject `Egress allow <addr> is now a fleet box's address`; body `App <app> in account <account> may reach <addr>, and box <box> now holds that address. The allow is still in force. Remove it with carlos apps set <app> --egress-allow, or move the address off the box.`

- [ ] **Step 1: Failing tests** (`t.Parallel()`; the fixture's policy rows written through plan 1's door; a `countingStore` over the fixture's `Releases`, forwarding `ETagLister` and `ConditionalGetter`, counting `List`/`ListETags` and `Get` under `control/edges/` and under `control/app-policy/`; a fake clock driving `egressReportDue` and the pass directly): `TestEgressReportAlertsOnceAndKeepsTheAllow` (an address that a later edges file lists: one page across two passes, policy object unchanged, `egressConflicts()` names it), `TestEgressReportRetriesAFailedSend`, `TestEgressReportRunsOnEdgesGeneration` (a write under `control/edges/` on the index-enabled store, the watch polled: the next tick runs a pass; with the generation unchanged it does not), `TestEgressReportNeedsTheWriterLease` (Task 8's fake leaser refusing: no pass, no request), `TestEgressReportIsQuietWithNoAllows` (rows with no allow: no pass, no request, all day), and the budget:

```go
// The §3a console budget for the report, pinned (ruling 11). Fails on any increase.
func TestEgressReportKeepsTheRequestBudget(t *testing.T) {
	// three boxes' edges files, two live allows; the first pass, then reset the counters;
	// 2880 ticks 30 s apart (one day) with nothing written:
	//   ListETags under control/edges/ <= 48, Get under control/edges/ == 0,
	//   requests under control/app-policy/ == 0, List == 0
	// one edges file rewritten (bumps control/edges): the next tick runs a pass with exactly
	//   1 ListETags and 1 Get
}
```

- [ ] **Step 2: Run** `go test ./internal/console -run 'TestEgressReport|TestClaimConsoleMutationInvariant' -count=1 && go test ./internal/provision -run 'TestRecordView' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.** Comment on `StartEgressReport`: ruling 11 (no timer that reads the store; the tick reads memory), why only the writer reports, why the allows come from the console's table and not the bucket.
- [ ] **Step 4: Run** Step 2's command. Expected: PASS.
- [ ] **Step 5: Commit** `console: re-check egress allows on an edges change and the backstop, and alert (#328)`.

---

### Task 11: Per-host read-back in the box status snapshot

**Files:**
- Modify: `internal/status/snapshot.go` (`Probes` 41-195: `Egress`; `BoxMetrics` 469-637: `Egress`; `CollectBox` 871-1105: the "anything known" condition at ~1043-1048 and the copy at ~1078), `internal/host/agent.go:3793-3870` (status tick)
- Create: `internal/host/egress_status.go`, test in `internal/status/snapshot_test.go` and `internal/host/egress_status_test.go`

**Interfaces:**
- Consumes: `(*instancectl.Client).EgressStatus` (Task 4); `provision.PolicyReadStates()` (plan 1).
- Produces:

```go
// internal/status
type HostEgress struct {
	Allowed []string `json:"allowed,omitempty"`
	Refused []string `json:"refused,omitempty"`
	State   string   `json:"state,omitempty"`
	Detail  string   `json:"detail,omitempty"`
}
// Probes.Egress map[string]HostEgress; BoxMetrics.Egress map[string]HostEgress `json:"egress,omitempty"` (private Metrics, hostname-keyed)
// internal/host
func egressStatusProbe(c interface{ EgressStatus(context.Context) (instancectl.EgressStatus, error) },
	rows []registry.Route, agentStates map[string]string) map[string]status.HostEgress
```

Before claims the agent is the one that verifies the record (plan 1), so root only ever sees an emptied column. `agentStates` is `provision.PolicyReadStates()`: for each instance row whose `<account>/<app>` has an entry and whose root report has no `State`, the probe sets `State` to `unreadable`, `unverifiable` or `expired` (status words mapped from plan 1's `policy unreadable` / `policy unverifiable` / `policy expired`; `unverifiable` is never a root state) so the same `!policy expired` reaches the display either way. The report's `Detail` is copied as root sent it (Task 2, Astra plan R2-4). **Under claims** (ruling 9) root reports `under_claims` for every slice it asserts; the probe publishes that entry only for a host whose row carries a non-empty `EgressAllow`, so an operator who granted an allow sees `egress: not yet supported under claims` and a box with no policy publishes nothing new. The probe asks root with a 5 s timeout; an error leaves the field nil (absent, "not reported", never "none"), logged throttled. A box with no `eb.Control` passes nil. Byte-identical: a box with no hosts reported publishes no `egress` key.

- [ ] **Step 1: Failing tests:** `TestCollectBoxCarriesEgress`, `TestCollectBoxOmitsEmptyEgress`, `TestEgressStatusProbeConvertsAndFailsQuiet`, `TestEgressStatusProbeCarriesTheAgentsPolicyState` (row `ab12/shop`, `agentStates{"ab12/shop": "policy expired"}`, root reports `{}` → `State: "expired"`; root reports `failing` → `failing` kept), `TestEgressStatusProbeCarriesDetail` (root's `Detail` reaches `HostEgress.Detail` unchanged), `TestEgressStatusProbeShowsUnderClaimsOnlyWhereGranted` (root reports `under_claims` for two hosts; the row of one carries `EgressAllow: "10.0.5.20"`: only that host is published, with `State: "under_claims"` and `Detail: "not yet supported under claims"`; with neither row carrying an allow the map is empty and `CollectBox` publishes no `egress` key).
- [ ] **Step 2: Run** `go test ./internal/status -run 'TestCollectBox.*Egress' -count=1 && go test ./internal/host -run 'TestEgressStatusProbe' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's commands. Expected: PASS.
- [ ] **Step 5: Commit** `status: each box reports its instances' egress read-back (#328)`.

---

### Task 12: Display: `status --layout` and `instances list` gain `EGRESS`; `apps show` marks `!`

**Files:**
- Modify: `internal/console/apistatuslayout.go` (`apiStatusLayoutRow` 25-32, `handleAPIStatusLayout` 77-140), `internal/console/apiinstances.go` (record type ~180-200, `boxJoin` 347, `joinBoxes` 596-620, the record build at ~809), `status_instances.go` (`statusLayoutRow` 141-146, `printStatusLayout` 212-281), `instances_cli.go` (`instancesListHeader` 455, `runInstancesList` 558-600), `apimode.go` (`apiInstanceRecord` 3260), plan 1's `internal/console/apipolicy.go` (`policyReply` gains `EgressConflicts []string \`json:"egress_conflicts,omitempty"\``, filled by `handleAPIPolicyGet`) and `apps_policy.go` (`apiAppPolicy` gains the same field; `runAppsShow` marks them; the `apps set --egress-allow` success path prints `appsSetEgressNotChecked` when the reply's `not_checked` is non-empty)
- Test: `status_instances_test.go:67` (heading), `instances_cli_test.go`, `internal/console/apistatuslayout_test.go`, `internal/console/apiinstances_test.go`

**Interfaces:**
- Consumes: `status.BoxMetrics.Egress` (Task 11); `s.egressConflicts()` (Task 10).
- Produces:

```go
// wire, console and CLI (declared on each side, the repo's convention)
type apiEgress struct {
	Allowed   []string `json:"allowed,omitempty"`
	Conflicts []string `json:"conflicts,omitempty"` // allowed addresses a fleet box now holds
	Refused   []string `json:"refused,omitempty"`
	State     string   `json:"state,omitempty"`
	Detail    string   `json:"detail,omitempty"`
}
// apiStatusLayoutRow.Egress, apiInstanceRecord.Egress: *apiEgress `json:"egress,omitempty"`
func egressCell(e *apiEgress) string // root package
```

`egressCell`: nil → `-`; addresses in `Allowed` comma-joined, each in `Conflicts` prefixed `!`; nothing allowed → `-`; then, when `State` is set, ` !<word>` with the word from Task 17's table (`failing`, `policy unreadable`, `policy unverifiable`, `policy expired`, `box not wholly nested`, `not yet supported under claims`); when only `Refused` is set, ` !refused`. `status --layout`'s heading becomes `BOX  HOST  LAYOUT  EGRESS  REASON`; its REASON cell appends `egress: <refused or detail>` when present. `instances list` gains `EGRESS` after `DB`. `apps show` prefixes `!` on configured addresses in `egressConflicts()` (plan 1's GET reply gains `egress_conflicts`, a list of addresses). `apps set --egress-allow` prints, after `appsSetEgressDone`, the draft `appsSetEgressNotChecked` = `Not checked against these boxes, which publish no address list: %s.` with the reply's `not_checked` comma-joined, only when it is non-empty. An old console's answer (no `egress`) shows `-`.

- [ ] **Step 1: Failing tests:** `TestEgressCellTable` (nil, none, two allowed, one conflict, each state, refused only); `TestStatusLayoutShowsEgress` (heading and a row); `TestInstancesListShowsEgress`; `TestAPIStatusLayoutCarriesEgressAndConflicts`; `TestAPIInstancesJoinsEgress` (stale box ignored, as `dbBytes`); `TestAppsShowMarksConflicts`; `TestAppsSetPrintsNotChecked` (reply `not_checked: ["box-c"]` → the line; `[]` → no line).
- [ ] **Step 2: Run** `go test . -run 'TestEgressCell|TestStatusLayout|TestInstancesListShowsEgress|TestAppsShowMarksConflicts|TestAppsSetPrintsNotChecked' -count=1 && go test ./internal/console -run 'TestAPIStatusLayoutCarriesEgress|TestAPIInstancesJoinsEgress' -count=1`. Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run** Step 2's commands and `go test . -run 'TestStatusInstances|TestApprovedCopy' -count=1`. Expected: PASS (the approved-copy pins change only in Task 17).
- [ ] **Step 5: Commit** `cli: EGRESS in status --layout and instances list; apps show marks fleet addresses (#328)`.

---

### Task 13: Production-wired witnesses per start path, and revoke while running

**Files:**
- Create: `internal/host/egress_startpaths_rootrunner_linux_test.go`
- Modify: `internal/host/plan14_installed_launch_root_linux_test.go` (add an `egress:` mode to `plan14InstalledClaimLaunch` 149-...)

**Interfaces:**
- Consumes: everything above (the asserter built with `newEgressAsserter(src, hosts)`, two arguments). Installs templates from `unitsFS` the way `TestRootFilesSeedIsolatedTenant` does (`claimfilesseed_isolated_rootrunner_linux_test.go:100-175`, `/opt/carlos/carlos` = the test binary, `BindsTo=`/`Requires=`/`After=` dropped, cleanup of `/run/systemd/system.control/<slice>.d`), and a target fixture in this task's file, `egressTargetNetns(t) (addrs map[string]string)`. Not Task 1's dummy link: that puts `10.0.5.20` on the box itself, and the production asserter (Task 2's own-address check against `LocalAddresses`) must then refuse it (Astra plan R1-6). The fixture, all removed in `t.Cleanup` (`ip netns del` removes the pair; the contract's "every interface" rule):
  - network namespace `carlos-egr`; veth pair `carlos-egr0` (host) / `carlos-egr1` (in the namespace), both up;
  - host side: `10.0.5.1/32` and `fd00:5::1/128 nodad` on `carlos-egr0`, routes `10.0.5.20/32`, `10.0.5.21/32` (`src 10.0.5.1`) and `fd00:5::20/128` (`src fd00:5::1`) via `dev carlos-egr0`;
  - namespace side: `10.0.5.20/32`, `10.0.5.21/32` and `fd00:5::20/128 nodad` on `carlos-egr1`, routes back to `10.0.5.1/32` and `fd00:5::1/128` via `dev carlos-egr1`, `lo` up;
  - a TCP listener on each target address opened inside the namespace (lock the OS thread, `unix.Setns` into `/run/netns/carlos-egr`, `net.Listen`, `Setns` back, unlock: the listening socket keeps its namespace), served by the test process;
  - before returning, it asserts that `instancectl.LocalAddresses()` holds none of `10.0.5.20`, `10.0.5.21`, `fd00:5::20`, so the asserter's production validation, own-address check included, stays on in every witness below and in Task 14.

- [ ] **Step 1: Write `TestRootEgressStartPathsPreClaim`**: a real `instancectl.Server` with `Egress: newEgressAsserter(registryEgressSource(dir, time.Now), registryEgressHosts(dir))`, served on a scratch unix socket with `PeerOK` accepting the test, `egressTargetNetns(t)`, a temp registry whose nested row for `shop-a.example.com` carries `EgressAllow: "10.0.5.20"` and `PolicyExpiresAt` an hour ahead, and `instancectl.Client` driving each verb: `Start(run)`, `StartGen`, `Seed`, `StartSidecarExe`, `Cmd`. After each, `systemctl show -p IPAddressAllow --value <slice>` is `10.0.5.20/32` and, for the serving roles, the tenant's `?dial=10.0.5.20:<port>` answers 204.
- [ ] **Step 2: Write `TestRootEgressRevokeWhileRunning`**: with the run unit serving, clear the column and `POST /egress`: dial answers 403 within 2 s. Then **regrant**: set the column back to `10.0.5.20` and `POST /egress`; dial answers 204 within 2 s and the slice reads back `10.0.5.20/32` (so the next revoke has something to write, Astra plan R1-11). Then install a `Systemctl` wrapper that fails the next `set-property` on that slice once, clear the column and `POST /egress`: the POST answers 502, the wrapper recorded exactly one failed `set-property`, `GET /egress` reports `failing` with `Allowed: ["10.0.5.20"]`. Then the next `Sweep`: the slice reads back empty, dial answers 403 within 2 s, and the report's `State` is `""`.
- [ ] **Step 3: Write `TestRootEgressMixedBoxWritesNothing`**: add a flat row; `POST /egress`; the slice holds nothing and `GET /egress` says `not_nested`.
- [ ] **Step 4: Add `TestPlan14EgressClaimLaunchRootRunner`** (ruling 9's witness through the real claim launch: `plan14InstalledClaimLaunch(t, "egress:")`, with `egressTargetNetns(t)`): before the launch, the host's slice is given `IPAddressAllow=10.0.5.20/32` by hand (an allow granted before claims were switched on), the registry row carries `EgressAllow: "10.0.5.20"` with an unexpired `PolicyExpiresAt`, and the harness's store holds a policy signed with its release key granting `10.0.5.20`. The control service runs with `claimsEgressAsserter` (Task 6). The claim launch through `ClaimUnits.StartReserved` (and so `claimEffectiveUnit`) succeeds; `systemctl show -p IPAddressAllow --value <slice>` is empty; the tenant's `?dial=10.0.5.20:<port>` answers 403; `GET /egress` reports `under_claims` with `claimsEgressDetail`; `carlos status --layout` would show `egress: not yet supported under claims` in REASON; nothing exists under `/opt/carlos/system/guard/app-policy/`.
- [ ] **Step 5: Cross-compile** `GOOS=linux GOARCH=arm64 go test -c -tags rootrunner -o $TMPDIR/egress-root.test ./internal/host && rm $TMPDIR/egress-root.test`. Expected: builds.
- [ ] **Step 6: Run on the root runner**, sandbox off: `--run '^(TestRootEgressStartPathsPreClaim|TestRootEgressRevokeWhileRunning|TestRootEgressMixedBoxWritesNothing|TestPlan14EgressClaimLaunchRootRunner)$'`. Expected: PASS; run id in the report.
- [ ] **Step 7: Commit** `host: production-wired egress witnesses for every start path, a live revoke and the claim launch (#328)`.

---

### Task 14: Isolation: another app's instance and the probe cannot reach the allowed address

**Files:**
- Modify: `internal/host/egress_startpaths_rootrunner_linux_test.go`

- [ ] **Step 1: Write `TestRootEgressIsolation`**: the Task 13 server and `egressTargetNetns(t)` with two nested rows on one box, `shop-a.example.com` (app A, `EgressAllow: "10.0.5.20"`, `PolicyExpiresAt` an hour ahead) and `shop-b.example.com` (app B, none), both started through `/start`. A dials `10.0.5.20` (204); B dials it (403); the real probe unit (`carlos-instance-probe.service` from `unitsFS`, started by `Server.RunProbe` with its fixtures) leaves its report `Ready` unchanged, and a transient unit in `carlos-instances.slice` carrying the probe template's `IPAddressDeny=` line dials it (403). `systemctl show -p IPAddressAllow --value carlos-instances.slice` equals the resolver allow only.
- [ ] **Step 2: Cross-compile** as Task 13 Step 5.
- [ ] **Step 3: Run on the root runner** with `--run '^TestRootEgressIsolation$'`. Expected: PASS.
- [ ] **Step 4: Commit** `host: egress isolation witness: other apps and the probe stay fenced (#328)`.

---

### Task 15: The byte-identical proof

**Files:**
- Modify: `internal/host/egress_startpaths_rootrunner_linux_test.go`, `internal/instancectl/egress_startpaths_test.go`

- [ ] **Step 1: Write `TestRootEgressNoPolicyByteIdentical`**: start every role with no column value and with `Egress` nil, then with an empty source; for each, collect `systemctl show` of the unit and the slice (all properties, minus `InvocationID`, timestamps, `MainPID`, `ControlGroupId`, memory and CPU accounting counters) and the file list and bytes of `/run/systemd/system.control/<slice>.d` and `/run/systemd/system.control/carlos-instances.slice.d`; the two runs are equal, and no file named for `IPAddressAllow` exists under the host's slice directory.
- [ ] **Step 2: Extend** `TestStartTranscriptsUnchangedWithNoPolicy` (Task 3) to the claim path and to a 3-sweep `Loop` run: no `set-property` call at all.
- [ ] **Step 3: Run** `TMPDIR=/tmp/g go test ./internal/instancectl -run 'TestStartTranscriptsUnchanged' -count=1` (PASS), cross-compile, then the root runner with `--run '^TestRootEgressNoPolicyByteIdentical$'` (PASS).
- [ ] **Step 4: Commit** `egress: prove nothing changes on an instance with no policy (#328)`.

---

### Task 16: The census, as an approval (#369), with the new root reads as decisions

The flow is AGENTS.md "The census: an approval, not a decision". `NAME` is the branch this plan is built on (`instance-policy-2-egress` unless built elsewhere); the overlay joins `internal/provision/testdata/plan14-root-reads-chain.tsv` after plan 1's, so it loads after `ci-speed-activator`, `securelisten-337` and every chained overlay. `plan14_root_reads_test.go` is not edited by hand.

**Files:**
- Scratch (not committed): `$TMPDIR/census-claims-instance-policy-2.tsv`
- Created by the tool, or by hand for the decision rows: `internal/provision/testdata/plan14-root-reads-instance-policy-2-egress.tsv`, its chain line, `docs/superpowers/notes/census-proposal-instance-policy-2-egress.md`

- [ ] **Step 1: Read the card.** `make census-card`. Expected: `body`/`sites` for the five start-path changes, `ClaimUnits.start`, `claimstop_run.go`'s branches and `bindProductionClaimUnits`; `envelope` for `internal/instancectl`, `internal/host`, `internal/edgesfile`, `internal/status`, `internal/provision` (`RecordView.Watch`); and **decision classes** (`new` or `reads`) for root's new units: `EgressAsserter.Assert`, `Sweep`, `Loop`, `populatedHostSlices` (a cgroupfs read), `Server.handleEgress*`, `registryEgressSource` (root reading the agent-written registry, including `policy_expires_at`), `registryEgressHosts`, `boxWhollyNested` (the registry and `layout.JournalPresent`, pre-claim only), `claimsEgressSource` and `claimsEgressAsserter` (no read at all). Nothing under claims reads the store or writes root state for egress (ruling 9).
- [ ] **Step 2: Write the CLAIMS file** for every approval-class unit (`<file>:<unit><TAB><what changed; no read added, or which>`), and **write the decision rows by hand** in the chained overlays' shape: each new root unit with its executing identity (`carlos-instance-control`), its proposed disposition against main's siblings (`instanceRegistryHostApp`, `allowResolvers`) and the trust argument of spec §4.3 for each registry read (before claims the agent already decides `HostApp`; under claims nothing agent-written is read). The agent's units (user `carlos`): `egressNudgeLoop`, `boxAddrs` (procfs), `egressStatusProbe`.
- [ ] **Step 3: Propose.** `make census-propose NAME=instance-policy-2-egress CLAIMS=$TMPDIR/census-claims-instance-policy-2.tsv`. It refuses while a decision row is unwritten; once the hand rows are in, it writes the rest, the seal and the card, and checks the census is clean. Rows carry `rev3=census-ruling-instance-policy-2-egress`.
- [ ] **Step 4: Ask.** The card goes to Paul in the session (approve or hold) for the approval rows; the decision rows go to #280 with the card attached, for the census owner's ruling. Record both on #280: who, when, the tip. Merge waits for them.
- [ ] **Step 5: Run** `go test ./internal/provision -run '^TestPlan14RootReadCensus$' -count=1`. Expected: PASS.
- [ ] **Step 6: Commit** the overlay, chain line and card: `census: instance-policy-2 egress, for approval and ruling (#280, #369)`. Rerun Step 3 with the same `NAME` after any later code change. Delete the scratch CLAIMS file.

---

### Task 17: Copy review of every person-facing string

**Files:**
- Modify: wherever Tasks 9, 10 and 12 put the drafts; `approved_copy_test.go` (or the matching `approved_*_copy_test.go`) and `status_instances_test.go:67` to pin the approved text

- [ ] **Step 1: Collect the strings** with their file and line: the `EGRESS` heading and the new `status --layout` heading; the six state words (`failing`, `policy unreadable`, `policy unverifiable`, `policy expired`, `box not wholly nested`, `not yet supported under claims`), the under-claims detail `not yet supported under claims`, shown as `egress: not yet supported under claims` (Task 6; ruling 9 fixes its sense, the copy review its words) and `refused` (and `pending` if Task 1 required it); `egress: ` REASON prefix; the four grant refusals and `appsSetEgressNotChecked` (Task 12); the alert subject and body; root's log lines that an operator reads in `carlos logs` (`no host for this slice; its allow is closed`, the failing line). Leave out JSON keys and internal error fragments.
- [ ] **Step 2: Invoke the `copy-review` skill** with that list and wait for Paul's edits.
- [ ] **Step 3: Apply the approved text verbatim**, then count each changed string's occurrences at the base commit before replacing (shared strings need their own review).
- [ ] **Step 4: Run** `go test . -run 'TestApprovedCopy|TestStatusLayout|TestInstancesListShowsEgress|TestEgressCell' -count=1 && go test ./internal/console -run 'TestEgressGrant|TestEgressReport' -count=1`. Expected: PASS.
- [ ] **Step 5: Commit** `copy: approved egress strings (#328)`.

---

## Self-review notes

- Spec coverage (rev 9): §4.1 (Task 2, root side; door side is plan 1), §4.2 (Tasks 8, 9, 10, root's own-address drop in Task 2), §4.3 before claims (Task 5), ruling 9 under claims (Task 6, witnessed in Task 13 Step 4), write and when (Tasks 2, 3, 4, 7), kernel proof (Task 1), §4.4 (Tasks 11, 12), §4.3 rev 8 sidecar members (Task 5), §3a (Tasks 8 and 10, with counting-store tests; root and the agent read no store), §7 byte-identical (Task 15), §11 egress items (Tasks 1, 2, 9, 10, 13, 14, 15). Not built, by ruling 9: §3's and §4.3's deferred passages (root's store read, signature check in root, revision floor, `app_id` binding, the 30 s and 5-minute reads); §11's "fleet box receives the policy through the store door" is plan 1's agent path (Task 5 there). Sizes are plan 3.
- Not this plan's: the policy object, door, CLI `apps set`, purge sweep, store-door read grant, the writer lease and the agent's column convergence (plan 1).
- Re-run after spec rev 9 and Astra plan R2: Names: `EgressSource` is `func(ctx, host) (EgressPolicy, error)` in Tasks 2, 4, 5 and 6, with no `fresh`; `EgressPolicy.Detail` is defined in Task 2 and used in Tasks 5 and 6; the root states are `failing`, `unreadable`, `expired`, `not_nested`, `under_claims` in Tasks 2, 6, 11, 12 and 17; `claimsEgressSource`/`claimsEgressAsserter` in Tasks 6 and 13 only; `ReadAddrsCached` and `AddrCache` in Tasks 8 and 10; no `newStoreEgressSource`, `appPolicyFloor`, `withClaimEgress`, `SetSource`, `GetIfNoneMatch` or `claimPolicyEvery` remains (the dropped `release.ConditionalGetter` would also have collided with the one main already has, `GetIfChanged`). Proportion: the plan is shorter than before; Task 6 lost its store source and Task 10 its timers. Placeholders: none. Copy: one new detail string and one new state word, both in Task 17.
- Re-run after Astra plan R1: spec coverage unchanged; §3's lifetime now also holds before claims (Task 5 reads plan 1's `policy_expires_at`). Names checked: `registryEgressSource(dataDir, now)` in Tasks 5 and 13, `withClaimEgress` and `SetSource` in Task 6 only, `egressTargetNetns` in Tasks 13 and 14; no `egressDummyLink` and no `/proc/self/exe` remain. No new copy (the `Detail` texts are internal).

## Review dispositions (Astra plan R1)

| Finding | What changed |
|---|---|
| R1-3 (P1) pre-claim allow outlives its expiry | Task 5: `registryEgressSource(dataDir, now)` closes an allow whose `PolicyExpiresAt` (plan 1's new column) is `0` or past as `EgressExpired`, and on a registry error closes a host whose remembered expiry has passed. Tests: `TestRegistryEgressSourceClosesAtTheRecordedExpiry`, `TestPreClaimAllowClosesWhenAStoreOutageOutlastsTheRecord` (through plan 1's real `Reconcile`). |
| R1-5 (P1) assembly dereferenced before construction | Task 6: `withClaimEgress` puts an asserter with a closed placeholder source in `ClaimRuntimeResources`, runs `ensureProductionClaimAssembly`, then `SetSource` from the built assembly, all before `NewProductionRootClaimStop`, `WithProductionClaimLaunch` and `activateClaimRoot`. Tests: `TestClaimEgressSourceIsBoundAfterTheAssembly`, `TestClaimEgressAssemblyFailureSetsNoSource`. |
| R1-6 (P1) acceptance target is the box's own address | Task 13: `egressTargetNetns(t)` puts the targets in a separate network namespace behind a veth pair and asserts `LocalAddresses()` holds none of them, so production validation stays on; Tasks 13 Step 4 and 14 use it too. Task 1 keeps its dummy link (it drives `systemctl` directly, not the asserter). |
| R1-7 (P1) kernel witness launches the wrong executable | Task 1: `systemd-run` gets the test binary's absolute path from `os.Executable()` (precedent `plan14_installed_launch_root_linux_test.go:207`), and the step checks `ExecStart` names it. |
| R1-11 (P2) failed-revoke witness never writes | Task 13 Step 2: regrant and prove reachability first, then inject the failing write; assert the POST's 502, the one failed `set-property`, `failing`, and that the next `Sweep` closes the address. |

## Review dispositions (Astra plan R2 + spec rev 9)

| Finding or ruling | What changed |
|---|---|
| Ruling 9 (claim-mode egress deferred) | Task 6 rewritten: the store read, root's signature check, the revision floor and its state file, the `app_id`/admission binding, the per-app 30 s and 5-minute reads, `release.GetIfNoneMatch`, and all their tests are gone. Under claims root's source is a constant: every assert's desired list is empty, a held allow is reset, nothing is written on an empty slice, and the report says `egress: not yet supported under claims`. Witnesses: `TestClaimEgressIsClosedThroughTheClaimWiring` (the bound claim units, a stale allow on the slice, a policy in the store, no store read), `TestPlan14EgressClaimLaunchRootRunner` (the real claim launch on the root runner). R1-5's construction order is kept (the asserter is in `ClaimRuntimeResources` before the assembly); its placeholder and `SetSource` are gone, because the source is constant. |
| R2-1 (P1) admission data resets the revision floor | Superseded by ruling 9: no floor, no admission read. |
| R2-3 (P1) a restart keeps a claim-mode allow past expiry | Superseded by ruling 9: no claim-mode allow exists. Its pre-claim analogue is closed too: a fresh asserter whose source errors now resets the slice instead of keeping what it holds (Task 2 `TestEgressNoCacheAndSourceErrorCloses`), and the pre-claim source closes at the recorded expiry (Task 5). |
| R2-4 (P1) `EgressPolicy` lacks `Detail` | Task 2: `EgressPolicy.Detail string`; `Assert` copies it into `EgressReport.Detail` when `Closed` is set, and a source error's text when it is not; Task 11 carries it to `HostEgress.Detail`. Tests: `TestEgressClosedPolicyCarriesItsDetail`, `TestEgressStatusProbeCarriesDetail`. |
| Ruling 11, spec §3a | Task 10: the report runs on a `control/edges` generation change and on the backstop (30 to 33 minutes), only on the policy writer, reading the live allows from the console's table and the edges files through `ReadAddrsCached` (one `ListETags`, GET only changed). The 15-minute timer and the per-minute edges listing are gone. Budget tests: `TestEgressReportKeepsTheRequestBudget` (console: at most 48 LISTs and 0 GETs a day with nothing changing), `TestEdgesFileAddrsAddNoRequests` (box: `addrs` adds no request). |
| Census (#369) | Task 16 uses the approval flow; the new root units are decision rows written by hand and ruled on #280. |
