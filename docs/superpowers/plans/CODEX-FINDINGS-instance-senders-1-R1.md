# Review findings: instance senders slice 1 plan, round 1 (Astra, gpt-6-astra, on a3463409a)

Reviewed `a3463409a81e87a1e66702d473cb398a0fc05c74` against the approved spec and unchanged code from `43dce353f`. No files changed, subagents spawned, or tests run.

Paths below are repository-relative. “Plan” means `docs/superpowers/plans/2026-11-30-instance-senders-1-own-address.md`.

1. **P1 — Task 3: an ordinary address conflict retains the shared mail gate.**

   **Evidence:** Plan:129 prescribes writing `Reserving`, attempting the occupied key, clearing `Reserving`, then returning `ErrAddressTaken`. `internal/mail/claim_gate.go:425–427` retains the gate whenever an admitted call returns an error after any mutation attempt; lines 463–465 explicitly leave it held for reconciliation.

   **Failure scenario:** Sender A owns an address. Sender B requests it. Even with successful cleanup, B’s expected 409 leaves the shared gate retained and blocks subsequent gated mail work.

   **Fix:** Specify how expected business refusals complete without retaining an uncertain operation. Preflight ownership under the gate before mutation, and handle any recovered or partially completed work explicitly. Add a production-wrapper test that grants to A, refuses B, then successfully performs another gated mutation.

   **Invariant:** A normal uniqueness refusal must not strand the shared mutation gate.

2. **P1 — Task 4: the prescribed plan-pause branch is unreachable for a normally switched app.**

   **Evidence:** Plan:150 sets `PauseKindPerInstance`; Plan:165 instructs replacing the branch at `planmail.go:105`. But `internal/console/planmail.go:88–90,102–103` skips any sender whose existing pause is neither absent nor an hourly hold. The permanent per-instance pause therefore skips the new branch. The remaining loop still pauses individual instance senders at line 109.

   **Failure scenario:** The account reaches its plan limit. `InstancesPause` is never written; readable instance senders receive individual pauses, while an unreadable sender skipped by `ListSenders` can continue sending. This also fails Plan:163’s “no per-instance-sender pause writes” assertion.

   **Fix:** Read and handle the app sender’s per-instance mode before the ordinary pause predicate and sender enumeration. Write the app-level hold and skip individual plan-pause writes for that app. Test with a real `SetPerInstance` result and an injected instance-sender read failure.

   **Invariant:** Account plan enforcement reaches every instance independently of instance inventory completeness.

3. **P1 — Task 4: removal recovers pending grants after its release pass.**

   **Evidence:** Plan:149 orders removal as `Removing` → revoke every grant → recover → delete record. Plan:129 defines reservation recovery as completing the transition into `Grant.Addresses`.

   **Failure scenario:** A failed grant leaves an address in `Reserving`, with its reservation key already present and no completed grant. Removal’s grant loop is empty. Recovery completes the grant, then removal deletes the sender record, leaving the address key without its owning record.

   **Fix:** Recover pending transitions before enumerating addresses to release, then drain all grants and pending state before deleting the record. Explicitly permit cleanup while `Removing` is set; Plan:126’s blanket refusal currently leaves that ambiguous. Test removal starting from each interrupted grant/revoke state, not only failures during removal itself.

   **Invariant:** Every owned address key remains named on an existing sender record until the key is gone.

4. **P1 — Tasks 1 and 6: canonicalization instructions and success fixtures contradict domain validation.**

   **Evidence:** Plan:60 applies the copied domain regexp before `strings.ToLower`. `internal/mail/domain.go:81–84` accepts lowercase domains only and requires at least two labels. Plan:52 nevertheless requires `Paul@KeyMail.dev` to succeed; Plan:222 requires `Paul@x` to return 200.

   **Failure scenario:** Following Task 1 literally rejects its mixed-case success case. Task 6’s single-label success fixture remains invalid even after fixing case normalization.

   **Fix:** Validate the lowercased domain after checking ASCII and address syntax. Use a valid domain such as `x.example` in successful door fixtures. Keep uppercase-domain and single-label rejection cases as separate tests.

   **Invariant:** Canonicalization accepts equivalent valid addresses and consistently rejects invalid domains.

