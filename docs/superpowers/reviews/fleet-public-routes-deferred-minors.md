Task 1: minor (deferred): membership subquery's `fleet = ?` has no isolated regression (register away/box-2 active while home/box-2 detached; show the mutation) — fleetbox_if_test.go:72.
Task 2: minor (deferred): putForwardSQL's update list not checked against kept columns (build from one production literal checked against PRAGMA).
Task 2: minor (deferred): dns_checked_at preservation across PutForward untested.
Task 2: minor (deferred): PutForward accepts a non-fleet Region or empty Host (defence in depth only; §4.4 refuses serving).
Task 2: minor (deferred): non-forward refusal is a formatted error, not a sentinel.
Task 2: minor (deferred): brief says 51 forbidden fields; the constraint list names 50 and the code has those 50 (plan count typo).
Task 5: minor (deferred): CloseAccountUpgrades test checks the count, not the request context's cancellation.
Task 5: minor (deferred): TestForwardUpgradeIsLimitedAtTheHub `ups > 2` vacuous; 101-or-502 acceptance cannot tell admitted from other non-429; box-side upgrade exemption untested (WebSocket limit, #471).
Task 5: minor (deferred): no edge-level test of the plain HTTP plan-throttle path for a forward row.
Task 5: minor (deferred): planThrottleOf/trackUpgrade fromTunnel exemption on the box not mutation-tested.
Task 5: minor (deferred): ratelimit.go:119-121 overlong comment line.
Task 11: minor (deferred, FINAL REVIEW: same fault family as Task 6): C08's "served toward the fleet" clause is a partial copy of edge.FleetServeEligible (skips Tunnel, owner, ready); should call the shared predicate/FleetArmVerdict.
Task 11: minor (deferred): C08 treats any forward row at the host as not held, even another account's/app's/fleet's (collision-only case).
Task 11: minor (deferred): fleetFromRoutes doc comment stale; legacyFleetFromRoutes duplicates its loop; sealkey.go:201 long comment.
Task 11: minor (deferred): report noise (TestControlPlane* buildvcs; one plan9 timeout under load).
Task 12: minor (deferred): comments (hub.go:43, budget test :63, spec §7 :1356) claim phase and edge cannot disagree on owners; they can for one pass (Reload reads ListFleets itself), failing closed; reword.
Task 12: minor (deferred): budget test checks the edges-file PUT when a forward row appears, not when it goes.
Task 12: minor (deferred): counting store hides optional store interfaces (fallback paths); note in the test doc with index-off telemetry.
Task 12: minor (deferred): §6 test paragraph ambiguous about the baseline; add a clause.
Task 12: minor (deferred): census basis text for fastConvergeLoop says boxProvisionConfig; Task 14 overlay names BoxProvisionConfig.
Task 13: minor (deferred) + TASK 15 CARRY: a retired name with an existing cert is refused at HTTP (no map entry), not at the TLS handshake (wildcard cert, cert mirror, autocert cache answer without Allowed); Task 15 checks a retired name by its HTTP answer.
Task 13: minor (deferred): step 6 does not assert the catch-all alias refused after trash; step 4 rebuilds alias-pass inputs by hand (omits Region); step 3 lacks an upper bound (oks <= 6); noisy 401 on first dial and status/boxes 404; step 2 does not pin which edge drew the login form.
Task 13: final-review carry: confirm Task 6 tests cover a foreign account's record for the edges-file exclusion.

## Dispositions (branch fleet-routes-followups, 2026-10-30)

Done, test-first, each with a mutation shown where the item is a missing check:

- Task 1: membership witness, TestSetFleetBoxIfMembershipIsTheRowsOwnFleet.
- Task 2: kept columns are one production list (forwardKept), checked with ForwardForbidden against PRAGMA, and the conflict arm read back (TestPutForwardSetsEveryColumnButHost); dns_checked_at preservation; PutForward refuses a non-forward kind, an empty Host or a non-fleet Region with the sentinel ErrNotForward; the plan's list now says 50 (no committed doc said 51; the code has 50).
- Task 5: cancellation (TestForwardUpgradeCloseCancelsTheRequest); HTTP plan throttle for a forward row (TestForwardPlanThrottlePlainHTTPAtTheHub); box-side plan-throttle tunnel exemption (TestForwardPlanThrottleExemptsTheTunnelAtTheBox); rateAdmit comment rewrapped.
- Task 11: fleetFromRoutes comment; one loop (firstFleetPlacement) and TestFleetFromRoutesSplitOnForwardRows; sealkey.go comment.
- Task 12: hub.go, budget test and spec §7 now say the phase and the edge converge and fail closed; the edges-file PUT when the row goes; the counting store's hidden optional interfaces noted in the test and spec §6; spec §6 says what the baseline is. R2's "Reload's inline owner-map construction": Registry.FleetOwners, one fold for the edge and the hub.
- Task 13: catch-all refused after trash; oks <= 6; first dial after the hub's reload (no 401); the box draws the login form (metered on both edges); alias-pass inputs through FleetOwners with Region. Carry: Task 6's fpWorld already covers a foreign account's row (baj on bah's fleet) and its aliases; no change.

Not done:

- Task 5: TestForwardUpgradeIsLimitedAtTheHub's vacuous `ups > 2` and 101-or-502 acceptance, and the box-side upgrade exemption: WebSockets do not cross the tunnel (#471).
- Task 11: C08 with no fleet to name needs new copy (R2: follow-up).
- Task 11: test-report noise (buildvcs, a plan9 timeout under load): not a code item.
- Task 13: a retired name with an existing certificate answers the TLS handshake (wildcard cert, cert mirror, autocert cache) and is refused only at HTTP: a behaviour change at the TLS layer, not a minor.
- Task 13: the fleetapi store door answers 404 to a fleet box's alias-pass read of status/boxes/ (deployment route set unknown that pass). Production fleet boxes get the same answer, so the test keeps it.
- R2: Fingerprint does not hash Runtime outside fleet admission (pre-existing ActivatorOwned dependency).
