Reviewer: Fable (claude-fable-5-2, claude -p, read-only tools), same brief and commit. Verbatim below.

# Fable review, round 2: interactive passkey gate spec at 5916a7f56

**Verdict: READY AFTER FIXES.** No P1, seven P2s, P3s listed at the end. Nothing was edited or run; findings come from reading rev 2 against the code.

## Round-1 findings

| Finding | Status |
|---|---|
| Astra P1-1 / Fable P1-2 (owner credential turns the gate off) | Resolved as raised; one adjacent path left, P2-1 |
| Astra P1-2 (gesture spend not atomic) | Resolved: one burned stash gives one replay (`stepup.go:245-279`) |
| Astra P1-3 / Fable P1-1 (clock comparison, any later step-up counts) | Resolved; rests on Keymail's `prompt=login`, P2-2 |
| Astra P1-4 / Fable P2-1 (stale authority after the wait) | Partly: the console command is not re-resolved, P2-3 |
| Astra P1-5 / Fable P2-3 (old writers drop fields) | Partly: rename and move are not covered, P2-4 |
| Astra P1-6 (consume state) | Resolved |
| Astra P2-7 (combinations) | Partly: not re-checked when a setting approval applies, P2-5 |
| Astra P2-8 / Fable P2-4 (limit end row and message) | Resolved: the box echoes the console's reason and sets `Started` (`host/interactive.go:581-592`, `:713`) |
| Fable P2-2 (read deadline in the wait) | Resolved in design; hand-over to `awaitBox` unspecified, P2-6 |
| Fable P2-5 (pending cap) | Partly: dead-boot rows count against the cap, P2-7 |
| Fable P2-6 (run door) | Resolved |

## P2

### P2-1. `--interactive on` over a stored passkey-off row opens ungated on a credential alone (§6.2, §6.3)
Same fault family as Astra R1 P1-1 / Fable R1 P1-2: CLI possession must not bypass presence.

- **Problem.** §6.2 keeps the settings when `interactive` goes off and on. Turning it on is not a loosening in §6.3, and today it is an owner bearer check with no gesture.
- **Evidence.** `apiinteractivesetting.go:53-56`.
- **Failure scenario.** An app has passkey off and its owner turns `interactive` off to close it. A stolen owner credential runs `--interactive on`, then `carlos console`, and gets a shell with no gesture.
- **Fix.** Treat `interactive on` as a loosening whenever the stored row has `passkey_off`. Alternatively clear `passkey_off` when `interactive` is turned off.

### P2-2. One gesture, one approval depends on Keymail always prompting (§7.4, §9.1, §9.5)
Same fault family as Astra R1 P1-2/P1-3: one gesture, one approval.

- **Problem.** The step-up URL sends `prompt=login` and `max_age=300`, and the callback accepts any `auth_time` up to 5 minutes old. Nothing on the console ties the callback to a new gesture.
- **Evidence.** `keymail.go:182-185`, `stepup.go:169-172`, `:493`.
- **Failure scenario.** If a Keymail build ever answers inside `max_age` without prompting, a second parked approve replays on the first gesture. The forced park then proves nothing.
- **Fix.** In the approve transaction, refuse an `auth_time` this approver has already spent on another approval row. A unique index on (approver, auth_time) across both stages does it, and it compares Keymail's clock with itself. State the `prompt=login` dependency in §9, and test with a fake Keymail that returns the same `auth_time` twice.

### P2-3. The approved command is not the command that runs (§7.2 steps 1 and 7, §9.3)
Same fault family as Astra R1 P1-4: admission decides on current state.

- **Problem.** For `carlos console` the row's argv comes from `resolveConsole` at step 1. The box gets the Open as sent and resolves the console process itself at attach. Step 7 re-reads the record but not the channel or manifest.
- **Evidence.** `apiinteractive.go:383-385`, `interactivehub.go:648`, `host/interactive.go:681`.
- **Failure scenario.** A release is deployed during the 10-minute wait. The approver saw `bin/rails console` and the box runs whatever the new manifest declares. The start row records the stale argv and version.
- **Fix.** Re-resolve at step 7 and refuse `approval-revoked` if the version or command differs from the row. Also say in §9 that a member credential that can deploy can change the console process; that belongs beside the run door in §9.14.

### P2-4. Rename and move leave the policy row behind (§6.1)
Same fault family as Astra R1 P1-5: unrelated writes must not weaken policy.

- **Problem.** The row is keyed (account_id, app). §6.1 names only purge and trash. `RenameAppIn` and `MoveApp` change which app the key names.
- **Evidence.** `store.go:2749`, `store.go:2573-2586`, `store.go:2347` (`forgetAppTx`).
- **Failure scenarios.**
  - The renamed or moved app silently loses owner approval and its limit.
  - The old name keeps `passkey_off`, so a new app created under it starts ungated.
- **Fix.** Rename and move carry the row in their transaction, or refuse while one exists as the move door already does for policy state. Delete the row in `forgetAppTx`. Add both paths to §11.

