Reviewer: Fable (claude-fable-5-2, claude -p, read-only tools), same brief and commit. Verbatim below.

**Verdict: READY AFTER FIXES.** No P1, four P2s, P3s at the end. Nothing was edited or run; this is rev 3 at c6632b6ed read against the code.

## Round-2 P1s and P2s

| Finding | Status |
|---|---|
| Astra P1-1 (callback paired with another parked action) | Resolved by §7.4.1; the cookie holds only state, and a swapped state fails PKCE at the exchange |
| Astra P2-1 / Fable P2-3 (approved command is not what runs) | Resolved (§7.2 step 7, residual stated in §9.15) |
| Astra P2-2 (fallback invents a start time) | Resolved |
| Astra P2-3 / Fable P2-4 (rename, move, purge) | Partly: trash is not purge, P2-4 |
| Astra P2-4 (one change across two stores) | Partly: ruling B adds a new two-store write, P2-1 |
| Fable P2-1 (`interactive on` over a passkey-off row) | Partly: P2-1 |
| Fable P2-2 (relies on Keymail prompting) | Partly: P2-2 |
| Fable P2-5, P2-6, P2-7 | Resolved |

## P2

### P2-1. The passkey reset is on the wrong edge, so an ungated app can still come back on a credential alone (§6.2, ruling B)
Fault family: CLI possession must not bypass presence (third appearance).

- **Problem.** The reset happens only when the console's PUT turns `interactive` off. Three routes leave `passkey_off` stored while `interactive` is off:
  - **Off without the PUT.** An older binary that rewrites the bundle drops the key, which turns it off (`internal/appconfig/appconfig.go:100-101`). A lost or replaced `config.json` does the same.
  - **Two stores, no order.** The PUT writes `config.json` (`apiinteractivesetting.go:59`) and the reset is a console DB write. If the bundle write lands and the DB write fails, the row survives.
  - **A passkey-off approval landing while off.** An owner requests passkey off, a member turns `interactive` off (reset), then the owner approves. §6.3's apply re-check reads only the policy row.
- **Failure scenario.** After any of these, a stolen owner credential runs `--interactive on` (owner bearer only, `apiinteractivesetting.go:53`) and then `carlos console`, with no gesture.
- **Fix.** Reset on the on edge as well: a PUT with `interactive: true` clears `passkey_off` in the console DB first, then calls `SetInteractive`. Keep the off-edge reset, also DB first. Refuse a passkey-off loosening while `interactive` is off, and cancel live settings approvals when it goes off. Add a test for each route.

### P2-2. `spent_gestures` covers approvals only, so §7.4's claim about a non-prompting Keymail is false as written (§7.4 item 3, §9.5)
Fault family: one gesture, one approval.

- **Problem.** Only approvals insert (approver, `auth_time`). Ordinary step-ups and sign-in do not.
- **Evidence.** `stepup.go:493-498` records any `auth_time` up to five minutes old into `step_ups` only.
- **Failure scenario.** The person steps up to remove a member at time T. A Keymail that answers inside `max_age` without prompting then returns T for a bound approval attempt. The insert succeeds and the approval lands on a gesture made for something else.
- **Fix.** Every verified callback records (address, `auth_time`) in the shared path, with insert-or-ignore for ordinary actions. An approval requires that its own insert is the first. Otherwise narrow the claim and name `prompt=login` as the control in §9.5.

### P2-3. The two-tabs guard test cannot pass with one cookie (§7.4.1)
Fault family: a verified callback replays exactly its own action.

- **Problem.** The spec keeps one step-up cookie holding the state. A second attempt overwrites it, and the callback clears it.
- **Evidence.** `stepup.go:348`, `:431-434`; `server.go:3018` (one name, path `/`).
- **Failure scenario.** Tab 1's callback meets tab 2's state and is refused, so "each replays only its own" fails. A builder who drops the cookie check to make it pass removes the one thing that binds a callback to the browser that started it.
- **Fix.** Choose one: a cookie per attempt (name carries a state prefix), or change the test to "the later attempt replays its own, the earlier is refused and its approval stays pending". Say that the cookie comparison stays.

### P2-4. "Purge and trash" treats a restorable trash as a purge (§6.1)
Fault family: policy belongs to the app's lifetime.

- **Problem.** Trash only sets `deleted_at` and can be restored. `forgetAppTx` runs only on purge and on a linked app's delete.
- **Evidence.** `store.go:2280-2296`, `:2330`; `links_store.go:500`.
- **Failure scenario.** A builder who deletes the row on trash makes trash-then-restore drop owner approval and the limit with no gesture. One who follows `forgetAppTx` literally leaves live approvals uncancelled on trash.
- **Fix.** Trash cancels the app's live approvals and keeps the row. Purge and linked delete remove the row through `forgetAppTx`. Test trash-then-restore with owner approval and a limit set.

## Answers to the brief's direct questions

- **Mark used before the exchange.** Right. Keymail's code is single use, so a failed exchange could not be retried anyway. The row stays `pending`, and the person presses Approve again for a new attempt.
- **Existing gated actions, email path, demo-claim.** I found nothing that breaks.
  - `billingretire.go:243-273` uses only `stepUpReplay` and `suspended`.
  - The email path redeems by its own stored hash (`emailsignin.go:676`) and carries no attempt id, so an approval refuses it.
  - Demo-claim parks under an ordinary session (`demo_claim_page.go:567`), and `resume` still redirects without replaying.
- **The waiting connection.** It holds no reservation and no unit (`reserve` is at `apiinteractive.go:317`, after the wait). The CLI starts keepalives straight after `Open` (`interactive_cli.go:289`), and its own 45 s read deadline is met by the console's replies.
- **Step 7 re-resolution.** Sound. `Open` has no field beyond argv or process that the approver does not see (`internal/interactive/interactive.go:142-149`).

## P3

- **Approval gestures open the ordinary window.** A bound attempt's callback still writes `step_ups`, so approving a session makes the browser session fresh for five minutes for every other gated action, including a device grant (`authcli.go:1266`). Skip `RecordStepUp` for bound attempts.
- **Where the replay gets `auth_time`.** Say it rides in the replay context or on the attempt row. `step_ups` is upserted per session and another tab can overwrite it.
- **Failed callbacks leave the parked action.** Say the attempt's parked action is burned on the `error` return and on a failed exchange, as today's `stepup.go:443` does.
- **Fake Keymail must enforce PKCE.** Otherwise the "callback for A replays A only" test passes vacuously.
- **Cookie name.** The step-up cookie has no `__Host-` prefix, so a sibling subdomain could set it. Prefix it or list it as a residual in §9.10.
- **Passkey turned off while the row is `pending`.** Step 6's wake handles only the owner-approval changes. Say whether the waiter proceeds or keeps waiting.
- **Re-resolution input.** Step 7's `resolveConsole` must use the re-read record's channel, not the door's `d.rec`.
- **Limit branch.** Today the limit returns the console's End at once (`interactivehub.go:757-761`). Waiting for the box's End changes the no-limit path too; say so beside G7.
- **§12** still says "round 2".
