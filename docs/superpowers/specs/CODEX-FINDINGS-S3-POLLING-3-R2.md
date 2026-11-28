Reviewed rev 2 at `995fb3c8a5d207b06f956bc1a78b5ab74e3c39d1`. Read-only; no files changed.

| Round 1 finding | Verdict | Reason |
|---|---|---|
| 1. Retired lifetime remains serving | **NOT ADDRESSED** | The journal still permits stale slot reuse; findings 1–3 below. |
| 2. Missing bulk readers | **NOT ADDRESSED** | The three named readers were added, but recurring walks remain excluded; finding 5. |
| 3. Owned environments in S2 | **ADDRESSED** | Environment-aware equality/order, forced inline publication and regression tests are specified at [spec:245](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:245). |
| 4. Closed metrics hours change | **NOT ADDRESSED** | ETags remove the immutability assumption, but ten-minute revalidation still violates A3; finding 4. |
| 5. Inactive-box rediscovery | **ADDRESSED** | Per-box raw listings provide bounded rediscovery under an existing name at [spec:259](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:259). |
| 6. Unreachable request ceilings | **NOT ADDRESSED** | Cold/backstop accounting improves, but the zero-LIST target still excludes retained work; finding 6. |
| 7. Whole-process fake-clock harness | **ADDRESSED** | Direct pass witnesses at [spec:274](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:274) remove the lifecycle dependency. Counter/fake capability preservation remains a separate problem below. |

1. **P1 — Trimming an unresolved intent breaks the lifetime fence.**  
   **Invariant: every slot write remains detectable until readers can safely cache its result.** [spec:154](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:154) discards entries solely by age; [spec:179](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:179) relies on retained intents.

   A writer appends H’s intent at sequence 1, then stalls before its slot PUT. Other hosts produce 1,024 entries, removing H’s intent. A reader now reads H’s old live slot and caches it at sequence 1025, above the floor. H’s retirement PUT then lands and the console dies before `done`. The next pass sees neither an intent nor a newer entry and reuses the live slot indefinitely while the journal remains unchanged.

   Successful journal CAS retries do not prevent this sequence. S3’s strong consistency applies to individual objects; it does not make the journal and slot a transaction. [https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html#ConsistencyModel](https://docs.aws.amazon.com/AmazonS3/latest/userguide/Welcome.html#ConsistencyModel)

   **Required:** Preserve unresolved operations independently of bounded history, or fence their ability to write before removing them. Test suspension before step 2, journal overflow, then retirement and death before step 3.

2. **P1 — Per-event refresh can stamp old slot bytes with a newer journal sequence.**  
   **Invariant: a cache sequence must not certify mutations the slot read preceded.** [spec:204](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:204) refreshes entries using the most recent bulk journal sequence without defining when that sequence is captured.

   A per-event GET reads H’s live slot, but its response is delayed. Retirement and `done` land. Another bulk read advances the shared journal sequence to that `done`. The delayed response then replaces H’s cache entry with the old live body stamped at the new sequence. Subsequent passes accept it.

   **Required:** Bind the sequence before issuing the slot GET, define concurrent cache replacement rules, and test delayed responses across retirement. Alternatively, keep per-event reads out of the bulk cache.

3. **P1 — The rollback guard cannot run in the binary it must guard.**  
   **Invariant: caching is enabled only while every possible slot writer journals.** [spec:218](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:218) requires a pre-S1 console to understand `writer_build`, refuse startup, and implement `CARLOS_SLOT_JOURNAL=off`. That binary contains none of those checks. Its writer still directly calls `Put` at [lifetime.go:104](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/provision/lifetime.go:104).

   After rollback, the S1 journal remains present while unjournalled retirements occur. A new console’s first append also proves nothing about an older console still running.

   **Required:** Specify an enforceable deployment/write-admission gate outside the old binary, including draining older writers before enabling caching. A preparatory compatible release is another option, provided the supported rollback floor is enforced.

4. **P2 — Ten-minute listings make metrics staler than today.**  
   **Invariant: A3 preserves existing metrics freshness.** [spec:266](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:266) allows closed-hour corrections to wait ten minutes, then claims A3 holds because the current hour is fetched each sweep.

   A final previous-hour flush just after a listing remains invisible until the next listing. Today the next refresh reads that hour at [metricsview.go:573](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/metricsview.go:573). Returning inactive boxes likewise wait for rediscovery before their current hour is fetched.

   **Required:** Revalidate at the existing refresh cadence, provide a reliable change/finalization signal, or explicitly obtain acceptance for a weaker A3.

5. **P2 — Recurring bulk walks remain classified as per-event work.**  
   **Invariant: the reader inventory covers recurring slot costs.** The appendix at [spec:366](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:366) leaves these outside S1:
   
   - The enabled migration worker walks every record at [lifetimes_migrate.go:474](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/lifetimes_migrate.go:474), including when nothing needs migration. Its idle interval is ten minutes at [lifetimes_migrate.go:430](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/lifetimes_migrate.go:430).
   - Alias reconciliation invokes judged label counting at [aliases.go:711](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/domains/aliases.go:711). Shared labels cause per-host observations at [claims.go:438](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/domains/claims.go:438), including from the recurring instances loop.

   **Required:** Include these walks in the cache/budget inventory, or explicitly retain and budget their live reads. They are not solely event-triggered costs.

6. **P2 — S4’s zero-LIST ceiling still excludes unavoidable requests.**  
   **Invariant: witnesses account for all retained work within their stated boundary.** [spec:285](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:285) targets zero LISTs between metrics listings, but each complete metrics sweep also calls `sweepAlerts`, whose unconditional LIST is at [metricsview.go:1011](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/metricsview.go:1011). This happens even with no alert objects.

   **Required:** State ceilings per reader and key class, including alert reads and listings. If zero means only `metrics/boxes/` listings, say so and pin the remaining requests separately.

7. **P2 — A Store wrapper neither preserves capabilities nor counts actual S3 requests.**  
   **Invariant: instrumentation preserves behavior and measures the requests being budgeted.** [spec:293](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/docs/superpowers/specs/2026-11-27-s3-polling-3-design.md:293) specifies wrapping the store. Existing instrumentation deliberately avoids this because optional interfaces affect behavior: [perfs3.go:15](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/console/perfs3.go:15).

   The existing counting fake explicitly hides `ConditionalGetter`, `ETagLister` and other capabilities at [fleet_forward_budget_test.go:98](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/host/fleet_forward_budget_test.go:98). Reusing it unchanged would bypass S3’s proposed ETag path. Store-call counts also miss pagination, SDK retries and internal change-index requests. The agent opens separate stores in loops, including [agent.go:4690](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/s3-polling-3/internal/host/agent.go:4690).

   **Required:** Count production requests at the HTTP transport with shared process totals across constructors. Make witness fakes preserve and count the optional operations exercised by production.

The lifetime-revocation family has failed in both rounds. Under stopping rule 2, choose a gate keeping reads live, cut S1 caching, or enforce one centralized cache-validity invariant with a randomized protocol simulation before another fix round. I recommend the centralized invariant approach.

**NOT READY**