# When box payments lapse: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Owners who stop paying for boxes get 7 days and clear notices, operators are told whose boxes are still unpaid, and managed boxes are not counted twice.

**Architecture:** Unpaid boxes are one more leftover cap in the plan grace engine, which already keeps the 7-day clock, the daily reminder, the banner, the CLI line and the record of notice. Two console alert rules, one incident per account with its boxes as members, tell operators. Both read only the console's database. Nothing stops a box.

**Tech stack:** Go, SQLite, the existing `console` package.

**Spec:** `docs/superpowers/specs/2026-12-27-managed-fleet-billing-design.md` (slice 3: rules 10 to 13, 15 and 16).

## Global constraints

- The console never stops, detaches or terminates a box for non-payment.
- No new provider request, S3 request or polling.
- No box prices set, or the deployment's own account: no notice, no incident.
- Box prices set but unusable: no incident opens or closes. A lapse already read keeps its clock.
- Every sentence a person reads goes through Paul's copy review and is applied as approved. Until then it is marked `// COPY`.
- Only targeted `-run` tests on this machine. CI runs the rest.

## Review focus

1. Stripe leaves the subscription `unpaid` instead of cancelling it: the 7 days still start (Task 1).
2. An owner pays again inside or after the 7 days: notices and the incident stop, and a later lapse gets its own 7 days (Tasks 1 and 3).
3. A renewal is still retrying: no 7-day notice and no "too many boxes" incident (Tasks 1 and 3).
4. An account is near its plan limits and has unpaid boxes: two emails, each with its own way out (Task 2).
5. A box confirmed lost or terminated: not in any notice, count or incident (Tasks 1 and 3).

---

### Task 1: The 7-day clock

**Files:** `internal/console/boxbillingstore.go`, `boxbilling.go`, `boxplaces.go`, `plangrace.go`, `planmeasure.go`; new `boxlapse.go`, `boxlapse_test.go`.

**Interfaces, produces:**

```go
// boxBilling gains EndedAt: when the provider ended it or gave up collecting; only a paid month clears it.
// Column ended_at INTEGER NOT NULL DEFAULT 0, in the CREATE: no release has the table.
const capUnpaidBoxes capID = "unpaid_boxes" // last in capOrder, a leftoverCap, not in lapseCaps
func managedPlacedBoxes(ctx context.Context, q managedQuerier, account string) ([]managedBox, error) // neither terminated nor confirmed lost
func (s *Server) unpaidBoxes(ctx context.Context, acct *Account) ([]managedBox, time.Time, error) // nil unless places are enforced and the subscription has ended
```

- [ ] Tests: `TestUnpaidBoxesStartTheClock` (cancelled, `unpaid`, missing at the provider: over, 7 days; `past_due` and active: no row), `TestPayingAgainStopsTheClock` (row gone; a second lapse has a new `FirstOver`), `TestUnpaidBoxesLeavesOutLostAndTerminated`.
- [ ] Implement. `lapseStart` sets `EndedAt`, and `endMissingBoxes` too. A cap row that started before `EndedAt` belongs to an earlier lapse and is not carried. `measureCaps` puts the cap only when `unpaidBoxes` returns any.

### Task 2: Notices

**Files:** `plangracepass.go`, `plancaps_copy.go`, `boxlapse.go`, `boxbillingpage.go`.

- [ ] Tests: `TestUnpaidBoxNotices` (email names the boxes, the date and the Billing page; daily inside the 7 days; once at the end, then weekly; banner and CLI wording before and after), `TestUnpaidBoxesGetTheirOwnEmail` (with another cap due: two emails, and a failed one is retried without resending the other), `TestPlanLapseMentionsPaidBoxes` (plan ended, boxes live: the lapse email says they keep renewing; plan paid: it doesn't).
- [ ] Implement. `planNoticesOf` sets the stage itself (`boxes_grace`, `boxes_due`), so it never depends on readable plan limits. `notifyPlanOwners` sends each group separately.

### Task 3: Operator incidents

**Files:** new `alertboxes.go`, `alertboxes_test.go`; `alertengine_pass.go`, `alertsignals.go`, `alertpages.go`, `alertnotify.go`.

Rules `managed_boxes_unpaid@<account>` and `managed_boxes_over@<account>`, level warning, members `<fleet>/<label>`.

- [ ] Tests: `TestUnpaidBoxesAlert` (quiet for 7 days, then fires with every box; clears when paid or terminated), `TestTooManyBoxesAlert` (fewer places than boxes, only the size that is over; quiet while a renewal retries; no row at all fires), `TestBoxAlertsKeepStateWhenPricesAreBroken`.
- [ ] Implement `func (s *Server) managedBoxSignals(ctx context.Context, sig *alertSignals, now time.Time)`, called each engine pass beside `consoleBackupSignal`. A failed read covers neither rule, so incidents keep their state.
- [ ] Banner, CLI line, email and incident share one check of the billing row (`boxBilling.lapsed`), so all are quiet the moment someone pays again, before the next pass. Test `TestPayingAgainIsQuietAtOnce`.

### Task 4: Not charged twice

**Files:** `economicspass.go`, `managedstore.go`.

- [ ] Test `TestManagedBoxesAddNoFleetBoxHours`: a managed and an enrolled box in one account; only the enrolled one's hours count, also after the managed one is terminated.
- [ ] Implement: `fleetMeterBoxes` leaves out every `(fleet, label)` in `managed_boxes`.

### Task 5: Runbook

**Files:** `docs/managed-fleets-runbook.md`.

- [ ] "When nobody pays for an account's boxes" (Paul, 2026-12-28: no operator terminates a machine for now): read the subscription in Stripe again; check when owners were told; write to the owner, who pays or removes the boxes. And "More boxes than paid places".
- [ ] Copy review, then the registers, Astra review and CI.
