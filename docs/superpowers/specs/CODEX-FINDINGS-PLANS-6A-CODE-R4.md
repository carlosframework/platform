**Verdict: accept with fixes** at `af8cc0e1c4b72f755ee9791a1edf2171f3f8daa6`.

One new **Minor** finding. No Critical or Important findings. Reviewed `0a9b202a..HEAD`, excluding changes taken unchanged from main.

**Round 3’s finding: fixed.** [billingpass.go:142](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingpass.go:142) persists the discovery marker before listing or syncing candidates and skips the customer if persistence fails. After ended subscription A commits, a restart before processing paid B leaves `discover_retry=1`; discovery selects the account regardless of its recorded subscription or age. A failed completion update also preserves the marker.

`TestDiscoveryMarkerIsDurableBeforeACandidateCommits` and `TestDiscoverySkipsACustomerWhoseMarkerCannotBeWritten` cover the interruption point and failed marker write. I inspected these tests; Go execution was blocked.

**Minor — successful discovery can leave `discovery_failing` permanently open.**

At [billingpass.go:158](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingpass.go:158), `EndBillingDiscovery` clears the retry marker before `ResolveBillingProblem` closes the alert at line 169.

Concrete scenario: 24 failed passes open the problem. The next pass successfully discovers and commits the paid subscription, then clears the marker. The console stops before closing the problem, or that update fails. The account now has a recorded subscription and no retry marker, so discovery excludes it. Ordinary subscription sync only resolves `subscription_missing`; this alert remains open indefinitely.

Entitlement is correct and an operator can close the alert, so this is Minor. Commit successful discovery completion and problem resolution together, or preserve retry eligibility until both succeed. Add a failure-injection regression.

An in-memory SQLite reproduction using the implementation’s SQL confirmed this failure. It also confirmed the normal lifecycle: failure 24 opens one problem, failure 25 does not duplicate it, and success resets the counter and closes the problem.

Other checks:

- A customer’s failure does not stop later customers: the account cursor advances before processing, and customer-level failures return to that loop. Provider requests remain bounded and timed out; a slow customer can delay later ones but does not create an endless retry within the pass.
- The merge preserves the earlier fixes. Pending replacement handling, transactional billing/plan/lapse writes, ownership guards, missing-subscription closure locking and the operator-inclusive deadlock test are unchanged from round 3.
- Both `billing` and main’s new `explain` dispatch remain present.

**Census verdicts**

These concern read and authority boundaries independently of the functional finding.

| Unit or envelope | Verdict |
|---|---|
| [Store.migrateBillingAccounts:65](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:65) | **Approve.** Adds a fixed counter column to the console-owned schema. |
| [Store.MarkBillingDiscovery:418](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:418) | **Approve.** Parameterized update of one account’s discovery flag. |
| [Store.EndBillingDiscovery:426](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/internal/console/billingstore.go:426) | **Approve.** Parameterized flag/counter updates on the same table; no new privileged input. |
| Removed `Store.SetBillingDiscoveryRetry` | **Approve removal.** Declaration and overlay entries are gone; its operations are replaced by the two units above. |
| [main.go:121](/home/paulca/.cache/tmp/claude-1001/plans-6-checkout/main.go:121), record-write digest | **Approve.** Main’s `explain` dispatch accounts for the movement. The inventory correctly layers on `edgeProtection2WriteCensusInventory`; digest `e639a4e3…` matches. This is root `main.go:main`, not `cmd/console/main.go:serve`. |
| `internal/console` envelope | **Approve.** Changed discovery functions retain console-owned SQL, existing sync transitions and account scope. No new root reader or weakened authority check. |
| `.` envelope | **Approve.** Merged CLI dispatch preserves billing; no additional privileged reader. |

The other twenty handwritten units, all six census-propose units and the other six envelope hashes are unchanged from round 3; their prior verdicts stand.

Direct recomputation matched **29 declaration digests**, legacy fingerprints, **eight package envelopes**, all **three record-write digests**, and both cumulative seals:

- `plans-6a-units`, 23 units: `61c5a2d77fa39607d7ce7224a8914c3bed2de78ad38819ef4ff1665bb6d8848f`
- `plans-6-checkout`: `ec611e77887f625ca08877e6f1457cbf904b9efac0964172f0e162ff49c8f824`

The typed census scanner and targeted Go tests could not start because the sandbox refused creation of Go’s build directory. These hash and SQL checks do not substitute for them. No verdict was posted to #280.

**CI:** I found no causal path from this branch to `TestAStartWhoseRequestEndsWhileWaitingForTheLockLaysNothingOut`. `internal/instancectl` is identical to main `96564cf3`, and the billing changes do not participate in its lock/start path. I could not independently reproduce the reported main failure.

---

**FIRST PROMPT:**
“Follow the brief docs/superpowers/specs/CODEX-REVIEW-BRIEF-PLANS-6A-CODE-R4.md exactly, at the branch's current HEAD.”

**WHAT:**
Review the round 4 fix, merge and census.

**STATUS:**
Complete: accept with fixes. One Minor finding; census hashes match; Go execution blocked.

**NEEDED:**
Nothing to complete this review.

**RECOMMENDED:**
Make discovery completion and alert closure atomic, add the regression, then run the targeted tests.

**SESSION:**
Safe to close. HEAD, index and working tree unchanged; no files created or processes left running.