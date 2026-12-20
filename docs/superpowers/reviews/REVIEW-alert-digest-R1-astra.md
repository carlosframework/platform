# Review: branch alert-digest, round 1 (Astra)

Reviewed fc16e3c0e. Every finding was accepted and fixed in the next commit.

## P1

1. **Urgent updates can disappear into a suppressed reminder.** `internal/console/alertdigest.go:41-43`, `internal/console/alertengine.go:281-289`. When another box joins a disk incident on the pass its daily reminder falls due, the engine emits only a reminder. Email discards it. The reminder also resets the update clock, suppressing subsequent joins for an hour. A newly affected box can recover before the next digest without ever being emailed. Preserve urgent email updates independently of the reminder schedule, while keeping Slack and webhook behaviour unchanged. Test joins both on and immediately after the reminder pass.

2. **A copy incident reported by digest can lose its owed clear.** `internal/console/alertdigest.go:103-118`, `internal/console/alertstore.go:522-534`, `internal/console/copyhealth_pass.go:211-214`. Suppose the sole email connector is unconfirmed at fire time, then confirmed before the digest. The digest tells the recipient about the stopped copy, but its row has incident ID zero and never sets `told`. When the copy recovers, `owed` discards its clear. Mark each copy incident included in a queued digest as told in the same transaction. Test confirmation after fire, digest delivery and subsequent recovery.

## P2

1. **A failed copy admission read can expose a switched-off app.** `internal/console/alertengine_pass.go:220-225`, `internal/console/copyhealth_pass.go:167-201`, `internal/console/alertdigest.go:144-146`. A held pass removes copy incidents from `stepOpen`, but the digest reconstructs its input from `inOpen`, bringing them back without checking admission. An app switched off just before a failed read can consequently appear in the digest. Defer the digest until admission succeeds, or exclude held copy incidents. Exercise the existing failed-read fixture at digest time.

2. **A queued digest survives switching a rule off.** `internal/console/alertstore.go:1120-1123`, `internal/console/alertnotify.go:793-803`. A failed digest containing `mem` can be retried after the operator switches `mem` off. Neither the save-time cancellation nor the drain-time check covers digest items. Recheck ordinary rules by kind before delivery, remove disabled items, recompute the headline and discard an empty digest. Preserve the copy rule's queued-message exception.

3. **A clock jump can suppress subsequent digests silently.** `internal/console/alertdigest.go:88-94,202-206`. A pass with the clock several days ahead commits that future date, even with nothing open. Once the clock is corrected, every intervening day's digest is skipped by `day <= last`. Record processed days individually or implement explicit clock-discontinuity recovery that preserves deduplication. Test a forward jump, correction and subsequent real 07:00 boundaries.

4. **An expired digest can drain after its replacement step fails.** `internal/console/alertengine_pass.go:140-147`, `internal/console/alertdigest.go:200-207`. If yesterday's digest is awaiting retry and today's first step fails, the drain still sends yesterday's snapshot. The next successful step sends today's digest too. Check the digest's scheduled day at drain time and withhold expired snapshots pending replacement. Test a failed listing across the boundary with an outstanding digest.

5. **Existing outbox and cutover rows bypass the new email policy.** `internal/console/alertengine_pass.go:378,630-650`, `internal/console/alertnotify.go:807-835`. A reminder awaiting retry at rollout still sends a “Still open” email. Watcher cutover can also queue immediate warning fires and clears directly. Apply the urgency policy to cutover and pending email incident rows, retaining urgent deliveries and leaving other connector kinds unchanged.

6. **Digest items omit the required time-to-act information and misstate short durations.** `internal/console/alertdigest.go:154-158,178-184`, `internal/console/alertengine_pass.go:501-505`. The digest drops `n.HowLong`, required by §6.5. Its replacement age reports an incident opened at 06:55 as open for one hour at 07:00. Carry and render `HowLong` and use the existing `alertSpan` for elapsed time.

7. **The tests leave several claimed guarantees unchecked.** `internal/console/alertdigest_test.go:127-133,161-198,221-237`. Only the second snooze token is checked. The settings test creates no suspended, unsubscribed or eligible-but-empty connector. The rollback test starts without an existing digest, so it cannot detect premature deletion of yesterday's row. Add those cases, verify both tokens against their own incident keys, and exercise grouping, quiet flap holds and copy labels through the digest.

## P3

1. **The page test passes if the template stops displaying the email policy.** `internal/console/alertdigest_test.go:239-243`. It checks the copy map alone. Render the Alerts page and assert that the policy and scheduled hour appear in the Rules section.

NOT READY
