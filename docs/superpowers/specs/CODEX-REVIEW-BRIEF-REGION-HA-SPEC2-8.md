# Astra: region HA spec 2, round 8 (confirming)

Rev 8 answers your round 7 (`CODEX-FINDINGS-REGION-HA-SPEC2-7.md`). §20 maps both findings.

**Judge:**
1. Are A7-1 and A7-2 closed? Check against `internal/hostactors` (roster), `internal/boxchoice`, `internal/hostclaim/create.go`, `internal/hostops/production_create.go` and the console create door.
2. Anything new. Report only new items.

Give findings P1/P2/P3 with file:line and a failure scenario. End with a verdict: ready for a plan, or not.
