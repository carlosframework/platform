# Whole-branch review, round 1 (Astra, gpt-6-astra, on d2c1dd61a)

Reviewed `e4bd27f37..d2c1dd61a`. **Two P1 findings and two P2 findings.**

1. **P1 — Instance deletion races sender creation.**

   **Evidence:** [apiinstances.go:3486](internal/console/apiinstances.go:3486) checks for a sender before retirement, without sharing creation’s lock. [apiinstancesender.go:214](internal/console/apiinstancesender.go:214) checks the instance record before calling `CreateInstanceSender`.

   **Failure scenario:** Delete observes no sender and pauses. Sender creation observes the still-existing instance and grants its addresses. Delete resumes and retires the instance successfully, leaving its sender behind. Recreating that hostname inherits the surviving sending authority.

   **Invariant / fault family:** Sender lifecycle admission must serialize creation with retirement; decision 13 requires removal of the sender before instance deletion.

   **Fix:** Put both existence checks and their mutations under shared serialization, with checks repeated inside that boundary. Add signal-controlled HTTP tests for both orderings. Locking only the sender write is insufficient.

2. **P1 — An app-wide operator pause succeeds without stopping instance sends.**

   **Evidence:** Without `host`, [apimail.go:1687](internal/console/apimail.go:1687) still calls `SetPaused`, which writes the app sender’s `Pause`. The new selection at [policy.go:172](internal/mailer/policy.go:172) reads only the instance’s pause and `appSender.InstancesPause`.

   **Failure scenario:** Enable per-instance mode with an unpaused instance. Run `carlos email pause --app …`. The request succeeds and records a manual app pause, but the instance continues sending even after cache expiry.

   **Invariant / fault family:** A successful operator pause must enforce the stop it reports. Ignoring the compatibility sentinel must not silently ignore a real operator hold.

   **Fix:** Either refuse the unsupported app-wide pause before writing, directing the operator to instance pauses, or implement an effective app-wide hold while preserving the sentinel. Test through the operator door and mailer admission.

3. **P2 — Interrupted removal can permanently strand the domain pin.**

   **Evidence:** [instancesender.go:193](internal/mail/instancesender.go:193) derives domains exclusively from the grants remaining after recovery. It revokes those grants before attempting unpinning at line 211. [addresses.go:598](internal/mail/addresses.go:598) finishes release recovery without unpinning.

   **Failure scenario:** Remove the last sender using a domain. Address cleanup succeeds, but the domain-unpin write fails. On retry, the sender has no grants or pending addresses, so the domain list is empty; removal deletes the sender and succeeds. `AddressApp` remains set, and another app’s domain-add is refused with zero dependencies.

   **Invariant / fault family:** Domain sharing must recover once all address dependencies disappear, including across interrupted cleanup. This is the earlier domain-pin recovery family.

   **Fix:** Centrally reconcile unused pins under the existing locks, or retain durable cleanup information until unpinning succeeds. Extend the failure-injection test to assert the pin clears and another app can join; its current assertions check only sender and address-key removal.

4. **P2 — New CLI verbs still have a process-exit path during account resolution.**

   **Evidence:** [mail_instance_cli.go:122](mail_instance_cli.go:122) calls `apiAccount`, which calls `checkAccountID`; [accounts.go:882](accounts.go:882) invokes `log.Fatalf`.

   **Failure scenario:** With a valid console session, a new instance/address/per-instance command using `--account-id ops` terminates the process instead of returning an error.

   **Invariant / fault family:** New CLI commands return errors; the dispatcher owns termination. The earlier Task 7 finding is only partly resolved.

   **Fix:** Use error-returning account validation throughout `mailSessionE`, and test invalid account IDs through a new command.

The requested SwitchOn/SwitchOff locks are present. The serialization witness now signals lock entry, and the plan-pause tests exercise replacement after the initial read and across a CAS conflict. Normal last-address unpinning works; finding 3 concerns its interrupted path.

Census verdicts:

| Envelope | Verdict | Evidence |
|---|---|---|
| `.` | **APPROVE** | `mail_instance_cli.go:113–313`, `mail_cli.go:215–246,1649–1658,2101–2136`, `services.go:173–179`: console requests and rendering; no new root-local authority. Finding 4 remains a correctness issue. |
| `internal/mailer` | **REJECT** | `policy.go:156–175`: sender identity checks are sound, but the pause selection bypasses an accepted operator hold (finding 2). `ses.go:80–90` preserves app-derived tenant and encoded attribution. |
| `internal/mailsubmit` | **APPROVE** | `proto.go:54–61`: additive refusal code only. |
| `internal/mailwire` | **APPROVE** | `instance.go:50–158`, `mailwire.go:83–120`: additive projections and pure validation; exact-address authorization retains domain verification and exclusive-app checks. |
| `internal/svcrole` | **APPROVE** | `svcrole.go:90–107`: catalogue addition retains explicit admission and Admin’s union. Console registrations admit `mail` to exactly five doors. |

The record-write census classifications at `instance_senders_1_census_test.go:23–24` are appropriate: `claimUnserializedSwitchOff` remains a reference writer, and `claimAddressKey` writes an email-address key, not an instance record.

Validation was static. The targeted `mailwire` test could not start because the sandbox refused Go’s work-directory creation. No files were edited, reviewers spawned, or full suites run.

**NOT READY**