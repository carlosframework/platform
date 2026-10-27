# Whole-branch review rootfs-apps-3, round 3 (Astra, at e7479e5b)

- **R1 P1-1 — Database continuity: resolved.** The bucket marker is confirmed before database placement; replacement boxes refuse a missing replica.
- **R1 P1-2 — Mixed versions: resolved within the accepted scope.** Fresh placement candidates require v0.29.0; new boxes refuse stripped-runtime process records.
- **R1 P1-3 — Promotion snapshot race: resolved.** Preparation and publication retain the judged pointer’s ETag.
- **R1 P2-4 — Rollback override audit: resolved.** The unreserved fallback preserves the override in the signed pointer.
- **R2 P1-1 — Interrupted initialization: resolved.** Create-only PUT followed by GET precedes placement; conflicts require confirmation, and the local pending protocol is gone.
- **R2 P1-2 — Static/upstream suppression: resolved.** The stripped-runtime check now applies only to `DerivesPaths()` records.
- **R2 P2-3 — Compatibility diagnosis: resolved within the brief’s stated exception.** Refusals identify the blocking box and release; missing-release heartbeats retain C05/C06.

No new P1, P2, or P3 findings from the scoped cross-task review through `e7479e5b8fc034db33f2d320f04259a6a245fe61`.

Targeted marker tests could not start because the read-only sandbox prevented Go from creating its work directory. Changed Go source files passed the formatting check. No files changed, no subagents spawned, and no full suites ran.

READY