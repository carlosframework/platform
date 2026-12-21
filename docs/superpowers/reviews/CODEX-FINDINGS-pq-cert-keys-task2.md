## Task 2 review — round 1

**P1 — None.**

**P2 — `TestWildcardFitNeverOrders` cannot detect entry into autocert issuance.**

- **Evidence:** `internal/edge/wildcardfit_test.go:136–138,335–361` substitutes `innerProbe.get` for the inner chain and discards the probe. `internal/edge/certimport_test.go:152–156` confirms that the probe only increments a counter and returns an error.
- **Failure scenario:** A regression that consults the inner chain after an incompatible exact lookup, ignores its error and returns the wildcard would leave the fake CA counters unchanged. The dedicated test would pass.
- **Fix:** Retain the probe and assert the expected inner-call count for each hello. Only the ALPN challenge and imported name should increment it. Keep the fake CA counter assertions.
- **Fault family:** Covered-name certificate selection must never enter issuance.

**P3 — None.**

The production diff follows the approved selection order, preserves import and ALPN precedence and devbox behaviour, and limits exact lookups to two local reads. The fixture explicitly verifies that `modernHello` rejects the P-384 wildcard.

`git diff --check` and formatting checks passed. Targeted Go tests could not run because the sandbox blocked temporary build files and both escalation requests failed. No files were edited.

**READY AFTER FIXES**