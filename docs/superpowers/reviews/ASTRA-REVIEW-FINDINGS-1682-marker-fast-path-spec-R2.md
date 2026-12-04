- **Astra R1 P1-1 — Resolved:** the digest binds record-local admission fields to reconcile’s observation.
- **Astra R1 P1-2 — Resolved:** account/app are included, preventing substitution of the skipped duplicate record.
- **Astra R1 P1-3 — Resolved:** partial passes revoke scanned hosts excluded by the instance loop.
- **Astra R1 P1-4 — Partly:** the stated ordering is guarded; the reverse ordering still cancels a newer session. Finding 2.
- **Astra R1 P2-5 — Partly:** request reads are bounded; pickup CAS and interrupted-run cleanup remain unbounded. Finding 4.
- **Astra R1 P2-6 — Partly:** request accounting and the host cap improved; the latency claim still omits substantial work. Finding 5.
- **Fable R1 P1-1 — Partly:** record mutations are covered; a collision introduced through another record is not. Finding 3.
- **Fable R1 P2-2 — Partly:** session ordering remains incomplete. Finding 2 carries Astra’s existing P1 severity.
- **Fable R1 P2-3 — Resolved:** the spec includes judged reads and explicitly falls back above 512 hosts.
- **Fable R1 P2-4 — Resolved:** journal errors explicitly refuse fast pickup; eligibility publication uses final `readFailed`.

Reviewed commit `b5511edfe0eb3add7cf1795f50ac6014017e9188` against `1f8c8874a`. References below were verified against that commit. Concurrent changes to `agent.go` and new fast-path files are excluded. No files edited, subagents spawned, or tests run. The pinned diff passes `git diff --check`.

1. **P1 — Normal marker admission invalidates the eligibility digest.**

   **Evidence:** [markers_eligible.go:83](/home/paulca/.cache/p1682-m2/internal/provision/markers_eligible.go:83) clears only `ActiveRun` and `Interactive`. `RecordSeq` remains serialized ([provision.go:51](/home/paulca/.cache/p1682-m2/internal/provision/provision.go:51)), and every write advances an existing counter ([record_sequence.go:167](/home/paulca/.cache/p1682-m2/internal/provision/record_sequence.go:167)). Both marker setters use this writer. Run admission also updates/prunes `RunKeys` ([run.go:204](/home/paulca/.cache/p1682-m2/internal/provision/run.go:204)).

   **Failure scenario:** Reconcile caches a record at sequence N. The console admits a run or session, writing sequence N+1. The fresh record fails `Matches`, although its admission-relevant state is unchanged. Pickup waits for reconcile—the delay this feature must remove. Keyed runs can fail the digest comparison even without sequencing.

   **Fix:** Define an explicit admission projection that tolerates marker-write metadata changes while preserving all admission predicates, including predicates involving sequence values. Test actual `SetRecordRun` and `SetRecordInteractive` writes on sequenced records, plus keyed runs. The current [test:111](/home/paulca/.cache/p1682-m2/internal/provision/markers_eligible_test.go:111) only replaces pointers in memory and misses these writes.

   **Fault family:** Eligibility must remain usable across legitimate marker admission.

2. **P1 — A delayed fast-path read can still replace a newer ordinary-pass session.**

   **Evidence:** Ordinary `pass()` checks `fast` but never records its own newer observation ([interactive.go:200](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:200)). `considerNow()` unconditionally calls `consider`, even when `stale(rec)` is true ([interactive.go:227](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:227)). Accepted sessions replace the active host session, whose cancellation happens before dialing ([interactive.go:376](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:376), [interactive.go:451](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:451)).

   **Failure scenario:** The fast path reads A, then waits on another read or the worker lock. The console clears A and admits B; A’s grant deletion remains pending, which [apiinteractive.go:607](/home/paulca/.cache/p1682-m2/internal/console/apiinteractive.go:607) permits. Reconcile notes B and the ordinary pass starts it. The fast path then dispatches unseen, unexpired A. Nothing remembers B for ordering purposes, so A cancels B. The spec’s assertion that fast-path records are always fresher is false.

   **Fix:** Enforce ordering in one shared dispatch wrapper used by both entry points, recording observations from both and refusing stale dispatches. Add deterministic tests for both orderings with valid grants, asserting that the newer session survives. The current test covers only `note(A) → considerNow(B) → pass()`.

   **Fault family:** Stale observations must not replace newer session state. **Repeated from round 1.**

