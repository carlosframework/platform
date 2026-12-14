# Review brief: edge image resize plan 1, Task 6 (console key state, doors and fan-out), round 1 of 3

Repo carlos/platform, branch `edge-image-resize-1`, commit 03ce5c10d.
Under review: `git diff 5aadf742a..03ce5c10d` (Task 6, plus a one-line plan note). Task 5 (records and route rows carrying `image_keys`, `internal/provision/imagekeys.go`, `internal/registry/imagekeys.go`) is the base it builds on; read it where Task 6 relies on it.
Worktree: `/Users/paulcampbell/.paseo/worktrees/08xifxyk/edge-image-resize`.

Authorities: `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` revision 5 (§5 above all) and `docs/superpowers/plans/2026-11-10-edge-image-resize-plan-1-edge.md` (Global Constraints, Task 6 including its "Main since 2026-11-10" paragraph, which wins over the text below it). Both are on main.

You are an independent reviewer. Read the diff, then the code it names, and check every claim against the code. **Do not build or run tests** (shared, overloaded machine; CI runs them). Read only.

## Fixed: do not re-argue

- Paul's rulings R1 to R3. Key state in the console's bucket, sealed to the deployment key, at most two entries; fan-out to records; the route row carries entries; boxes open envelopes with `CARLOS_SECRETS_KEY`.
- Opt-in minting, no backfill at release. Refusing fleet apps (IMG-17) and owned environments (IMG-28) rather than supporting them in v1.
- The approved copy rows IMG-16, IMG-17, IMG-28 (text is fixed).

## What to check

1. **No record published from stale state (spec §5).** Every console path that publishes an instance record holds `s.lockApp(acct, app)` from its write through `applyImageKeysLocked`. Find any creation path the diff misses (`grep` for record creates and writes in `internal/console`: `provision.CreateRecord`, `provision.WriteRecord` with a `{}` precondition, `RecordEffects`, replica and sidecar paths, seed and import, demo publish and claim seed, the domain attach, the HA and copies paths). For each hooked site, confirm the app lock is really held at the call (the claim create's hold in `apiinstances.go`, `finishCopiesClaimCreate`, recovery's `withAppHost`, `withRecordLock`).
2. **Lock order and deadlock.** The doors take `lockAccount` then `appSettingMutation` (app lock). `shipConvergesImageKeys` takes the app lock unless the context says it is held (`copiesHeld`): can the ship hold the app lock without that marker, or hold the account lock in a way that inverts order?
3. **Key handling.** The plaintext leaves no trace after the seal; the sealer is the deployment key's and bound (CSB2, which the config door accepts; CSB3 it refuses today); `sealed_to` is correct; the state read refuses an undecodable or invalid state rather than spreading it; a retry after a config failure needs no private key.
4. **Failure semantics.** After the state write, partial failures are reported (`complete:false`) and a retry of the same door finishes them; delete is idempotent; CAS on the state (create-only, `DeleteIfMatch`); what happens when two doors race (they cannot: both hold the app lock; confirm).
5. **The witness** (`image_keys_witness_test.go`): does it actually catch a creation path that publishes keys or skips the apply? Holes: writes through other store wrappers, `putWitness` replaced by other tests, the end-of-test check skipped on `t.Failed()`.
6. **Gates.** Route kinds and roles (Operate, `kindCLI`, `linkedRefuse`), the claim invariant fixtures, `appMutation` admission, a gone or replaced app answering 404.
7. **Tests verify behaviour.** A test that would pass with a broken implementation is a finding. Note: the claim-world tests (`TestRotationDuringThePrivateStorageGap`, `TestDeletionDuringThePrivateStorageGap`, the claim invariant fixtures) only run in CI.

## Severity

- **P1**: unsafe, would not compile, a test fails, or it would not work. Blocks merge.
- **P2**: wrong or missing. Fixed without reopening this review.
- **P3**: clarity or polish. Goes on a follow-up list; never a reason for another round.

A P1 states its failure scenario and the evidence (file:line). Do not raise a P2 to P1 to keep the review open.

## Output

Findings ranked P1, P2, P3. Each gives the problem, the evidence (file:line, verified), the failure scenario, a concrete fix and the invariant or trust boundary it breaks (its fault family). End with exactly one verdict:

- **READY**: no P1 and no P2.
- **READY AFTER FIXES**: no P1. The listed P2s are fixed without another round.
- **NOT READY**: at least one P1.
