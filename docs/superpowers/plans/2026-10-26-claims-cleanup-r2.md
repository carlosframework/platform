# Claims cleanup R2: delete the activation tooling — Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Delete the claim activation tooling, `carlos system claims`, `internal/sim/hostlife` and the two activation root-runner scripts; nothing live reaches them with claims off.

**Architecture:** Pure deletion. The only callers are the `claims` case in `system.go` and test files; the census sees the deletion as `removed` units and two retired envelopes.

**Tech Stack:** Go; `internal/provision` census tooling (`make census-card`, `make census-propose`).

**Spec:** `docs/superpowers/plans/2026-10-25-claims-cleanup.md` row R2 and `docs/superpowers/notes/claims-inventory.md` §2, §4, §5 (branch design-live-moves-ha).

## Global Constraints

- `carlos system --help` output identical before and after (the verb was never listed in it).
- Deletes by `git rm` on exact paths or `git rm -r <exact directory>` only.
- Claims-off witness tests in a deleted file move to a surviving file first (none found: no `*FlagOff*`, `*ClaimsOff*`, `*NoCensus*` or J4 family witness lives in a deleted file).
- `scripts/root-runner.py` untouched.

## Review Focus

- `carlos system claims ...` now answers `system: unknown verb "claims"` like any unknown verb.
- The `rootrunner` build of `internal/host` still compiles (a surviving root-runner test used a fixture from a deleted file).
- J4: no surviving authority row loses its only production caller.
- Record-write census: the four deleted write units leave the inventory, nothing else.
- darwin and windows builds (`activation_command_other.go` was the non-linux stub).

---

### Task 1: Delete the code, the verb and their tests

**Files:**
- Delete: `internal/claimactivation/`, `internal/sim/hostlife/`, `internal/host/activation_*.go` (18 exact paths), `scripts/activation-tools-root-runner.sh`, `scripts/plan14-console-root-runner.sh`
- Delete (coupled tests): `internal/host/claimstep8_witness_rootrunner_linux_test.go` (imports `claimactivation`), `internal/host/plan14_console_binary_root_linux_test.go` and `plan14_woodstar_binary_root_linux_test.go` (embed the binaries only the deleted script built), `claims_sums_key_test.go` (the key check for the deleted `publish-identity` phase)
- Modify: `system.go` (drop `"claims"` from `systemVerb` and `runSystem`), `system_test.go` (drop the `claims` case), `docs/site/cli.md` (drop the `#### carlos system claims` section)
- Modify: `internal/host/plan14_lifecycle_guard_root_linux_test.go` (receives `activationS3Fixture`, moved verbatim)
- Modify: `internal/host/claimstep8_ruling6_test.go` (`checkBackfillDoneCallers`: `Done` and `backfillDone` now have no caller; `verifyCensusReport` still only from `internal/hostops Done`)

- [ ] `go build ./...`, `GOOS=darwin` and `GOOS=windows` builds, `go vet . ./internal/host`, `go vet -tags rootrunner ./internal/host`: clean.
- [ ] `go test -count=1 . ./internal/host ./internal/docsite` (targeted `-run` where slow): PASS.
- [ ] `carlos system --help` diff against the pre-change binary: empty.
- [ ] Commit.

### Task 2: Record-write census removals

**Files:**
- Create: `internal/provision/claims_cleanup_r2_census_test.go` with `claimsCleanupR2WriteCensusInventory() []censusEntry`: `edgeProtection2WriteCensusInventory()` minus `claimactivation/backfill.go:Runner.backfillCollect`, `claimactivation/runner.go:checkedStore.Put`, `host/activation_artifacts_linux.go:putAttempts.Put`, `host/activation_console_report_linux.go:publishActivationConsoleReport` (panic on an unlisted removal, as `self_serve_moves1_census_test.go` does)
- Modify: `internal/provision/plan9_b8_census_test.go` (`TestPlan9B8RecordWriteCensus` uses it)

- [ ] `go test -count=1 -run 'TestPlan9B8' ./internal/provision`: PASS.
- [ ] Commit.

### Task 3: Root-read census overlay and J4

**Files:**
- Modify: `internal/hostfence/activation_credentials.go` (delete `ValidateActivationCredentials`; its only caller was `installActivationFenceCredentials`, so J4 finds its row with no production caller), `internal/hostfence/activation_credentials_test.go` (delete `TestActivationCredentialsScope`). The receipt functions stay: `writer.go` reads through `activationCredentialReader`.
- Create (generated): `internal/provision/testdata/plan14-root-reads-claims-cleanup-r2.tsv`, `docs/superpowers/notes/census-proposal-claims-cleanup-r2.md`; Modify: `internal/provision/testdata/plan14-root-reads-chain.tsv`

- [ ] `make census-card`: every change is `removed` or an envelope retirement. Any `new`, `reads`, `quiet` or `other`: stop and report.
- [ ] Empty CLAIMS file; `make census-propose NAME=claims-cleanup-r2 CLAIMS=<file>`.
- [ ] `go test -count=1 -run 'TestPlan14RootReadCensus|TestPlan14RootInputInventoryCoverage' ./internal/provision`: PASS.
- [ ] Commit.

### Task 4: Push and CI

- [ ] Push; `amadan ci status carlos/platform -branch claims-cleanup-r2` exits 0. A failure in an untouched package: one re-run with an empty commit, then report.