3. **P1 — Another record can introduce a hub collision without changing the eligible record’s digest.**

   **Evidence:** Collision detection depends on both `sc.fleet` and `sc.recs` ([reconcile.go:1835](/home/paulca/.cache/p1682-m2/internal/provision/reconcile.go:1835)); the instance loop skips colliding hosts before noting markers ([reconcile.go:1901](/home/paulca/.cache/p1682-m2/internal/provision/reconcile.go:1901)). The fast path rechecks only journal and tombstone state outside the candidate record ([spec:34](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:34)). Legacy records without slots can pass the judge ([lifetime.go:127](/home/paulca/.cache/p1682-m2/internal/provision/lifetime.go:127)).

   **Failure scenario:** A hub has an eligible legacy instance record A and its provisioned route. Another app gains a fleet record B naming the same host. A remains unchanged except for its marker; its digest, judged read, journal and tombstone checks all pass. Before reconcile publishes the collision, the fast path acts on A. A fresh reconcile would skip it. The partial-pass revocation fix only helps after that pass finishes.

   **Fix:** Require current evidence for cross-record admission decisions, or explicitly exclude collision-capable cases from fast dispatch when that evidence is unavailable. Test adding the conflicting record while reconcile is blocked, leaving A unchanged.

   **Fault family:** Cached admission must account for dependencies outside the selected record. **Repeated from Fable round 1 P1.**

4. **P2 — Store operations still hold `passMu` without a deadline.**

   **Evidence:** The new request timeout ends immediately after `ReadRequest` ([runs.go:281](/home/paulca/.cache/p1682-m2/internal/host/runs.go:281)). The subsequent bucket pickup passes the original context into `SetRecordRun` ([runrelay.go:68](/home/paulca/.cache/p1682-m2/internal/host/runrelay.go:68)); its GET and PUT add no deadline ([provision.go:1166](/home/paulca/.cache/p1682-m2/internal/provision/provision.go:1166)). `closeInterrupted` likewise performs listing, result reads/writes and a record update using the original context ([runs.go:431](/home/paulca/.cache/p1682-m2/internal/host/runs.go:431)).

   **Failure scenario:** A pickup CAS GET stalls after the bounded request read succeeds, or interrupted-run cleanup stalls. The worker retains `passMu`, blocking both fast dispatch and the ordinary backstop. This contradicts [spec:45](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:45).

   **Fix:** Bound every store operation reachable while holding the worker lock, including both branches above. Test stalled CAS and cleanup operations, followed by successful dispatch.

   **Fault family:** Bounded progress while sharing worker locks. **Repeated from round 1.**

5. **P2 — The 512-host latency estimate excludes marker processing and serialized dispatch.**

   **Evidence:** [spec:58](/home/paulca/.cache/p1682-m2/docs/superpowers/specs/2026-12-04-marker-fast-path-design.md:58) derives approximately two seconds from raw reads alone. Matching markers require additional judged/tombstone reads. Interactive dispatch processes records sequentially ([interactive.go:227](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:227)), including one grant GET each ([interactive.go:338](/home/paulca/.cache/p1682-m2/internal/host/interactive.go:338)).

   **Failure scenario:** At the spec’s illustrative 50 ms per GET, 512 pending sessions require about 25.6 seconds of serialized grant reads alone. Slow unrelated candidates add further delay. The single-host test in the spec does not establish the claimed bound.

   **Fix:** State a latency target that includes marker density, dispatch and slow reads; add a many-host acceptance test. If the one-tick target remains, define scheduling and workload limits that meet it.

   **Fault family:** Pickup latency must account for total scan and dispatch work. **Repeated from Astra round 1 P2-6.**

6. **P2 — A joining dry run changes eligibility.**

   **Evidence:** [reconcile.go:1477](/home/paulca/.cache/p1682-m2/internal/provision/reconcile.go:1477) clears the set before checking `DryRun`. The dry-run guard exists only in `eligiblePass.finish`, which this path never reaches ([markers_eligible.go:129](/home/paulca/.cache/p1682-m2/internal/provision/markers_eligible.go:129)).

   **Failure scenario:** A joining dry-run pass receives a populated shared set and empties it, disabling fast pickup despite the promised no-change behavior.

   **Fix:** Preserve the set for joining dry runs; add the combined `Joining=true, DryRun=true` test.

   **Fault family:** Dry runs must not mutate published eligibility.

No P3 findings.

The repeated admission and session-ordering findings trigger [AGENTS.md:54](/home/paulca/.cache/p1682-m2/AGENTS.md:54): “Two rounds in the same fault family: stop fixing.” Before another incremental fix, Paul’s choices are to gate unsupported cases with an operator report, cut the affected fast-path coverage, or enforce each invariant in one shared place with a guard test or simulation. I recommend shared dispatch ordering for sessions and an explicit admission gate wherever current collision evidence cannot be established.

**NOT READY**
