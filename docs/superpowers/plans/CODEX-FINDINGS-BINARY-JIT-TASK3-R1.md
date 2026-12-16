Reviewed `a62175d52..fefb10663` on `binary-jit-405`. The supplied diff matches the commit exactly. No files changed. `GOCACHE` remained unset. Sandbox approval failed for both focused test attempts, so the findings below are from source review.

## P1 — Blocking

### 1. Overlapping starts can replace another owner's gated decision

**Fault family — App ownership across host reassignment.**

`internal/instancectl/server.go:1105–1116,1129–1162` lays out the executable and applies the gate before tier and egress work, leaving a window before submission. `startsinflight.go:176–189` tracks requests without excluding them. `legacystart.go:80–94` rejects overlapping starts only for gVisor. Generation registration likewise counts concurrent attempts (`gen.go:624–637`).

**Failure scenario.** A's JIT sidecar start pauses after laying out its executable but before entering the gate. The host moves to B. B's non-JIT sidecar start lays out B's executable, removes the drop-in and pauses after its gate. A resumes, writes and reloads A's stamp. B submits its start with B's executable and A's JIT setting.

The reassignment test at `binaryjit_linux_test.go:354–375` executes requests sequentially and cannot detect this interleaving.

**Fix.** Serialize conflicting executable layout, gate and submission operations across owners, including egress restarts, or reject overlapping ownership transitions centrally. Preserve the single owner snapshot. Add a deterministic concurrent regression test using synchronization points around the gate.

### 2. A controller restart loses the reload obligation before an egress retry

**Fault family — Loaded systemd state after drop-in removal.**

`internal/instancectl/binaryjit.go:296–315` bypasses the gate when the file is absent and the current process has no recorded removal. Unlike `rootfs.go:557–560`, it ignores `jitReloadedOnce`. Egress obligations persist across controller restarts (`egress_due.go:117–154`), and the controller sweeps immediately on startup (`server.go:512`, `egress.go:1278–1284`).

**Failure scenario.** B's revoke removes A's JIT drop-in, but daemon-reload fails. The revoke remains due. Instance-control restarts before retrying. The fresh process finds no file and zero removal counters, skips the reload and issues `try-restart` while systemd can still hold A's `MemoryDenyWriteExecute=no`.

**Fix.** Use `jitReloadOwed()` in the absent-file shortcut. Remove the narrower `jitRemovalOwed()` helper. Test a failed reload followed by a fresh controller retrying the persisted revoke, with the loaded property still `no`.

### 3. The executable path can trigger a root manifest read outside the version store

**Fault family — Confinement of root reads derived from registry data.**

`internal/instancectl/binaryjit.go:50–51,69–77` accepts an app containing path components. The executable branch at lines 98–114 compares against `VersionPath` and reads the manifest before staged-executable validation (`server.go:1062–1068,1096`).

`internal/release/versions.go:57–62,181–183,264–280` constructs the path with `filepath.Join` and reads its sibling before validating manifest identity. The registry returns the raw app field (`internal/host/claimstop_run.go:195–214`).

**Failure scenario.** A malformed app value from the agent-written registry containing parent components can make the computed path leave the version store. A matching executable request reaches the root manifest read before `OpenBeneath` can refuse the executable. Manifest validation happens after that read.

**Fix.** Require `release.ValidApp(o.App)` before constructing either manifest lookup path. Preserve the specified legacy account mapping. Add a regression test establishing that an invalid app cannot trigger a manifest read.

## P2 — Fix without reopening

### 4. The structural guard misses ordinary alternative call shapes

**Fault family — Complete coverage of binary start sites.**

`internal/instancectl/jit_owner_guard_test.go:156–190,195–207` recognizes only a callee named `Systemctl` with a literal verb argument. It also treats the earliest syntactic gate call as covering every subsequent start in the function.

**Failure scenario.** A new starter using an argument slice or a local systemctl variable passes the guard without a gate. A conditional gate followed by an unconditional start also passes. Existing production code already uses variadic arguments (`egress.go:644–653`), although that particular call sets properties.

**Fix.** Reject unclassified indirect systemctl calls, explicitly allow verified non-start forwarding sites, and require the gate to cover the submission's execution path. Add negative fixtures for variadic and conditional calls.

### 5. The stale-tier fixture has lost its original independent check

**Fault family — Regression-test specificity.**

`internal/instancectl/server_gen_test.go:140–149` supplies a stale tier without `MemoryDenyWriteExecute`. `gen.go:359–361` now requires that property independently.

**Failure scenario.** Removing the memory-tier comparisons from `genView` would leave this test green because the missing MDWE property alone forces its reload.

**Fix.** Append `MemoryDenyWriteExecute=yes` to the stale-tier answer so the incorrect tier is the only reason to reload.

### 6. An unreadable dangling drop-in can survive `wantKeep`

**Fault family — Strict removal of unverified drop-ins.**

`internal/instancectl/binaryjit.go:229–237` treats `os.ReadFile` returning `ENOENT` as absence. `restartGate` uses `Lstat` at line 296, which distinguishes a dangling symlink from an absent directory entry.

**Failure scenario.** A dangling drop-in symlink exists, but reading its target returns `ENOENT`. The gate leaves the unverified entry in place and can proceed without reloading.

**Fix.** Call `clearBinaryJITDropIn` whenever the read fails or the bytes differ. Its existing removal logic already handles genuine absence. Add a dangling-symlink fixture.

## P3 — Follow-up

### 7. The generation fake returns MDWE twice

**Fault family — Loaded-state fixture fidelity.**

`internal/instancectl/binaryjit_linux_test.go:146` appends the modeled MDWE value to `genTierShow`, which already supplies `MemoryDenyWriteExecute=yes` (`server_gen_test.go:33`). The fake works because `parseShow` keeps the last value (`server.go:1187–1195`).

**Failure scenario.** A parser change that retains the first value would silently change what the fixture models.

**Fix.** Extract the three memory-tier properties into a shared constant and append exactly one MDWE property per response.

**NOT READY**