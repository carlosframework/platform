# Plan: instance syscall filter (#527 Q5)

Spec: `docs/superpowers/specs/2026-11-08-instance-syscall-filter-design.md`.
Branch `instance-syscall-filter` from origin/main 1751f78f.

1. Unit test `TestTenantUnitsCarryTheSyscallFilter` (internal/host): the
   three lines on the 15 tenant unit files (not the dormant
   `claimBoundTemplate`), no
   other syscall-shaping line. Then the lines, in the shared binary block,
   the shared rootfs block and both demo units. The
   snapshot unit contract test learns that `SystemCallFilter` is the one
   list-valued key.
2. Probe line `syscall-filter` (internal/instanceexec): seams
   `ioUringSetup`, `keyctl`, gated on `ProbeSyscallFilterEnv`; both probe
   units set it outside their shared blocks
   (`TestBothProbesAdvertiseTheSyscallFilter`). Table test
   `TestProbeSyscallFilterLine`.
3. Root-runner witness `TestRootSyscallFilterRuntimes`
   (internal/host, `linux && rootrunner`): the embedded template's
   hardening on transient units running Go, Node (UV_USE_IO_URING=1),
   Python, Ruby and PHP, each serving over a unix socket; io_uring_setup
   and keyctl ENOSYS, openat2 and the Landlock ABI query working inside.
4. Census: `make census-card`, CLAIMS, `make census-propose
   NAME=instance-syscall-filter`, Astra cross-family verdict on #280.
5. Astra review (max three rounds), CI green on the tip, squash merge.