### P2-5. A setting approval applies a stale change without re-validating (§6.2, §6.3, §7.4)
Same fault family as Astra R1 P2-7: settings match effective policy.

- **Problem.** The change is fixed at the PUT and applied up to 10 minutes later. Only the owner role is re-checked.
- **Failure scenario.** An owner requests passkey off. A member then turns owner approval on, which is a tightening and applies at once. The approval lands and the row reads passkey off with owner approval on. The door skips to step 8 and owner approval does nothing.
- **Fix.** In the approve transaction, re-run the §6.2 rules against the row as it is now and refuse with a sentence if they fail. Also say whether the §7.2 pending cap covers `setting` rows; the PUT has only `allowWrite` (`apiinteractivesetting.go:36`).

### P2-6. The wait's reader and deadline are not handed over to `awaitBox` (§7.2 step 6)
Same fault family as Fable R1 P2-2: the approval dies with its connection.

- **Problem.** `awaitBox` starts the connection's only reader, and it refreshes the read deadline only once spliced. The spec adds a 45 s deadline and a reader during the wait and does not say what happens to either afterwards.
- **Evidence.** `apiinteractive.go:516-545`, `:535`, `:378`.
- **Failure scenarios.**
  - A second reader goroutine steals frames from the first.
  - A deadline left armed and unrefreshed kills a session whose box takes more than 45 s to pick up.
- **Fix.** Start one reader before the approval wait and pass it to `awaitBox` as the `cliLeg`. Either keep refreshing the deadline through the box wait (the CLI sends keepalives throughout, `interactive_cli.go:404`) or clear it when the wait ends. Add a test with pickup slower than `KeepaliveLost`.

### P2-7. Dead-boot rows count against the pending cap (§7.2 step 5, §7.3)
Same fault family as Fable R1 P2-5: flood control.

- **Problem.** A console restart leaves the row `pending` and unexpired. Nothing cancels it, because the door goroutine died with the process.
- **Failure scenario.** After any console deploy, a person who redials the same instance is refused `approval-limit` for up to 10 minutes.
- **Fix.** Count only rows of this `console_boot`, or cancel other boots' session rows at start. Test a restart followed by a redial.

## P3

- **Stash not bound to the step-up flow.** The stash token rides in the step-up cookie beside the state (`stepup.go:348`, `:439`, `:503`). An attacker who can write the victim's cookies can swap in a parked approve of the same session, so a gesture made for another action approves it. Store the state hash on the `pending_actions` row and require it at take, or list this as a §9.10 residual.
- **Requester cannot deny in `owner-pending`.** §7.3.1 lets the requester deny there, but §7.4 resolves the code for the requester only in `pending`. §12 also lists approved, denied and expired pages that who-sees-what never shows to anyone.
- **Order of the first approve POST.** Say that it applies who-sees-what and the method check before parking. Otherwise an email-method session gets a confirmation email, and a wrong code costs a gesture.
- **Park the approval, not the code.** Parking the row's id hash means the replay can never resolve to a later row that reuses the code.
- **Settings rows and `console_boot`.** The "dead boot" rule in §7.3 must exclude them, since they have no door. The table's `pending → ready` line for settings contradicts the collapsed `pending → used`.
- **Abandoned setting approvals.** They stay approvable for 10 minutes after the CLI exits. Add a cancel on Ctrl-C or say it is accepted.
- **Refusing waiters on drain.** The lifetimes gate has no notification a waiter can select on (`lifetimes_cutover.go:356-369`), and waiters hold no unit. Drop the rule, or poll the gate on the 2 s tick.
- **Re-check and consume are separate steps.** Put the console-DB reads (credential, membership, policy) and the `ready → used` update in one transaction.
- **One-owner check after a mid-wait switch.** The return to `owner-pending` does not repeat step 4, so a one-owner account waits out the expiry.
- **Owner approval turned off mid-wait.** An `owner-pending` row keeps waiting for an owner it no longer needs.
- **Limit "none".** Today's splice limit is `MaxDuration` plus a minute so the box's own limit fires first (`interactivehub.go:586-591`). `min(app limit, MaxDuration)` changes that for every app, against G7.
- **Limit changed mid-session.** Say that a running session keeps the limit it started with.
- **Guess budget on the replay.** The replay passes the budget a second time; exempt it.

## Verified as claimed

- Only `resume` sets the replay flag (`stepup.go:556`).
- The demo-claim branch redirects without replaying (`stepup.go:544-549`).
- The email path reaches `resume` only from an email-method session's own challenge (`emailsignin.go:667-681`), and sessions are only ever `keymail` or `email` (`store.go:685`, `emailsignin_store.go:36-37`).
- An old CLI prints a refusal's Detail and exits 2 for any unknown code (`interactive_cli.go:549-550`).
- A new CLI's extra PUT fields are refused by the strict reader on an old console.
- Nothing outside tests waits on the hub's `sessions` WaitGroup.
- The wait holds no reservation, because `reserve` comes after it (`apiinteractive.go:317`).
