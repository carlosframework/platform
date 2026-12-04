# T4 review, round R2 (Astra, gpt-6-astra, on 891562cf9)

- R1 P1-1 — **Partly resolved:** eligibility now runs inside each CAS attempt; the requested interleaving regression tests remain missing.
- R1 P1-2 — **Resolved:** daily enforcement preserves rate holds, and automatic resume excludes them.
- R1 P1-3 — **Resolved:** switching modes no longer carries the app sender’s cap hold into `InstancesPause`; instance senders retain their own caps.

**P2 — The new tests do not exercise the repaired races.**

Evidence: [perinstance_test.go:145](internal/mail/perinstance_test.go:145) installs the replacement before calling the conditional setter and supplies a test-written predicate. It never exercises `resumePlanInstancesPause`. Similarly, [planmail_instance_test.go:132](internal/console/planmail_instance_test.go:132) installs the daily hold before hourly enforcement begins.

**Failure scenario:** moving the console’s eligibility checks outside the mutation again, or failing to recheck after a CAS conflict, could restore the original races while these tests still pass.

**Fix:** add deterministic store-hook tests through the production console helpers: replace the hold after resume’s initial read; install a daily hold after hourly enforcement’s initial read; force a CAS conflict and verify the retry preserves the replacement.

**Invariant:** automatic mutations preserve newer or stronger holds, including across CAS retries.

No remaining P1 found in the fix diff. Apply the P2 without reopening review under the stopping rule.

Formatting checks passed for the changed Go files. Focused tests could not start because Go attempted to update `go.mod` in the read-only sandbox. No files were edited or full suites run.

**READY AFTER FIXES**