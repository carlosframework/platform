# Instance syscall filter (#527 Q5)

Status: rev 1, 2026-11-08. Pre-launch hardening for the /start demo; Paul
ruled it must land before anonymous demo code runs on flagship.

## Problem

The gVisor spike (2026-11-07, #527) found that no tenant unit the platform
writes carries `SystemCallFilter=`. A tenant reaches every syscall the host
kernel offers that its capabilities (none) and namespaces do not already
refuse. The native probe got `io_uring_setup: ok`. io_uring is the largest
single piece of that surface and a repeat source of local privilege
escalations; the kernel keyring and userfaultfd are smaller but have the
same history. None of our supported runtimes needs any of them.

## Change

Every tenant unit gets one syscall block, placed after
`SystemCallArchitectures=native` (already on all of them):

```
SystemCallFilter=@system-service
SystemCallFilter=~@keyring io_uring_setup io_uring_enter io_uring_register userfaultfd
SystemCallErrorNumber=ENOSYS
```

- `@system-service` is systemd's own baseline allow-list for ordinary
  services; the edge, dbread and devbox units already run under it. It
  leaves out what needs capabilities an instance does not have (mount,
  bpf, module and clock calls, chroot, pivot_root), plus ptrace,
  perf_event_open, fanotify and similar.
- The `~` line takes io_uring, the keyring calls (`add_key`, `keyctl`,
  `request_key`) and userfaultfd back out of the allow-list. Legacy AIO
  (`io_setup`, `io_submit`) stays: some databases use it, and it has none
  of io_uring's history.
- `ENOSYS`, not `EPERM` and not the default SIGSYS kill: a refused call
  looks like a kernel without it, which is the fallback path every runtime
  already has (libuv falls back from io_uring to its thread pool, glibc
  falls back on ENOSYS). A kill would take a tenant down for probing.
- openat2 stays allowed: `@system-service` includes `@file-system`, which
  lists it, and an allow-list does not inspect arguments. The 2026-11-06
  lesson was `RestrictSUIDSGID=`, which filters on `open_how` contents and
  so refuses openat2 outright. The block adds no such argument filter.
- The trampoline's own needs are in the list: Landlock
  (`landlock_*`), `seccomp` (the claim generation filter), `prctl`,
  `pidfd_*` except `pidfd_getfd`, `clone3`, `openat2`.

Units covered (all units that run tenant or anonymous code):

- the seven binary templates and the binary probe (one namespace block,
  byte-identical, so the line goes in the shared block);
- the six rootfs units (one restated rootfs block, byte-identical);
- `carlos-demo-build@` and `carlos-demo-snapshot@` (anonymous source and
  its data).

Not covered: `claimBoundTemplate` (the claim-bound path is dormant while
claims are shelved, its trampoline already installs a narrower filter of
its own with io_uring in it, and the template is pinned by the
record-write census; it follows when claims come back), `carlos-app@` (the legacy DynamicUser template for
operator-run, single-process tenants; out of scope for the demo and a
behaviour change for self-hosters), the platform's own services, and
capability units rendered by `internal/caps`.

The JIT drop-in (rootfs `jit` manifests) lifts `MemoryDenyWriteExecute`
only; it does not touch the filter.

## Proof

1. Unit tests pin the three lines on every covered unit, and refuse a
   second `SystemCallFilter=` allow-list or any argument-inspecting
   setting (`RestrictSUIDSGID=`) in the shared blocks.
2. Both probes (binary and rootfs) gain a `syscall-filter` line: it fails
   unless `io_uring_setup` and `keyctl` both answer ENOSYS inside the
   unit. `keyctl` is the presence check: it succeeds for an
   unprivileged process on any kernel with keys, so a refusal proves the
   filter is in force, while io_uring alone could be refused by
   `kernel.io_uring_disabled`. A box whose probe fails this line refuses
   readiness like any other failed probe line, so the property is
   re-checked on every box at every probe run. A roll replaces the binary
   before the units, so the line is enforced only under a probe unit that
   says `Environment=CARLOS_PROBE_SYSCALL_FILTER=1` and is `unverified`
   otherwise, the pattern the pts-private line set.
3. Root-runner witness (dev, throwaway arm64): the embedded
   `carlos-instance@.service` hardening, filter included, applied to a
   transient unit running each supported runtime (Go, Node with libuv's
   io_uring forced on, Python, Ruby, PHP) serving HTTP on a unix socket;
   each must serve, and inside the unit `io_uring_setup` and `keyctl` must
   answer ENOSYS while `openat2` and Landlock's ABI query work. Static
   sites are served by the edge and run no instance unit, so they are out
   of the witness.

## Rollout

The units ship embedded in the binary and are installed by the roll, so
the probe and the filter arrive together. No flag: the filter is on for
every instance at the first start after the roll. The rollback is the
previous release.
