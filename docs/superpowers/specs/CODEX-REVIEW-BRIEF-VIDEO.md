# Review brief: video conversion, revision 1

Review `docs/superpowers/specs/2026-11-16-video-conversion-design.md` at
commit b2241759 on branch `design-video-conversion`, independently of the
author. Read it against the code on that commit (`origin/main` 15b1ee6b
plus the spec) and against the specs it builds on or amends:
`docs/superpowers/specs/2026-09-07-media-platform-roadmap-design.md`
(stage 3 and stage 5, and the CODEX-FINDINGS-MEDIA*.md beside it),
`docs/superpowers/specs/2026-11-02-pdf-service-design.md` (the shape it
copies), and the object-storage specs in the same directory
(2026-09-01 virus scanning, 2026-09-02 self-serve, 2026-09-19
per-environment store).

Fixed by Paul and not up for review: approach A (a platform ffmpeg engine
box per deployment, PDF-service shape, any app may use it); v1 is short
phone clips, one rendition (H.264/AAC, about 720p), progressive MP4 plus
HLS, and a poster; uploads go app-to-bucket, never through the edge;
encrypted media is out of scope. Everything else, including the nine
items in section 12, is open.

Look for, in priority order:

1. Security: any way a tenant reads or writes another tenant's bucket or
   another app's objects through the engine or the door; the
   infected-object deny bypassed by the new reader; presigned URL scope,
   lifetime and leakage; a hostile media file escaping the ffmpeg helper,
   exhausting the box, or degrading other tenants' jobs; the console
   role's new authority (AssumeRole, session policy) being broader than
   stated.
2. Correctness of the job lifecycle: idempotency, leases and attempts,
   console restart, late writes after source deletion, app deletion or
   an infected verdict, and whether dropping the roadmap's publication
   fence is sound given the platform serves none of these outputs.
3. Fairness and limits: one app starving others; caps that can be
   bypassed; metering that double-counts or misses.
4. Provider boundary: does a non-AWS (MinIO) deployment get a working
   or a clearly-refused feature, as stated?
5. Citations: is any file:line claim wrong?
6. Anything a builder could not plan from without guessing.

Report each finding as P1 (must fix before plan), P2 (should fix), P3
(minor), with the section, the evidence (file:line), and a concrete fix.
Stop at the findings that matter; do not pad. Review is capped at three
rounds; prefer cutting scope or refusing up front over fixes that open
new edges. End with a verdict: accept, or revise.
