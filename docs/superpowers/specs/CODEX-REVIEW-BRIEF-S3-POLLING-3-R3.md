# Review brief, round 3 (final): S3 polling part 3 spec rev 3

Review `docs/superpowers/specs/2026-11-27-s3-polling-3-design.md` (rev 3) on
branch `s3-polling-3`. Your earlier findings: `CODEX-FINDINGS-S3-POLLING-3-R1.md`
and `-R2.md`. Rev 3 marks answers **(codex N)** / **(codex R2-N)** and
replaces the slot journal with one invariant (§3.1): a bulk read uses a
cached slot body only if its ETag equals the ETag from a ListETags of
control/host-incarnations/ taken after that bulk read began. Read-only.
Cite file:line.

1. For each round 2 finding, ADDRESSED or NOT ADDRESSED, with reason.
2. Attack the §3.1 invariant: S3 LIST/GET consistency, ETag semantics
   (SSE mode actually used for this bucket in the infra modules and the
   S3Store put path), the "live GET with a different ETag is used but not
   cached" rule, deleted slots, listing failure, pagination, where the
   listing is taken (readAllRecordsJudged plus the explicit sites), and any
   bulk reader still reading slots without a listing.
3. S3 (metrics via ListETags of the existing flat listing) and S4 (transport
   counter via smithy middleware shared by every store constructor; fakes
   that keep optional interfaces): anything wrong or unbuildable.

This is the last round. Report only real problems: P1 (unsafe or wrong),
P2 (will not reach the goal or needs rework), P3 (minor). End with ACCEPT
or NOT READY.
