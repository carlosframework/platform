# Census and fix check: backhaul-streams-1535 (within round 2's budget; no round 3)

8a3d302 cut scope after round 2 (2026-12-02): split pools with sockets classified on the 101 is the fix; requests stay at 64 and sockets get 128 per sending edge per home box; the receiving-side aggregate budget is follow-up #1660. Merge after the P2 fixes, Astra's census check and green CI; no fourth round. Your round-2 findings: ASTRA-FINDINGS-R2.md in this directory.

Read the delta `git diff fb535ebb5dd50fd0c6fd90fbdf799350ad18cd0a HEAD -- . ':!docs/superpowers/reviews'` (it includes a merge of main; review only this branch's changes in it).

1. **Census:** verdict per unit and envelope on docs/superpowers/notes/census-proposal-backhaul-streams-1535.md, and on the group-name pin. Overall APPROVED / REJECTED.
2. **Fix check:** one line each: your R2 P2 (a 101 refused locally keeps the destination's health observation): resolved, partly, not; Fable R2 P2-1 (refuse before dialling when the stream pool is full): resolved, partly, not. Your R2 P1 is closed by the scope cut (defaults 64/128 plus #1660); confirm the defaults and docs say that.
3. A new finding only if this delta introduced it and it is unsafe (P1) or wrong (P2). Known and filed, not to be raised: a refusal at the sender's own admission on the region-HA forward path still notes status 0 (#1662; the request-pool case predates this branch).

End with one line: FIXES CONFIRMED or FIXES NOT CONFIRMED. Do not edit files; targeted tests only.
