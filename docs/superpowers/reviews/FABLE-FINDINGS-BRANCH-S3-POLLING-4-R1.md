# Branch review: s3-polling-4, round 1 of 3 (Fable)

**Verdict: READY AFTER FIXES.** No P1. Two P2s, four P3s.

Commit b63f48a7b, base 583fac44f. I read the production diff in full and sampled the test oracles. I did not read Astra's findings file.

## What I ran at tip

| Check | Result |
|---|---|
| `go build ./...`, `go vet` on the six changed packages | clean |
| Cross-builds, darwin/arm64 and windows/amd64 | clean |
| `make code-health` | PASS; release-importers 66 |
| `TestPlan14RootReadCensus` and the three task census tests | PASS |
| Every test in the new `*judgeselect*` files (provision, host, console), 20 seeds | PASS |
| Request witnesses (host, console), `TestCopySincePathInventory`, `TestJudgediffNotImportedByProduction` | PASS |

I did not run the full suites, the 200-seed sweeps or `make race`.

## P2

**P2-1. A failing judged walk now reads every record body, including for the unchanged readers.**
- **Area:** `readAllRecordsJudged`, internal/provision/lifetime_judge.go:368-391.
- **Problem:** every body is prefetched before selection, even with a nil selector. On main the walk read and judged a chunk at a time and returned at the first failing chunk. The doc at judgeselect.go:139 says a nil selector makes "the same GETs"; that is false on the failing strict path. The function's own comment admits the difference.
- **Failure scenario:** one persistently unreadable slot early in key order. Every strict walk that reads the bucket (the seed sweep with a snapshot listed, the §3.3 strict readers) then GETs all N record bodies each pass instead of stopping at the failing chunk. This is a new bucket read on a failed path that the budget does not state; only retention's is stated.
- **Fix:** prefetch everything only when `sel != nil`, and keep the chunk-at-a-time loop for nil. That also restores §3.3's "exactly as today" for those readers. Otherwise record it as a second stated exception with a witness, and correct the comment at judgeselect.go:139.
- **Fault family:** request budget; unchanged-reader equivalence.

**P2-2. The new differential tests have no rows in `.amadan/test-weights.tsv`.**
- **Area:** CI gate, .amadan/test-gate.sh:331.
- **Problem:** unweighted tests count as 0.05 s and are dealt last onto the least-loaded shard, so several can stack on one shard.
- **Evidence:** measured here at 20 seeds on a shared machine.

  | Package | Test | Seconds |
  |---|---|---|
  | console | `TestMigrationJudgeSelectionDifferential` | 111 |
  | console | `TestRunSweepJudgeSelectionDifferential` | 106 |
  | console | `TestSeedSweepJudgeSelectionDifferential` | 68 |
  | host | `TestRetentionJudgeSelectionDifferential` | 108 |
  | host | `TestReconcileSerializedJudgeSelectionDifferential` | 30 |
  | host | `TestRetentionWithoutProtectedEqualsUnion` | 17 |

- **Failure scenario:** the three console tests land on one shard, about 285 s. That is more than the whole gate's last recorded wall time (about 227 s, from the CI-speed work). It stays under the 15-minute timeout, so nothing goes red; CI just gets slower.
- **Fix:** add measured rows (one `GATE_WEIGHTS=1` push). Consider cutting the migration differential's cost of about 5.5 s per seed.
- **Fault family:** repo gate, CI runtime (brief item 6).

## P3

- **Rule 5 depends on an unchecked type assertion.** internal/rollout/replicas.go:126 reaches the activator through an anonymous `interface{ ReplicaHeld(string) bool }`. Production passes `*activator.Service` (host/rollout.go:396), so it holds today. A rename would silently drop replica policies and kept fences from `ReplicaWatched`. Add a compile-time assertion in host.
- **The code-health record can be lowered.** `Reconcile` is 792 lines against an allowance of 810; agent.go is 3090 against 3157. `make code-health-record` banks both.
- **The departure inventory accumulates stale hosts under steady filtering.** With the instance family never complete, departure_inventory.go:82-88 keeps every host seen since the last full pass. This is safe: the production consumers gate on `FreshAfter` (hadepartures_scan.go:152 and :737, hadepartures.go:60). The one unchecked read (hadepartures.go:559) runs only with `NewReader` nil, which production never has, and looks only at sidecar hosts. A comment there would stop a future consumer reading `Records` from an incomplete snapshot.
- **Selected walks widen the record-to-slot gap** from one chunk to the whole listing. The direction is safe (record before slot; a mismatch re-reads), but it costs extra retry GETs under concurrent writes. Worth a line in the release notes for reading the counter.

## Brief items, as checked

1. **Central rule.** There are four whole-set consumers and all go through `Coverage.Certifies`:
   - departure family, reconcile.go:1565;
   - admission, reconcile_filter.go:158;
   - HA ingress, haingress.go:85;
   - run sweep orphan gate, runsweep.go:155.

   I found none that escapes. The asset authority, `Lifetimes.Replace`, the forward phase and removal read only per-app or per-row state that rules 1-7 cover.
2. **Reconcile and the agent gates.**
   - Removal and forward retirement keep a row at a skipped host (reconcile.go:2638, forward.go:176).
   - The live re-scan selects every key the first scan did not skip (rule 7').
   - Rules 9 and 10 are decided before `Begin`, and a summary error gives a full pass.
   - `ReplicaWatched` covers all three observers' state, and `SetReplicaDeploy` with an empty deploy changes nothing beyond what `ReplicaHeld` reports.
   - Import journals are minted only for hosts with a local row.
3. **Console and housekeeper readers.** No decision depends on a skipped record. Retention's `eligible(pins) \ extra` equals `PruneEligible(pins ∪ extra)`, because the function only unions into its protected set and its errors do not depend on that set (release/prune.go).
4. **Harness.** Runs use independent copies. Failures are placed only on skipped hosts. The filtered selection is checked against a probe run. Log lines are compared as multisets against an allowlist. I read the moves-idle, retention, Reconcile and agent oracles: each takes its expectations from the off run or a reference, not from the filtered run. I found no way for one to pass over a regressed selected-record outcome.
5. **Request budget.** Witness pins are exact and lowered. The one gap is P2-1.
6. **Repo gates.** All pass; see P2-2 for runtime.
7. **Test seams.** None has a production setter. `JudgeAllForced` gates a baseline-only branch in host/retention.go:432 that production never takes.
