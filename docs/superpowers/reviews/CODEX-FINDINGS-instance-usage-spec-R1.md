Reviewed `e06a5d3ed`, round 1. **Five P1 findings and four P2 findings.**

1. **P1 — §8: the memo key can expose another account’s usage.**  
   **Evidence:** [Spec:373](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:373) keys the answer by `(app, month)`. Apps are resolved within an account ([apicli.go:95](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/apicli.go:95)); the existing analytics memo includes the account sqid ([analyticsview.go:477](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/analyticsview.go:477)).  
   **Failure scenario:** Account A requests its `shop` usage and populates the memo. Account B requests its own `shop` within 60 seconds, passes authorization, and receives A’s hosts and totals.  
   **Fix:** Key the memo by canonical `(account sqid, app, month)`. Authenticate and check the hostname-history prerequisite before every cache hit. Test identical app names in different accounts.  
   **Fault family:** Tenant isolation across cached responses.

2. **P1 — §4: activating hostname history does not separate previously reused identities.**  
   **Evidence:** [Spec:140](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:140) promises answers containing only hours counted after activation, but the proposed rows contain no activation boundary and §8 sums the whole month. Before activation, an existing hostname mark permits another create ([hostsused.go:26](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/hostsused.go:26)).  
   **Failure scenario:** Counting starts while history is incomplete. An app deletes and recreates a hostname within an hour. History is then activated. The route now admits the request and returns both instances’ bytes under one host; their counts have already been combined.  
   **Fix:** Define and persist a trustworthy attribution start boundary. Exclude pre-activation buckets, including the overlapping hour, or introduce an activation epoch into counting. A current `active` mode alone cannot validate historical counts.  
   **Fault family:** Identity validity at count time.

3. **P1 — §7: the watermark includes the batch that has not been written.**  
   **Evidence:** [Spec:296](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:296) defines the watermark as the oldest pending batch’s `DrainedAt`. §5 defines that timestamp as the *end* of the batch’s counting interval.  
   **Failure scenario:** A batch drained at January 1, 00:03 contains December’s final exchanges. Its December write fails, while the current-date watermark is published as 00:03. The route can declare December complete although those exchanges remain queued.  
   **Fix:** Advance the watermark only through a contiguous sequence of fully committed batches. A pending batch must hold it at the preceding committed boundary. Test a batch spanning month-end whose previous-date write fails.  
   **Fault family:** Completeness must follow durable counts.

4. **P1 — §8: independently read totals and watermarks can describe different snapshots.**  
   **Evidence:** [Spec:354](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:354) reads monthly objects and today’s/yesterday’s watermarks separately, without defining an ordering or consistency check. §5 updates those objects separately.  
   **Failure scenario:** On January 1, the route reads December 31 before its final flush. The writer then commits the December counts and advances January’s watermark. The route reads that newer watermark and returns the older December total with `complete: true`. This remains possible after fixing finding 3.  
   **Fix:** Define a read protocol that makes the watermark valid for the returned totals—for example, capture committed watermarks first, then read their covered objects with appropriate cache rules. Test this interleaving explicitly.  
   **Fault family:** Completeness must describe the returned snapshot.

5. **P1 — §7: current box health cannot establish historical completeness.**  
   **Evidence:** [Spec:300](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:300) considers recent counting boxes; `complete` checks only their watermarks and current `not_counting`. It does not check the month’s start against `counted_since`, historical outages, or dropped batches.  
   **Failure scenario:** Counting starts December 14. On January 1, all current watermarks pass month-end and `not_counting` is empty, so December becomes `complete: true` despite its missing first thirteen days. A box that temporarily ran an older binary can similarly disappear from the warning after upgrading.  
   **Fix:** Define completeness over coverage of the requested month. Preserve gaps and late starts, and keep affected months partial even after current counting recovers. Permitted undercounts must not become claims of complete measurement.  
   **Fault family:** Historical coverage cannot be inferred from present health.

6. **P2 — §8: `hostsMode` does not establish verified hostname history.**  
   **Evidence:** [Spec:376](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:376) uses `s.hostsMode`. The existing distinction is explicit: `hostsActive` requires both active mode and a successful startup check ([hostsused.go:178](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/hostsused.go:178)). Startup verification can remain pending while the console serves.  
   **Failure scenario:** The stored mode is active, but the startup inventory cannot be verified. Usage answers are admitted before the check establishes the identity prerequisite—or discovers a breach.  
   **Fix:** Require verified active history, including on memo hits, and specify the response while verification is pending.  
   **Fault family:** Identity prerequisite enforcement.

7. **P2 — §§4, 12: the meter interface cannot express the two required host identities.**  
   **Evidence:** [Spec:158](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:158) requires a far alias to retain its request host in the old family and use an empty host in the new family. §12 keeps `Record`’s signature unchanged. The current far call supplies only the synthetic route ([assetcatch.go:1159](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/edge/assetcatch.go:1159)); that route does not carry the asset block’s attribution decision.  
   **Failure scenario:** Keeping `rt.Host` attributes the alias as an instance; clearing it also changes the old day-file key.  
   **Fix:** Specify an explicit instance-attribution input or a dedicated far-delivery recording method, preserving the legacy route independently.  
   **Fault family:** Attribution metadata lost at the meter boundary.

8. **P2 — §§6, 8, 13: the proposed sizes exceed the existing cache limits.**  
   **Evidence:** [Spec:290](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:290) estimates 1.5 MB per day for 1,000 instances. The cache retains bodies only up to 1 MiB and refuses reads above 8 MiB ([usagedays.go:47](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/usagedays.go:47)).  
   **Failure scenario:** The stated 1,000-instance case rereads settled objects on every uncached request. Larger box-wide objects can exceed the read cap and produce permanent 503s even for an app below the 10,000-instance response cap.  
   **Fix:** Reconcile object partitioning, read limits, cache capacity and supported scale. Recalculate request costs using the actual cache policy.  
   **Fault family:** Storage-size and reader-bound compatibility.

9. **P2 — §6: idle instance objects change existing economics discovery.**  
   **Evidence:** [Spec:258](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:258) requires idle boxes to write instance objects, but §6 claims `ListDirs(usage.EdgeBoxesPrefix)` remains unchanged. Existing edge-day writes skip empty flushes ([edge.go:231](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/usage/edge.go:231)); the economics sweep treats every discovered directory as evidence of metered egress ([economicspass.go:410](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/economicspass.go:410)).  
   **Failure scenario:** A box with no old edge-day object acquires a directory through an idle instance heartbeat. Economics now labels it metered although its evidence rule required an old day file.  
   **Fix:** Put the new family outside that discovery prefix, or explicitly revise and test the discovery contract. Extend T12 to include a previously empty box.  
   **Fault family:** Shared-prefix compatibility.

No P3 findings.

**NOT READY.**