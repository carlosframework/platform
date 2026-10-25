# Review brief: rootfs apps plan series (round 1)

You are reviewing an implementation plan series for the CARLOS platform (Go)
before anyone builds it. Review the repository at the commit you were given.

Read:
- `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` (approved spec)
- `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md` (series map,
  shared contract, rulings R7-R10, decisions)
- the six plans `docs/superpowers/plans/2026-10-24-rootfs-apps-[1-6]-*.md`
- `AGENTS.md`, and the code the plans cite.

Report defects that would make the built software wrong, insecure, or
impossible to build as planned. In priority order:
1. **Isolation and authority**: a path where a rootfs app, worker, release
   process, run or interactive session escapes its instance's namespace,
   slice or tier; reaches another app's image, build or data; runs on a
   shared or flat box; reaches IMDS, the box's loopback or the box's own
   addresses through egress; or where a tenant controls a command, path or
   grant it should not (spec §7 C1-C9).
2. **Correctness under concurrency and failure**: swaps, release-process
   failure (C8), always-on restarts, worker handover, one-writer (C7),
   agent restarts, old boxes meeting new records or manifests (C2), a box
   with host lifecycle claim control armed.
3. **Plans that cannot be built as written**: a cited file, function or
   line that does not exist or does something else; a name one plan
   consumes that no plan produces; a dependency order that does not hold;
   a test that would not fail if the property it guards broke.
4. **Spec coverage**: a spec requirement no task implements.

For each finding: severity (P1 blocks the series, P2 must fix before the
owning plan is built, P3 worth fixing), the plan and task, the concrete
failure scenario, the evidence (file:line), and the smallest fix.

Do not re-argue the spec's rulings R1-R6 or the index's R7-R10. Skip
wording and style. If a plan names a mechanism, bounds it and assigns it,
that is complete at plan level. End with a verdict: accept, accept with
fixes, or reject.
