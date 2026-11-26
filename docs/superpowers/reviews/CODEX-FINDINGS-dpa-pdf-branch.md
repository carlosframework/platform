Reviewed `cc6c77b2..0552118dc0ed3d01fdcd939b09122ae1ce04ddd4` within the brief’s exclusions. No P1 findings.

1. **P2 — Disabled PDF route can return 500 instead of 404.** [dpapdfroute.go:67](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-pdf/internal/console/dpapdfroute.go:67)  
   With `PDFEngine` empty, the handler still loads the acceptance, document and letterhead. A failed DPA query or missing referenced row therefore returns 500 before reaching the disabled-feature check. The plan requires a plain 404 when no engine is configured.  
   **Fix:** Check `PDFEngine` immediately after successful membership gating, before `dpaLiveRecord`. Add coverage showing disabled downloads remain 404 when a DPA read would fail.  
   **Fault family:** Disabled-route refusal ordering.

2. **P3 — “Writes nothing” overstates the route’s behaviour.** [dpa_pdf_census_test.go:13](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/dpa-pdf/internal/provision/dpa_pdf_census_test.go:13)  
   On PDF failure, `renderDPARecord` calls `accountPage`, which updates the last-account pointer. The claim fixture repeats the same broad assertion. This does **not** invalidate the record-write classification: neither path writes app records, sidecars or bucket objects.  
   **Fix:** Narrow the comments to those protected records and acknowledge normal page-rendering side effects.  
   **Fault family:** Accuracy of census explanations.

Deferred-minor triage:

- **Before merge:** Fix the disabled-engine ordering above.
- **Keep the planned final witness:** Inspect every printed page after the logo-plus-entity header change. Source inspection cannot establish clipping or pagination.
- **Follow-up only:** Exact-cap and rejected-engine-URL tests; making Print primary on the 502 page; correcting “writes nothing.”
- **No required change:** The mutable deadline is confined to sequential tests; production initializes the client; displaying escaped pending flash errors is acceptable.

The canonical-body check, data-URI logo construction, escaped base URL, accepted IDs, filename sanitization, and production client’s proxy/redirect restrictions look sound. The census digest matches `routeDecls`, its classification guards remain intact, and the parity and route inventories include the new route.

Formatting and diff-whitespace checks passed; the new census file passed a targeted gitleaks scan. Targeted Go tests could not start because the read-only sandbox denied Go’s temporary build directory. No files were changed.

Round 1 has no P1: apply the P2 fix without reopening the review, subject to the repository’s scoped post-fix checks.

**READY AFTER FIXES**