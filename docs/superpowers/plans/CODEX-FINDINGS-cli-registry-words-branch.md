Reviewed `197cc40c..427da4bc`, round 1 of 3.

No P1, P2, or P3 findings.

All 274 projected commands have corpus coverage; every non-internal command has a parity row. The corpus grew to 931 records without changing or removing earlier expectations. Dispatch arguments, fallback behavior, update-hint eligibility, and the recorded A0 exceptions are preserved.

Focused Go tests could not start because the read-only sandbox blocked work-directory creation. Runtime replay remains unverified here. No files changed; no full suites ran.

Census verdict lines:

- **APPROVE** `cli.go:runInstances` — listing body and 13 read sites unchanged; default routing preserves reachability. Evidence: `cli.go:581,610`.
- **APPROVE** `proof_cli.go:runProof` — put’s validation, file read, and handler preserved; authority disposition retained. Evidence: `proof_cli.go:38,87`.
- **APPROVE** `system.go:runSystem` — test wrapper preserves dispatch; production uses the same handlers through `systemCommand`. J4 exemption justified. Evidence: `system.go:50,148`; `commands.go:153`.
- **APPROVE** `system.go:systemVerb` — recognized words and one-time `router` removal preserved; no production callers remain. J4 exemption justified. Evidence: `system.go:128`.
- **APPROVE** `system_managedfleets.go:runSystemManagedFleets` — show/set validation and the existing `--file` read preserved. Evidence: `system_managedfleets.go:29,52`.
- **APPROVE** `update.go:maybeUpdateHint` — path annotations preserve suppression; remaining gates and cache read unchanged. Evidence: `update.go:108`; `commands.go:71,241,266`.
- **APPROVE** envelope `.` — changed dispatchers preserve handler selection, arguments, checks, and early-phase ordering; no additional root authority. Evidence: `main.go:20`; `commands.go:71`; converted dispatcher diff.
- **APPROVE** envelope `internal/cgroup` — map dispatch selects the same two handlers with unchanged arguments and exit handling. Evidence: `internal/cgroup/shim.go:30,47`.
- **APPROVE** envelope `internal/clireg` — argument routing and validation only; no file, environment, or network reads. Evidence: `internal/clireg/clireg.go:1`; `dispatch.go:21`; `validate.go:13`.
- **APPROVE** envelope `internal/ops` — existing handlers and fallback behavior preserved. Evidence: `internal/ops/ops.go:34,40,54`.
- **APPROVE** record-write `main.go:main` removal — record literals moved to node constructors; no write removed.
- **APPROVE** record-write `cli.go:runInstances` — retained listing literal and classification.
- **APPROVE** record-write `cli.go:instancesCommand` — moved `instances` literal; key-site classification correct.
- **APPROVE** record-write `sidecars_cli.go:sidecarsCommand` — moved `sidecars` literal; key-site classification correct.

Record-write evidence: `internal/provision/cli_registry_words_census_test.go:24`; `main.go:20`; `cli.go:581,610`; `sidecars_cli.go:530`.

READY