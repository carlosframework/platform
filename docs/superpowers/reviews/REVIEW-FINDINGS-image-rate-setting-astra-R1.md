# Image rate settings (#2139): Astra review, round 1

## Findings

**P1 — None.**

**P2 — A leading `+` bypasses the malformed-setting warning.** With `CARLOS_IMAGE_RATE_SIGNED=+20/60`, `strconv.Atoi` accepts `+20`, so the box arms at `20/60`. The strict parsing rule calls for one warning naming the setting and the signed fallback, `5/20`. Require ASCII decimal digits in each component before conversion. Add `+20/60` and `20/+60` to the parser table, which already checks both settings independently. [imagerate.go:82](internal/edge/imagerate.go:82) · [imagerate_test.go:41](internal/edge/imagerate_test.go:41)

**P2 — The tests miss the shared 32-waiter boundary.** The implementation counts by app alone, as required. The raised-rate test reaches 32 using only signed requests, and the mixed test reaches only 28. Both would still pass if signed and unsigned requests each got 32 places. Add a case with all slots held and sufficient tokens in both buckets. Queue 16 signed and 16 unsigned requests for one app, assert that request 33 of either kind is refused immediately, and verify another app can still queue. [imageadmit.go:150](internal/edge/imageadmit.go:150) · [imagerate_test.go:156](internal/edge/imagerate_test.go:156) · [imagerate_test.go:188](internal/edge/imagerate_test.go:188)

**P3 — None.**

## Census verdicts

Reviewed `70022bf0a..2d7232f36`, the range named by the brief at `23828ef6b`. All three units retain their `accepted-legacy` disposition. The diff adds no root read.

| Unit or envelope | Verdict | Evidence |
|---|---|---|
| `internal/edge/imagearm.go` · `Edge.EnableImageResize` | Approve | The existing arming checks and `imagesOnce` still guard the single admission. Rates are passed by value. Both `c.Open` references still concern the key-opener callback. [imagearm.go:44](internal/edge/imagearm.go:44) · [imagearm.go:52](internal/edge/imagearm.go:52) |
| `internal/edge/imagearm.go` · `type ImageResizeConfig` | Approve | `Rates` adds four integers. The recorded `Open` site remains a callback field. [imagearm.go:20](internal/edge/imagearm.go:20) · [imagerate.go:24](internal/edge/imagerate.go:24) · [imagerate.go:34](internal/edge/imagerate.go:34) |
| `internal/host/imagearm.go` · `armEdgeImageResize` | Approve | The resize and cache gates, key opener, and pinned-engine check still precede arming. After helper retries finish, the function reads two fixed environment names and logs each reported fallback once after handoff. [imagearm.go:85](internal/host/imagearm.go:85) · [imagearm.go:102](internal/host/imagearm.go:102) · [imagearm.go:121](internal/host/imagearm.go:121) |
| `internal/edge` envelope | Approve | Unset rates resolve to `2/10` unsigned and `5/20` signed. Refill and sweep use the same admission’s limits for the same bucket kind. Under one lock, grants leave the list before counting, and refusal removes the ungranted waiter. [imagerate.go:36](internal/edge/imagerate.go:36) · [imageadmit.go:262](internal/edge/imageadmit.go:262) · [imageadmit.go:291](internal/edge/imageadmit.go:291) · [imageadmit.go:120](internal/edge/imageadmit.go:120) · [imageadmit.go:224](internal/edge/imageadmit.go:224) |
| `internal/host` envelope | Approve | Production passes `os.Getenv` from the edge service, which loads the root-owned `host.env` and runs as `carlos`. Neither tenant configuration nor visitor input supplies either rate. [agent.go:1340](internal/host/agent.go:1340) · [carlos-edge.service:31](internal/host/units/carlos-edge.service:31) · [carlos-edge.service:70](internal/host/units/carlos-edge.service:70) |

`git diff --check` passed. The focused Go tests could not start because the read-only sandbox prevented Go from creating its build directory. The census approvals cover the reviewed tip; the parser fix needs an updated `internal/edge` envelope check.

READY AFTER FIXES
