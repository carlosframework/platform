# Review brief: branch rootfs-image-cache, round 1 of 3

Repo carlos/platform, branch `rootfs-image-cache`, the tip named in your
prompt. Under review: the diff `origin/main..<tip>`.
Authorities: AGENTS.md ("The census", "Stopping rules"), discussion #1965.

You are an independent reviewer. Read the diff, then the code it names, and
check every claim against that code.

## The change

`tmpfilesConf` gains two lines. They write
`/etc/systemd/system.conf.d/50-carlos-loop.conf` with
`ManagerEnvironment=SYSTEMD_LOOP_DIRECT_IO=0`, so the loop devices systemd
sets up for `RootImage=` are no longer direct I/O and every mount of one
image shares its file's page cache.

Measured on Tito's staging box-1 (t4g.xlarge, gp3, systemd 257, v0.61.0),
`bundle exec rails runner` in a fresh `carlos run`: 62.6 s before; 21.1,
21.7 and 21.3 s with the drop-in written by systemd-tmpfiles and a
`systemctl daemon-reload`. `losetup -l` showed DIO 0 on the new mount and
DIO 1 on the mounts already running. The box was put back afterwards.

## What to check

1. The census card, `docs/superpowers/notes/census-proposal-rootfs-image-cache.md`:
   a verdict for `const tmpfilesConf` and for the `internal/host` envelope,
   and for the record-write re-pin in
   `internal/provision/rootfs_image_cache_1965_census_test.go`.
2. The claim that the build already on a box runs an apply
   (`internal/host/units/carlos-system-update.service`), copies the new
   build's `tmpfiles.d/carlos.conf`, runs it, then reloads
   (`installUnits`, `internal/host/systemapply.go`), so one update is enough.
   Check rollback and recovery (`restoreFiles`), the group-member paths and
   a live `bootstrap` too. After a rollback the drop-in stays; is that safe?
3. Isolation and integrity: does reading the image through the page cache
   let one tenant affect or read another's, or let a change to the image
   file reach a running instance in a way direct I/O did not? The image is
   published by `internal/release` and checked by `validateStagedImage` /
   `imageDigests` (`internal/instancectl/rootfs.go`).
4. Memory: on kernel 6.12 the loop driver charges buffered reads to the
   cgroup that asked. Instances have MemoryMax/MemoryHigh, and
   `internal/host/metrics_probes.go` reads memory.current. Is there an
   instance this could throttle, kill or misreport in a way that matters?
   These are clean, reclaimable file pages.
5. Anything else on a box whose behaviour depends on PID 1's environment or
   on systemd loop devices being direct I/O (demo builds, gVisor, the rootfs
   probe's root-image check).
6. The test pins what it says it pins.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work.
  Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list.

A P1 states its failure scenario and the evidence (file:line). Do not
raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence
(file:line, verified), the failure scenario, a concrete fix and the
invariant or trust boundary it breaks. End with exactly one verdict:
**READY**, **READY AFTER FIXES** or **NOT READY**.

Do not edit files. Do not spawn Anthropic-model reviewers or subagents of
your own. Do not run the full test suites.
