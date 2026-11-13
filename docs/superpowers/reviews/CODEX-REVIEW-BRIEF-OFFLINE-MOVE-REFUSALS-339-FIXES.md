# Review brief: #339 round 1 fixes, census and root check (same round budget)

Repo carlos/platform, branch `offline-move-stage-refusals-339`, commit 6b580cd6db9e7d4c2bc59e02a306d58332fee3fb.
Under review: the diff from ccd35818 (round 1's brief commit) to 6b580cd6db9e7d4c2bc59e02a306d58332fee3fb, i.e. the fixes for `docs/superpowers/reviews/CODEX-FINDINGS-OFFLINE-MOVE-REFUSALS-339-R1.md`.

The controller cut item 4 (app directories) from this branch (follow-up amadan #1003), so P1-2 and the directory half of P1-3 are removed, not fixed. Confirm the removal is complete (seal byte-for-byte back to main).

This is not a new review round (AGENTS.md stopping rule 1). Check only:
1. **Census:** the re-proposed overlay and card for this branch: APPROVED or REFUSED per changed unit (statusLoop, the live-link probe, its helpers, envelopes).
2. **Root and security behaviour the fixes changed:** the effective-UID 0 refusal is first, before any filesystem access; the probe reads only names in /opt/carlos/live (no stat, follow or open), bounded (4096 names read, 128 reported, 8 KiB, overflow flag) with the heartbeat kept valid; is /opt/carlos/live truly root-written only (who creates entries; can a tenant create a name there through any path)? Overflow refusal (MV-O204) cannot strand a move.
3. One line each: round 1's P1-1, P1-3 (remaining half), P2-4, P2-5, P2-6, P2-7 resolved, partly, or not.

Severity as in round 1. End with READY, READY AFTER FIXES or NOT READY. Do not edit files; no subagents; targeted tests only (GOCACHE unset).
