# Code review findings: never saved, round 2 (#1969)

Reviewed: `2619fd6f5..dd8e4bd08`. Astra 6.3 (high): NOT READY, 6 findings.
Fable, on the start rule: READY, 3 minor points. Neither found a way to break
INV: the build in finding 1 is a verified stateless one.

| # | Finding | Answer |
|---|---|---|
| 1 | The second attempt of a rescue passes as a planner's recovery, so a hold or pin set between the attempts is ignored | **Fixed.** The attempt is marked as a rescue and has none of a recovery's exemptions. The final record check also refuses it under a pin to another build. |
| 2 | Records of a label used again stay behind after an accepted detach | **Fixed.** The gate puts the box's labelled mark back when records name it, so the pass after the detach moves them. Once marked, a detach that is refused for another reason asks for `--terminated`, as for any labelled box. |
| 3, Fable | The first sweep can go on without end on one list of rows | **Fixed.** It makes at most one sweep per hundred rows. |
| 4 | `--accept-no-saved-copy` over a lost answer | **Fixed.** The command keeps the first list it accepted; an instance that is not on it stops the command. The same list again is accepted again. |
| 5 | A box whose clock is ahead is left out of the comparison | **Fixed.** Such a report makes an undecided move unknown. |
| 6 | "until it is updated" can be false | **Fixed.** The line now says which boxes do not report saved copies and to check that they run and are up to date. In Paul's copy review. |
| Fable | A dead box from before this release makes every undecided move unknown, and is not named | **Fixed.** It is named with the line above. |
| Fable | A box too large for its heartbeat has every instance named | **Accepted.** It takes a few thousand single-copy instances on one box, and the other choice is a heartbeat nobody can read. |

## Astra 6.3

### P1 — Blocking

**1. A rescue retry can override a newly held build.** `internal/activator/stateless.go:351`, `internal/activator/activator.go:2675–2681`, `internal/activator/wakecheck.go:259–263`

The first attempt verifies stateless v2, which is also the row's good build. Before the retry, a pin to v1 reaches the registry and root installs v1. The retry reads the new held target, but `heldIdentityOK` admits v2 because the synthetic plan looks like a planner recovery. `recoverySelection` then gives v2 the recovery exemption at execution. No planner actually chose that recovery.

The new tests cover a stale registry and a retained good build separately. Combine them with a changed target between attempts.

**Fix:** Distinguish rescue retries from planner recoveries. Require the retry's held target and final record pin to match the captured build, without the recovery exemption.

### P2 — Should fix

**2. A reactivated label can leave records stranded after an accepted detach.** `internal/console/nosavedcopy.go:258–273`, `internal/console/fleetrelabel.go:155–178`, `internal/console/fleetbox.go:408–419`

Reactivate a detached label whose records still name it. The new gate correctly asks about those records. Accept and detach again, leaving one active box and no configured replicas. The cleared `LabelledAt` makes `goneLabelledBox` false. Both the immediate relabel and subsequent worker passes skip the inventory. The records stay on the detached box and serve 503.

**Fix:** Restore the labelled mark when outstanding records are found, after acceptance and before detaching. Extend `TestDetachOfALabelUsedAgainStillAsks` through acceptance and the move to the sole survivor.

**3. The startup sweep can run indefinitely against its original route list.** `internal/host/savedcopy.go:25–32`, `internal/activator/savedcopy.go:239–287,316–317`

Every batch recomputes which rows are due. With 1,000 negative answers taking five seconds each, even the maximum one-hour backoff leaves more than 100 rows due continuously. The first pass never finishes, never refreshes its route list and continues making requests without the normal pause.

**Fix:** Freeze the first pass's pending hosts and consume each once. Test with a clock advancing during each negative answer.

**4. Managed-add retries can still accept a recreated instance automatically.** `apimode_managedfleets.go:100–127`, `nosavedcopy_cli.go:64–76`

The flag accepts A's first identity. Its acceptance POST encounters a transport error before reaching the console. A is recreated. `postManagedFleet` calls `postAsking` again, resetting its counter, and automatically accepts A's replacement identity.

**Fix:** Retain the first accepted identities across the outer retry loop. Test a transport failure between two 409s with different creation times.

**5. A future-dated survivor can escape the storage comparison and still receive the move.** `internal/console/nosavedcopy.go:154–156,199–204`, `internal/console/fleetbox.go:149–153`

The source reports a copy in storage A. The only survivor reports storage B with a clock ahead by an hour. The gate drops that report while retaining `complete == true`. Placement considers the survivor fresh because `BoxStale` checks only elapsed age. Detach proceeds without warning and moves the instance to B.

**Fix:** Treat a rejected future report from an active box as incomplete evidence for an undecided destination. Add the survivor case to `TestSavedCopyKnown`.

### P3 — Minor

**6. The CLI can incorrectly prescribe an upgrade.** `internal/status/snapshot.go:1663–1664`, `internal/console/nosavedcopy.go:166–169`, `nosavedcopy_cli.go:42`

A current box whose heartbeat reaches the last size tier loses `ReplicaStore`. Every subsequent warning says that box cannot report saved copies until updated.

**Fix:** Say the box did not report saved copies unless its release establishes that an upgrade is required.

### Checked and sound

- **1, partially** — The initial record-pin check, carried declaration, staged identity verification, lease-release requirement and single retry.
- **2–3** — The existing pin and hold exclusions, manifest lookup split, prefix cleaning and endpoint normalization.
- **4–5, partially** — Known destinations, late reports, unreadable listings and the 26-hour copy check.
- **6–8, within the fixes reviewed** — Managed growth from zero, the accepted trash behavior and unchanged lock ordering.
- **9, partially** — The heartbeat's final fallback restores the legacy shape. The sweep runs independently of agent startup.
- **10, partially** — Consecutive 409s within one `postAsking` call stop flag acceptance.

No new evidence overturns the A2 or A5 decisions or the rationale for F4's three-second bound. The timeout reduction has no direct regression test.

Read-only review of `2619fd6f5..dd8e4bd08729a1f39255363b2a7ec9f874551b62`. Tests inspected, not executed.

**NOT READY**
