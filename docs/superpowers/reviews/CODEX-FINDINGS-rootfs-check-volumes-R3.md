- **R1 P1 — resolved.** Helper name `<prefix>_prepare` cannot collide with worker names ([ship_check.go:215](ship_check.go:215)); the regression fake rejects duplicate names.
- **R1 P2 — resolved.** Tests pin chmod 0700 before lchown 65534:65534, including the verb’s arguments ([ship_check_prepare_test.go:86](ship_check_prepare_test.go:86)).
- **R2 P1 — resolved.** Every data/run volume mount uses `:nocopy`; the regression covers prepare, release, web and worker ([ship_check_test.go:695](ship_check_test.go:695)).

Reviewed commit `05e4e6b23c28351d178580865545998173cec811`, round 3/3, including the R2 fix and whole branch against `1fa2a99b`.

No new P1, P2 or P3 findings. Runtime syntax was cross-checked against the Moby parser and Podman documentation: [https://raw.githubusercontent.com/moby/moby/v27.5.1/volume/mounts/linux_parser.go](https://raw.githubusercontent.com/moby/moby/v27.5.1/volume/mounts/linux_parser.go), [https://docs.podman.io/en/v5.2.2/markdown/podman-run.1.html](https://docs.podman.io/en/v5.2.2/markdown/podman-run.1.html).

Census verdicts:

- **APPROVE — `ship_check_probe.go:prepareCheckDir`.** Read lines 108–147. `file:Lstat`, `legacy / accepted-legacy` remains appropriate for the container-only caller. Final symlinks and non-directories are refused; chmod precedes lchown; neither recurses.
- **APPROVE — `ship_check.go:rootfsCheck.runArgs`.** Read lines 246–312. The body change adds `:nocopy` through `volumeMount`; paths, probe mount, privileges and command construction retain their checks. No file read or box-root authority is added; the existing disposition remains appropriate.
- **APPROVE — envelope `.`.** Read `main.go:21–51`, `ship_check.go:108–382,526–544`, and `ship_check_probe.go:108–147,223–259`; traced import and normalization. The helper executes the selected probe with fixed arguments, cleanup records resources before creation, and release failure/timeout behavior is preserved. No box-root input path or weaker validation is introduced.
- **APPROVE — record-write re-pin `main.go:main`.** Read the dispatch diff and `internal/provision/rootfs_check_volumes_census_test.go:16–37`. The new dispatch writes no record; the `instances` and `sidecars` literals are unchanged.

Targeted check and census tests stopped before compilation because `$TMPDIR` is read-only. GOCACHE remained unset. Formatting and diff checks passed. No full suites ran; no files changed.

READY