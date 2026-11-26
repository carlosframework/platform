# Store write credential: follow-ups

Design: `docs/superpowers/specs/2026-11-25-store-write-credential-design.md`.
Phase 1 merged with both doors refusing (`write_credentials_not_released`).

## Blocks phase 2 (Paul, 2026-11-25)

**Phase 2 (`writeCredentialsReleasedPhase = 2` in
`internal/console/apistorecredentials.go`) must not switch on until both of
these are fixed, on the phase 2 branch, and reviewed afresh.**

1. **Named-unit recovery bypasses the console floor.** Found in code review
   round 2 (`docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-code-R2.md`).
   - `internal/host/namedrecovery.go` and `namedrecovery_active.go` (through
     `release.StageSignedHead`) call `PointLive` and restart a route before
     `adoptHost`'s `consoleFloorAdmits` runs. A signed pre-floor console
     could therefore be installed after a writer exists.
   - Fix (design section 12, option A): one console-floor admission that
     every repoint goes through, a guard test that no other call site
     repoints a route, and a witness per path with a floor and a pre-floor
     console, including a floor-read failure.
2. **The session policy leaves object actions open to a direct session
   grant.** Found in code review round 3
   (`docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-code-R3.md`).
   - `writeObjectDenies` covers families both AWS and MinIO accept. It does
     not cover `s3:ListObjectAnnotations`, `s3:PutObjectAnnotation`,
     `s3:UpdateObjectEncryption` or any S3 action added later.
   - Fix (Paul's option 1): the AWS session policy denies `NotAction` the
     three write actions. MinIO gets a separate document and its own
     contract test, because its STS refuses `NotAction`.
   - The evaluator test must check every S3 object action, not a
     hand-picked list.

## Phase 2 fixes branch (`store-write-credential-phase2-fixes`), 2026-11-25

Phase 2 is still off (`writeCredentialsReleasedPhase = 1`).

- **P1 2, the session policy: fixed.** The core decides a `WriteScope`; AWS
  renders it with `NotAction` (every action but the three writes denied),
  MinIO with the families its STS takes. The evaluator checks the AWS
  document against every S3 action the pinned SDK names. Astra rounds 1
  and 2 found nothing in it. The MinIO contract passes on the MinIO
  document.
- **P1 1, named-unit recovery and the floor: the bypass is fixed, but its
  review stopped at round 2 under stopping rule 2.** `release.PointLive` now
  asks the floor on every repoint, and Astra round 2 approved both
  recovery paths. Two rounds running then found a P1 in a new family,
  "admission failures must remain retryable and must not poison
  unattempted releases": a floor read that fails at the swap, after an
  earlier check passed, can leave an attempt that root's resume settles
  as a refusal of a build that never ran. Round 1 found it in active
  recovery (fixed); round 2 found adoption's cleanup itself needs the
  deployment store (`RootHistoryPass.abandon` rechecks the record). The
  guard test also drew a P2 in both rounds (round 2: returned paths and a
  package-level alias of `pointLive` escape it). **Needs Paul:** choose
  between refusing up front, cutting the affected path, or one centrally
  enforced abort invariant (Astra's recommendation). Findings:
  `docs/superpowers/reviews/REVIEW-FINDINGS-store-write-credential-phase2-fixes-R1.md`,
  `-R2.md`.

### Update, 2026-11-25: both fixed

Paul chose option A for the round 2 family: one abort rule.
`release.AbortBeforeEffect` cancels an attempt the floor refused before any
effect from root's local state only (design §14). The guard now covers
every `pointLive` identifier and `go:linkname`, and live-link paths
returned by helpers, through type aliases and aliased imports. Astra round
3 of 3: no P1, READY AFTER FIXES; its P2 is fixed. The census was approved
for every unit and envelope (#280). **Both P1s that blocked phase 2 are
fixed.** Phase 2 itself (`writeCredentialsReleasedPhase = 2`) is a separate
change that needs Paul's go. Findings: `-R1.md`, `-R2.md`, `-R3.md` beside
the round 1 findings named above.
