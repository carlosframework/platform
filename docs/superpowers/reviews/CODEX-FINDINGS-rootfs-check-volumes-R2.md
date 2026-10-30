- **R1 P1 — resolved.** The helper uses `<prefix>_prepare`, outside the worker-name grammar ([ship_check.go:215](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-check-volumes/ship_check.go:215)). The fake rejects duplicate names, and the regression covers worker `prepare`.
- **R1 P2 — resolved.** [ship_check_prepare_test.go:86](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-check-volumes/ship_check_prepare_test.go:86) asserts chmod 0700 before lchown 65534:65534, through both function and verb. Removing or reversing those calls breaks the assertion.

Reviewed `d57b4bf04c4908f519fc17f6255e0e0dc2a3acc9`, round 2/3.

**P1 — Docker volume population can undo preparation before the first app process starts.** Both the helper ([ship_check.go:220](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-check-volumes/ship_check.go:220)) and app processes ([ship_check.go:286](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/rootfs-check-volumes/ship_check.go:286)) mount the data volume without disabling image-content copying.

Failure scenario: a valid image contains an empty `/data/instances/check` directory, mode 0755. Import normalizes its owner to 0:0. Preparation leaves the volume empty but changes its owner to 65534:65534. When Docker creates release—or web without release—it populates the still-empty volume again, restoring the image directory’s ownership and mode. UID 65534 then cannot create `CARLOS_DB`, so a healthy app fails its check.

Verified by source inspection, not a runtime reproduction: Docker skips population only when the destination contains entries; its copy implementation restores directory metadata.

[https://raw.githubusercontent.com/moby/moby/v27.5.1/container/container_unix.go](https://raw.githubusercontent.com/moby/moby/v27.5.1/container/container_unix.go), [https://raw.githubusercontent.com/containerd/continuity/main/fs/copy.go](https://raw.githubusercontent.com/containerd/continuity/main/fs/copy.go), [https://raw.githubusercontent.com/containerd/continuity/main/fs/copy_linux.go](https://raw.githubusercontent.com/containerd/continuity/main/fs/copy_linux.go)

**Fix:** disable image-content copying on every data-volume mount, using syntax supported by each runtime. Add a regression with that empty directory present in the image, asserting UID 65534 can write after the next container starts. **Invariant/fault family:** prepared data-volume ownership must remain writable by the check user across container launches.

No new P2 or P3 findings.

Census verdicts:

- **APPROVE — `ship_check_probe.go:prepareCheckDir`.** Read lines 108–147. `file:Lstat` and `legacy / accepted-legacy` match the container-only caller. Final symlinks and non-directories are refused; chmod precedes lchown; neither recurses.
- **APPROVE — envelope `.`.** Read `main.go:21–51`, `ship_check.go:132–243,303–369`, and `ship_check_probe.go:108–147`; traced import, probe selection and cleanup. No box-root caller gains an input path or weaker validation. The finding above concerns local-check functionality.
- **APPROVE — record-write re-pin `main.go:main`.** Read the dispatch and `internal/provision/rootfs_check_volumes_census_test.go:16–37`. The added dispatch writes no record; the `instances` and `sidecars` literals remain unchanged.

Targeted check and census tests stopped before compilation because `$TMPDIR` is read-only. GOCACHE remained unset. No full suites ran; no files changed.

NOT READY