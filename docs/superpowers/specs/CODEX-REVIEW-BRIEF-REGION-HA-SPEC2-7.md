# Astra: region HA spec 2, round 7 (confirming)

Rev 7 answers your round 6 (`CODEX-FINDINGS-REGION-HA-SPEC2-6.md`). §19 maps both findings.

**Judge:**
1. Are A6-1 and A6-2 closed? Check against `internal/boxchoice` (draining), `internal/hostrelocate/worker.go`, and how draining is set (S1 §5).
2. Anything new. Report only new items.

Give findings P1/P2/P3 with file:line and a failure scenario. End with a verdict: ready for a plan, or not.
