# Review: branch alert-digest, round 2 (Astra)

Reviewed 0a7020c34. No P1, so the review ends here. Every P2 and the P3 were accepted and fixed in the next commit.

## P1

None found.

## P2

1. **A clock correction can send the same day's digest twice.** `internal/console/alertdigest.go:117–125`. Send the digest at 07:00, put the clock back to 05:59, then let it reach 07:00 again. The correction resets the marker to yesterday, so the second 07:00 queues another digest. The one-hour guard only covers smaller corrections. Preserve processed dates independently of clock recovery and test this sequence across a restart.

2. **Upgrading resets the hourly email update limit.** `internal/console/alertstore.go:183–188`, `internal/console/alertengine.go:278–281,312–314`. An urgent incident emailed an update five minutes before rollout gets `last_email_update_at = 0`. Another member joining immediately after rollout triggers an email-only update, violating §6.2. Initialize the new clock from the existing update timestamp when it represents an update rather than a reminder. Test migration with both cases.

3. **A future-dated email update suppresses subsequent urgent updates.** `internal/console/alertengine.go:273–281,302–304`. If the clock jumps nine days ahead and a member joins on the reminder pass, the email clock records that future time. After correction, further joins can go unemailed for nine days. Handle future-dated email clocks explicitly and test a visible join after correction, including after restart.

4. **Switching a rule off and back on can resurrect a cancelled digest item.** `internal/console/alertstore.go:1134–1138`, `internal/console/alertdigest.go:72–77`. A failed digest containing `mem` survives the switch-off because save-time cancellation excludes digests. Re-enable `mem` before the retry and the drain sends the original item. Remove ordinary disabled items from pending digests transactionally when saving the setting, retaining the copy exception. Test off followed by on before retry.

5. **Certificate digests can omit the time remaining.** `internal/console/alertdigest.go:186–190`, `internal/console/alertengine_pass.go:200–203,475–477`, `internal/console/alertnotify.go:265`. On a non-heartbeat pass, `cert_expiring` has no current signal value. Its digest says the days left are in the last reading, but includes no reading. Since this warning now reaches email only through the digest, retain the expiry evidence and calculate the remaining time when composing it. Test a digest between heartbeat passes.

6. **The unconfirmed-connector test does not exercise confirmation.** `internal/console/alertdigest_test.go:172,196–205,228–234`. The unconfirmed address is excluded from every eligible rule's subscriptions. It would receive nothing even if confirmation checks disappeared. Subscribe it to `mem` alongside the suspended and unsubscribed connectors, and retain the outbox-count assertion.

## P3

1. **The `NoEmail` comment describes only one reason for suppression.** `internal/console/alertengine.go:56–60,306–311`. Ordinary warnings also set `NoEmail` without a preceding email update. Describe both cases.

The diff and formatting checks passed. The focused Go tests could not run because the sandbox blocked temporary build files and the approval request failed. The worktree remains unchanged.

READY AFTER FIXES
