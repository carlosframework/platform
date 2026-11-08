# Plan: DR-5, departures that finish when nobody serves the pool

Spec: `docs/superpowers/specs/2026-10-26-region-ha-without-claims-design.md` §7.5 (rev 6.5).
Branch `fix/region-ha-dr5`, worktree `.claude/worktrees/region-ha-dr5`. Ledger and scratch: `~/.cache/region-ha-dr5/`.
No release, no live boxes, no infra.

## Task 1: the N6 reproduction (red first)

`internal/host/hadepartures_dr5_test.go`, on the `g3Departure` harness (real `armHADepartures`, real lock fixture, real record store, real journal; only time and the queue are faked).
- Two group members, both terminated and enrolled at T (proof time). Self is a fixed box with no named pools (`CARLOS_POOLS` unset).
- Records in pool `ha`, HA, born on the members. Member A is the releaser of two of them (clean markers, generations as in N6). Member B holds nothing. Some shared-pool records exist too.
- The departure view (`Controller.Tick`) holds self (`served_pools ["shared"]` form as published), A and B (`served_pools ["ha"]`).
- Inventory rounds run only when requested, through the real `inventoryNudger` with the fake clock, and each takes 20 s of walk. Steps run every 30 s as `work` does. Churn: one record write per 30 s, as in N6.
- Assert: both departures `complete`, both edges files and both status snapshots 404, both queue messages acked, all within 3 min of T; no adoption of a pool `ha` host; their locks unchanged byte for byte; no page.
- Assert steering unchanged: `steering.ConvergeDeployment` on a fake Route 53 with the edges files before and after makes the same record set (no change batch after retirement).
- Today: A's departure never completes (fails on the rule), and B's takes more than 3 min under this model (fails on timing). Record both numbers in the ledger.

Negative cases in the same file:
- a surviving peer in scope publishes `served_pools` with `ha`: A's departure stays blocked (today's behaviour);
- a peer with missing or malformed `served_pools`: blocked;
- an incomplete departure view: blocked;
- a held, unexpired lock naming A: waits until expiry, then unserved; never before;
- a host whose placement differs from self's: still blocked (rule 2);
- the rescan finds an unserved host's lock changed to a new owner: successor path as today.

## Task 2: the unserved rule (spec §7.5 rules 1-3)

- `hadeparture.BoxObservation` gains `ServedPools []string` and `PoolsKnown bool`; `edge.homeMap.departureView` fills them from the fold's `served_pools` (`PoolEvidence.Pools()`).
- `ScanPass`: when `CanAdopt` is false, test `CanAdopt` again with the policy's pools set to the host's pool. If that passes and `c.unserved(ctx, d, h)` holds, fall through to the existing expiry wait instead of blocking. After the wait, record `Result = "unserved"`, keep the visit resolved, log `ha_departure_unserved departure=… host=… pool=…`, and skip the import.
- `c.unserved`: the view is complete; every peer in scope either publishes known pools without the host's pool, or resolves (`Identities.Resolve`) to a box with an enrolled departure in the journal. Self is excluded (rule 2 covers it).
- Rescan: a matching host already recorded `unserved` with the same lock generation stays resolved if `c.unserved` still holds; otherwise it blocks as today.
- The completion line counts only imported hosts.

## Task 3: timing (spec §7.5 Timing)

- `step`: call `ScanPass` until it reports no due departure, at most 8 times, within the step's context.
- `inventoryNudger.request`: a request inside the 60 s spacing records `pending` and arms one timer for the end of the spacing; `begin` is unchanged, so the spacing and the three-round limit hold. Unit tests on the nudger with a fake clock.
- `ScanPass`: when a clean adoption pass sets `Rescan`, the next attempt is now, not +30 s.

### S3 requests (8a3d302 condition 2)

No new periodic S3 request. The unserved rule reads only the in-memory departure view and the local journal. The step loop scans only departures already due. Per departure, as before: one lock LIST per walk (one page per 1,000 locks) plus one GET per in-scope lock, for the adoption walk and the rescan (two walks); then at finalize one edges GET, one conditional DELETE, one index write, one status GET and one DELETE. The rescan now starts at once rather than 30 s later; its requests are the same. The deferred inventory round replaces a dropped one: rounds stay at most one per 60 s and three per piece of evidence, so a departure costs at most three early rounds, as before.

## Task 4: gates

- Targeted tests: `go test ./internal/host/ -run 'Departure|HADeparture|Nudger' -count=1`, `./internal/edge/ -run Departure`, `./internal/hadeparture/`.
- Cross-compile check for darwin and windows (`internal/host` builds there).
- Astra review of the branch (`codex -m gpt-6-astra -c model_reasoning_effort="high"`), at most three rounds, stop at the first round with no P1.
- Census card (`make census-card`, `make census-propose`), verdict on #280.
- CI green on the tip; origin/main an ancestor.
- Merge under the region HA standing approval: squash with `-expect`, subject under 80 characters.

## Out of scope

- A new pool server scanning for unserved hosts: G5 item on #421 (8a3d302 condition 3).
- Retiring leftovers in a region with no HA box left (dev g-428c05c1): hand step and switch-off card rule, runbook on a separate docs branch after this merges (8a3d302).
- Any page or operator text: the new line is a diagnostic.
