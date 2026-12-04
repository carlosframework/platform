# Review findings: instance senders slice 1 plan, round 2 (Astra, gpt-6-astra, on f909e67e4)

R1 status:

- P1-1 — **Partly resolved, now P2:** standalone grant refusals are covered; create-with-addresses still lacks a concrete admission contract and distinguishing test.
- P1-2 — **Resolved:** plan enforcement handles the app before sender enumeration and the ordinary pause predicate.
- P1-3 — **Resolved:** removal recovers pending transitions before draining grants.
- P1-4 — **Resolved:** normalization precedes domain validation; successful fixtures use valid domains.
- P1-5 — **Partly resolved, remains P1:** final refresh is specified, but Task 7’s `svcrole` change is omitted from intermediate census coverage.
- P2-6 — **Resolved:** response types, CLI decoding and effective-state rendering are specified.
- P2-7 — **Resolved:** the previously missing isolation cases are now listed.
- P2-8 — **Resolved:** UX and copy review precede door and CLI implementation.
- P2-9 — **Resolved:** verification includes scoped approval and the reap waiting period.

Reviewed `f909e67e41d62fe9df15212fcf220be0d8651c25`. No files changed, tests run or subagents spawned. References below are repository-relative; “Plan” denotes the reviewed plan.

1. **P1 — Task 7: adding the role breaks the existing service-help test.**

   **Evidence:** Plan:212 adds `svcrole.Mail`, but neither Task 7 nor Task 8 includes `services.go`. Its three role lists remain explicit at `services.go:37,175–176`. `services_roles_help_test.go:33–44` compares each list against `svcrole.All()`, excluding only specified existing roles.

   **Failure scenario:** Once `mail` enters the catalogue, `TestServicesHelpNamesEveryRole` fails. Task 7’s selected package tests miss it; the later full gate encounters it.

   **Fix:** Include all three service-help lists in Task 6’s copy review and Task 7’s implementation. Run the existing root-package test.

   **Invariant:** Adding a service role updates every enforced public role catalogue in the same task.

2. **P1 — Task 7: the census still fails at an intermediate task tip. Carries R1 P1-5.**

   **Evidence:** Plan:20 identifies only Tasks 1, 5 and 8 as changing census-scoped files. Task 7 changes `internal/svcrole/svcrole.go` at Plan:212. That file is explicitly in `internal/provision/testdata/census-base-scope.txt:1472`, and its package envelope is pinned in `internal/provision/testdata/census-base.tsv:5442`. Envelope differences fail at `internal/provision/plan14_root_reads_test.go:677–679,700–713`.

   **Failure scenario:** Task 7 commits the catalogue change without refreshing its census proposal. Its tip fails `make test`, contrary to Plan:20. Task 8’s later refresh does not make Task 7 green retrospectively.

   **Fix:** Include Task 7’s `svcrole` change—and the required `services.go` change—in census claims and proposal generation before that task commits.

   **Invariant:** Every promised green task tip has fingerprints covering all its in-scope changes.

   This is the second round in the census-completeness fault family. Apply stopping rule 2: replace the manually enumerated task assumption with one enforced check that discovers census changes at each task boundary, rather than continuing package-by-package corrections.

3. **P2 — Tasks 3–4: create-with-addresses lacks the admission contract needed to preserve the refusal fix. Carries R1 P1-1 at reduced severity.**

   **Evidence:** Plan:21 requires expected refusals before writes. Plan:108 gives recovery its own admitted call, while Plan:139 delegates create’s addresses to `GrantAddress`. However, nested admission is not independent: `internal/mail/claim_gate.go:389–397` invokes nested work inside the existing admission. Its attempts accumulate in the outer operation (`claim_gate.go:163–165`), and an error after any write retains the gate (`claim_gate.go:425–427`).

   **Failure scenario:** An implementation creates the sender, grants the first address, then discovers that the second belongs to another sender. Returning the expected conflict retains the gate. The prescribed standalone-grant test does not distinguish this implementation.

   **Fix:** Specify whole-request preflight and recovery boundaries for create-with-addresses. Add production-wrapper tests for a new sender with a taken address, and a batch whose later address conflicts; after refusal, another gated mutation must succeed.

   **Invariant:** Expected business refusals do not retain the shared gate, including through composed mutations.

4. **P2 — Tasks 3, 6–7: the domain-removal refusal never reaches its required HTTP contract.**

   **Evidence:** Spec decision 13 requires a `409` naming the dependent-address count. Plan:109 introduces `ErrAddressesInUse`, but Plan:212 does not assign changes to the existing domain-removal handler, and Plan:225 omits this error. `internal/console/apimail.go:1212–1237` handles two existing refusal types, then returns a generic `502`.

   **Failure scenario:** Removing a domain used by instance addresses is safely refused internally, but the operator receives a transient-failure message telling them to retry, without the required count.

   **Fix:** Carry the dependency count in the error/result, review its copy in Task 6, and map it to `409` in the existing handler. Test grants, pending reservations and pending releases through that HTTP door.

   **Invariant:** A dependency refusal identifies the actionable conflict and implements decision 13’s public contract.

5. **P2 — Tasks 7–8: instance cap changes are unspecified and untested.**

   **Evidence:** The spec’s §5 keeps both pause and cap operator-only on the existing pause door. Plan:212 adds `host`, but Plan:232 tests only pausing. Today the cap branch always calls app-level `mail.ApplyGrant` (`internal/console/apimail.go:1608–1620`); that function reads the app record and replaces its grant (`internal/mail/walk.go:1012–1026`).

   **Failure scenario:** Adding host selection only to pause/resume leaves a request containing `host` and `daily_cap` changing the app sender’s cap, while the intended instance’s cap stays unchanged.

   **Fix:** Specify a host-scoped cap mutation that preserves address grants and pending transitions. Test cap-only and combined cap/pause requests, asserting that the app sender and sibling sender remain unchanged.

   **Invariant:** Every operator mutation carrying an instance host affects that instance sender alone.

**NOT READY**