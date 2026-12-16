Reviewed `fefb10663..c0dead5a7` on `binary-jit-405`. The supplied diff matches exactly. Five findings are addressed. Two remain open.

All file references below are relative to `internal/instancectl/` unless otherwise indicated.

## Previous findings

### P1-1 — NOT ADDRESSED

**Fault family — App ownership across host reassignment.**

The named-host implementation is sound. `binaryjit.go:114–165` makes the owner read and registration atomic, allows concurrent same-owner registrations and releases them safely. The handlers defer release at `server.go:1074–1085,1253–1258` and `cmd.go:82–87`. Egress holds its registration through submission at `egress.go:845–852`.

The uncovered case is an unnamed slice.

- `egress.go:1526–1536` cannot recover a hashed instance ID's host without a recorded mapping.
- `egress.go:792–793` passes `""` as the host when closing such a slice.
- `binaryjit.go:141–153,414` consequently registers the restart under `""`, independently of the real host's registration.
- `server.go:1122–1129,1160` lays out the executable and applies the gate before acquiring the egress copy lock.

**Failure scenario.** A controller restarts without a name for a populated hashed slice. Its sweep begins a revoke, clears the unit's stamp and pauses before `try-restart`. A start for the reassigned host registers under its real name, changes the mount and writes its JIT stamp. It then waits at `AssertStart`. The sweep submits its restart using the changed state. Neither registration detects the overlap.

The existing unnamed-slice fixture establishes that this restart path is reachable (`egress_restart_linux_test.go:277–297`). The new concurrency tests cover named hosts only (`binaryjit_linux_test.go:1033–1166`).

**Required correction.** Enforce the registration invariant using a common instance identity available to both paths, or refuse an unnamed binary restart and retain the revoke obligation. Add a deterministic unnamed-slice interleaving test.

### P1-2 — ADDRESSED

**Fault family — Loaded systemd state after drop-in removal.**

`binaryjit.go:418–424` now uses `jitReloadOwed()`, whose first-controller-reload rule is at `rootfs.go:557–560`. A failed gate releases the registration and prevents submission.

`binaryjit_linux_test.go:883–963` models the failed reload, persisted revoke, fresh controller and loaded MDWE property. It checks both ordering and the effective setting at restart.

### P1-3 — ADDRESSED

**Fault family — Confinement of root reads derived from registry data.**

`binaryjit.go:186–212` checks `release.ValidApp` before constructing either lookup path. The legacy account mapping remains intact (`internal/release/adopt.go:1427–1431`).

`binaryjit_linux_test.go:969–1008` counts manifest reads for invalid registry apps through both executable and live-link requests, with a valid control.

### P2-4 — NOT ADDRESSED

**Fault family — Complete coverage of binary start sites.**

The new guard rejects variadic calls, local systemctl bindings and the original conditional-gate example (`jit_owner_guard_test.go:273–295,319–331`).

An ordinary nonliteral verb still bypasses classification:

```go
verb := "start"
_, err := s.Systemctl(ctx, verb, unit)
```

At `jit_owner_guard_test.go:270–280,548–558`, this is neither variadic nor a call containing a literal start verb. Consequently, an entirely new ungated starter using this shape passes the guard.

**Required correction.** Reject unclassified verb expressions outside explicitly verified forwarding sites. Add a negative fixture for the example above.

### P2-5 — ADDRESSED

**Fault family — Regression-test specificity.**

`server_gen_test.go:143–154` now supplies the expected `MemoryDenyWriteExecute=yes` alongside the incorrect memory tier. Against `gen.go:359–361`, the mismatched tier independently forces the reload.

### P2-6 — ADDRESSED

**Fault family — Strict removal of unverified drop-ins.**

`binaryjit.go:339–346` removes the entry on every failed read or byte mismatch. The strict remover at lines 375–389 handles genuine absence.

`binaryjit_linux_test.go:775–793` uses `Lstat` to verify removal of a dangling symlink and checks reload-before-restart ordering.

### P3-7 — ADDRESSED

**Fault family — Loaded-state fixture fidelity.**

`server_gen_test.go:30–36` separates the memory properties from MDWE. `binaryjit_linux_test.go:143–148` appends exactly one modeled MDWE property.

## New breakage introduced by the fix diff

### P2-8 — The registration guard accepts starts outside a held registration

**Fault family — Structural enforcement of registration lifetime.**

`jit_owner_guard_test.go:247–258,352–362` collects deferred release names across the entire function. It never establishes whether the defer runs on the submission path or whether the registration was already released.

For example, a gated handler containing this sequence passes the new checks:

```go
defer release()
release()
_, _ = s.Systemctl(ctx, "start", unit)
```

The production release is idempotent (`binaryjit.go:128–136`), so the explicit call genuinely ends the registration.

The egress check has a related gap. `jit_owner_guard_test.go:370–422` uses one function-wide `held` boolean. One properly bracketed restart satisfies it even if a second restart follows `release()` in the same block. Both submissions still satisfy the syntactic gate-dominance check.

**Fix.** Check the held registration separately for each submission. Require the deferred release to dominate the submission and reject premature releases. Add negative fixtures for both shapes.

## Other scoped checks

- **Lock ordering and cleanup.** I found no additional registration leak or lock-order inversion on the implemented production paths. The per-host mutex is released before executable layout, gate work, tier changes and egress assertion (`binaryjit.go:114–136`).
- **Activator 409 handling.** A conflict fails that wake. The binary client returns the ordinary error (`client.go:343–352`), legacy cleanup proves the unit gone (`internal/activator/backend_exec.go:3213–3218`, `maintenance.go:438–456`), and the next request can retry (`internal/activator/activator.go:2363`). It is not a permanent wake refusal.
- **Verification.** `git diff --check` and `gofmt -l` on all changed files were clean. The read-only sandbox prevented the focused Go tests from creating their work directory. Automatic approval failed for the requested reruns. This is a source-review verdict. `GOCACHE` remained unset. No files were edited.

## Out of scope

- The existing shared executable-mount race between same-owner run and sidecar starts remains within Paul's accepted boundary.
- Task 4's post-start checks, seed checks and logging were excluded as instructed.

**NOT READY**