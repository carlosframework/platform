# Review brief: edge image resizing, revision 1

Review `docs/superpowers/specs/2026-11-10-edge-image-resize-design.md` at
commit 7be82f96 on branch `design-edge-image-resize`, independently of the
author. Read it against the code on that commit (it is `origin/main`
32a59ad5 plus the spec) and against the two specs it builds on:
`docs/superpowers/specs/2026-10-24-edge-asset-cache-design.md` (live) and
`docs/superpowers/specs/2026-09-07-media-platform-roadmap-design.md`
(stage 2, which this replaces in part).

Two rulings are Paul's and are not up for review: R1 (the source is the
app's own response, fetched through the asset cache's fill path, not the
store bucket) and R2 (unsigned requests limited to declared sizes, plus
requests signed with a per-app key that may ask for anything within caps).
Everything marked "(my call)" is open.

Look for, in priority order:

1. Security: any way an anonymous client makes an edge fetch, decode or
   encode something the app did not allow; signature forgery, replay across
   apps or hosts, canonicalisation gaps; a private or cookie-bearing
   response resized and served to someone else; metadata leaking; a decode
   bomb or malformed file reaching the edge process.
2. Correctness against the asset cache: does every asset-cache invariant
   (freshness bound, owner/generation in the key, fill admission, far fill
   assertion and acknowledgement, exactly-once metering, disk reservation,
   storability rules) still hold for variants and for sources fetched for
   resizing? Name the section and the code.
3. Fairness and limits: can one app or one visitor degrade another app's
   pages on the same box despite §9?
4. Citations: is any file:line claim wrong?
5. Anything a builder could not plan from without guessing.

Report each finding as P1 (must fix before plan), P2 (should fix), P3
(minor), with the section, the evidence (file:line), and a concrete fix.
Stop at the findings that matter; do not pad. End with a verdict: accept,
or revise.
