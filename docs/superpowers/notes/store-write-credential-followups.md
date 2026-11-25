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