5. **P1 — Tasks 5–8: the census card becomes stale before the final gate.**

   **Evidence:** Plan:194 generates the card in Task 5. Task 7 subsequently creates `mail_instance_cli.go` and modifies root-package `mail_cli.go` at Plan:242–243. No later step refreshes the proposal before Task 8’s full gate. `internal/provision/plan14_root_reads_test.go:677–679` reports changed source envelopes, and lines 700–713 fail the census on those discrepancies.

   **Failure scenario:** Task 5’s census passes, Task 7 changes the root source envelope, and Task 8’s `make test` fails before the branch can reach review or merge.

   **Fix:** Refresh the census proposal after the last in-scope change, before the final gate, and have the whole-branch reviewer approve that final card. State which intermediate task commits are expected to pass the census.

   **Invariant:** Census approval and fingerprints describe the actual branch tip.

6. **P2 — Tasks 6–7: the response and CLI integration contracts need correction.**

   **Evidence:** Plan:217 calls `apiMailCounts` an existing type; no Go declaration exists. The CLI has `apiEmailCounts` at `mail_cli.go:302`, while console counts use `MailCounts` at `internal/console/mailcounts.go:24`. Task 7 also consumes Task 6’s unexported console `apiInstanceSender` without specifying a CLI wire type. Finally, `emailReply` already returns `senders` at `apimail.go:503`; its entries use `counts` and credential-based `active` at lines 448–459. Existing CLI rendering interprets `active:false` as paused (`mail_cli.go:1601–1621,1635`).

   **Failure scenario:** Implementers must invent missing types and reconciliation between `today` and `counts`. Leaving the existing status path unchanged displays an unpaused instance sender as paused because it has no `Provisioned` credential.

   **Fix:** Define console response types and separate CLI decoding types explicitly. Extend the existing sender entries additively, and specify rendering for instance senders, removal, addresses, and effective app-level holds. Test the complete API-to-`email status` path.

   **Invariant:** Public status accurately represents sending state and preserves existing response fields.

7. **P2 — Tasks 1–5: several required isolation guards lack distinguishing cases.**

   **Evidence:** Plan:159–163 covers an unreadable inventory for per-instance-off and teardown, but not submission-off or continued plan enforcement. Plan:189 names rate and cap isolation but specifies only a cap case. Plan:85–86 tests `CanSend` and tag decoding without proving encoded events count and trigger bounce enforcement against only their sender. Plan:55 omits addresses held only in `Reserving` or `Releasing`.

   **Failure scenario:** A regression can pass the listed tests while submission-off uses best-effort inventory, rate buckets remain shared, event attribution pauses a sibling, or pending addresses become sendable.

   **Fix:** Add those explicit cases, including production event ingestion and two-sender enforcement assertions. Extend the reservation guard to invoke the actual Task 4 removal operation once available.

   **Invariant:** Decisions 10, 15 and 16 are proved at their enforcement points, not only through helper tests.

8. **P2 — Tasks 6–7: UX and copy review occur after the doors are built and reviewed.**

   **Evidence:** Task 6 implements, commits and reviews door strings at Plan:229–233. Their copy review occurs only at Plan:253. Task 7 likewise writes output goldens and docs before that review. AGENTS.md requires the UX pass before review or build and copy review in the intended layout.

   **Failure scenario:** Task 6 ships its implementation to security review with unreviewed user-facing language; subsequent copy changes can invalidate output assertions.

   **Fix:** Move the UX and copy-review prerequisites ahead of the affected implementation tasks, then build tests from approved copy.

   **Invariant:** User-facing changes follow the required UX → copy approval → implementation order.

9. **P2 — Task 8: the throwaway-app verification cannot immediately enable per-instance mode.**

   **Evidence:** Plan:268 performs `submission on` followed immediately by `per-instance on`. Plan:150 requires `AppUserReapedAt`. `internal/mail/sweep.go:90,95–109` requires at least seven days of submission and observed mailer sends before the normal app-user reap.

   **Failure scenario:** A newly prepared app stops at `ErrAppUserNotReaped`, so the promised visible verification cannot run as written.

   **Fix:** Use a designated dev fixture already switched and reaped, or describe the supported preparation and waiting period. Specify the authorized live-test scope; an already verified domain alone does not establish authorization for account-level resource changes.

   **Invariant:** The verification procedure satisfies the same migration preconditions as the feature.

**NOT READY**