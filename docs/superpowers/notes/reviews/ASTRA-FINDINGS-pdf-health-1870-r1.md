# Astra findings: pdf-health-1870, round 1

Reviewer: Astra (codex CLI), commit 5875f2e2b01a7a91a81b41b135015755f6109fbf, brief
`CODEX-REVIEW-BRIEF-pdf-health-1870.md`. Verbatim below; dispositions at the end.

---

## P1

None.

## P2

**1. Authentication parity — GET skips the demo-app restriction.**

- **Evidence:** `internal/console/apipdfhealth.go:26–35` calls `apiAccountApp`, but `internal/console/apicli.go:89–94` checks `demoMutationRefusal` only for methods other than GET and HEAD. `internal/console/demo_domains.go:20–32` refuses demo apps.
- **Failure scenario:** An authenticated member of a demo app's account can receive a successful GET health response when POST health and rendering would both return 409. The probe therefore reports the door as available when the app cannot render.
- **Fix:** Apply the same demo restriction to both health methods and add a parity regression test.
- **Fault family:** Health and render eligibility must agree.

**2. Refusal breakdown — counts do not share a database snapshot.**

- **Evidence:** `internal/console/apisystem.go:263–274` reads the summary and breakdown separately. `internal/console/pdfrenders.go:82–104` executes the two breakdown queries separately again.
- **Failure scenario:** Refusals recorded between queries can make the sum of the reason counts exceed `refused_24h`, or make the app breakdown disagree with the reason breakdown.
- **Fix:** Execute all three queries within one read transaction, using the same cutoff. Finish the transaction before probing the engine.
- **Fault family:** Operator statistics must describe the same population of rows.

## P3

**3. Shared engine probe — concurrency test does not guarantee overlapping requests.**

- **Evidence:** `internal/console/apipdfhealth_test.go:202–221` closes the engine's release channel immediately after launching the request goroutines.
- **Failure scenario:** The test can pass entirely through sequential cache hits without exercising the waiting branch at `internal/console/apipdfhealth.go:60–67`.
- **Fix:** Add deterministic coverage of an in-flight probe, cancelled waiters, timeout, address changes and panic cleanup.
- **Fault family:** Shared probe completion and waiter liveness.

*Test verification:* The permitted targeted PDF test command could not start because Go attempted to update `go.mod` on the read-only filesystem. No tests were reported as passing or failing; the findings above are from source inspection.

## Census verdict — envelope `.`

**APPROVE** — commit `5875f2e2b01a7a91a81b41b135015755f6109fbf`.

- `system.go:919–988`: adds an output-mode flag and formats the existing API response. No additional filesystem reads, command execution or root authority.
- `system_pdf_api.go:48–68`: retains the existing fixed `/api/cli/system/pdf` GET, HTTP status check and JSON decoding. The underlying bounded response reader remains unchanged (`apimode_limit.go:48–77`).
- `system_pdf_copy.go:6–34`: static labels and a string lookup only.
- Record-write census re-pins are justified. The declarations at `internal/console/routedecls.go:1257–1263` and policies at `internal/console/linkedpolicy.go:296–298` add no new record-writing operation. The existing PDF INSERT retains its account/app scope (`internal/console/pdfrenders.go:26–34`).

No root-read disposition changes or weakened root trust boundary found.

**READY AFTER FIXES**
---

## Dispositions (author)

No P1, so the review stops here (AGENTS.md, Stopping rules 1).

- P2-1 (GET health skipped the demo-app refusal): fixed. `handleAPIPDFHealth`
  applies `demoMutationRefusal` on GET and HEAD too; `TestPDFHealthDemoAppParity`.
  The fix only adds a refusal.
- P2-2 (counts from separate snapshots): fixed. `Store.PDFRenderStats` reads the
  outcome counts and both breakdowns in one read-only transaction; the
  claims-mode probe for `GET /api/cli/system/pdf` passes with it.
- P3-3 (probe concurrency test did not force overlap): done anyway, cheaply.
  `TestPDFEngineCheckWaitersShareTheProbe` holds the probe in flight, checks a
  cancelled waiter returns at once, that a waiter gets the shared answer, and
  that another address is not answered from the cache.
- Census, envelope `.`: APPROVE at 5875f2e2b. The P2 fixes touch only
  `internal/console`, outside the root census scope, and change neither
  re-pinned write-census unit.

## Scoped fix check (author ran it, not a new round)

Astra read only `5875f2e2b..90133266d` and confirmed both P2 fixes and the
unchanged census: **FIXES CONFIRMED** (demo refusal matches a render's and
weakens nothing; one read-only transaction, all queries on the tx handle;
no root-scope or write-census change). Census verdict recorded on #280.
