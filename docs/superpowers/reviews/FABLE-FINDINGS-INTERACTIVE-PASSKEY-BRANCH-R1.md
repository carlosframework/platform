Reviewer: Fable (claude-fable-5-2, claude -p, read-only tools), same brief and tip. Verbatim below.

# Whole-branch review: interactive passkey gate, round 1 (Fable)

Reviewed `285623ff..90d980878` (108 files) against spec rev 5. I found no new P1 and three P2s. The targeted tests `TestIx|TestSessionApprove|TestStepUp|TestInteractivePolic` pass. The pending Task 7 P1 (blocked reader) is not re-reported and sits outside this verdict.

## P1

None new.

## P2

**P2-1. People who sign in by email can neither approve a session nor turn the gate off, and nothing says so.**
- **Evidence:** `sessionapprove.go:465` refuses any session whose method is not Keymail, for session and settings approvals alike. `emailsignin.go:105-121` makes email the sign-in method for every address that is not a Keymail mailbox.
- **Failure:** an account whose owners use non-Keymail addresses has interactive on today. After the upgrade every `carlos console` prints a link, and Approve answers "Sign out, sign in with your passkey" (`interactivecopy.go:138`), which they cannot do. `--interactive-passkey off` hits the same wall, so the app has no sessions and no opt-out.
- **Why it matters:** the fail-closed rule is spec §9.6 and I am not re-arguing it. The upgrade consequence is missing from the release notes, `docs/site/cli.md` and the CLI sentence.
- **Fix:** state it in the release notes and docs. Have the approve page describe the limitation before the POST for an email session. Paul should decide whether email-only accounts need a path, such as an operator opt-out.
- **Invariant:** an upgrade that removes a working capability says so and names the way back.

**P2-2. A consumed approval whose CLI vanished leaves no trail.**
- **Evidence:** `apiinteractiveapproval.go:149-153` and `apiinteractive.go:349-353`. After the consume commits, a gone CLI returns `EndCancelled`. `w.cancel` is a no-op on a `used` row, and no refused or cancelled row is written.
- **Failure:** the activity log shows "approved" and then nothing. The row is `used` with the id of a session that never started.
- **Fix:** write an `interactive-approval-cancelled` row (reason gone, after approval) on both paths.
- **Invariant:** every approval's end is in the log (G6, §8).

**P2-3. The cancelled-row refusal always blames the instance.**
- **Evidence:** `apiinteractiveapproval.go:384-386` answers every externally cancelled row with `copyIxRevokedInstance` ("<host> changed while the session waited") and ignores `CancelReason`.
- **Failure:** a rename, move or trash of the app, or a restart cancel from a newer console process, tells the person their instance changed.
- **Fix:** choose the sentence by `row.CancelReason`.
- **Invariant:** a refusal names what actually changed (§3 anti-goal).

## P3

- **Docs sample differs from the CLI output.** `docs/site/cli.md` shows "Open … Waiting up to 10 minutes. Ctrl-C cancels." The CLI prints lower-case `open` with semicolons (`interactive_cli.go:95`). The docs also say owner approval prints "a second link", but it is the same link and code.
- **Loosening while off is wider than documented.** The code refuses every loosening while interactive is off (`apiinteractivesetting.go:378`). The spec and docs name only passkey-off.
- **Owner sees the requester's Deny copy.** An owner deciding someone else's request gets "That wasn't me" and "Not yours? Deny the request." (`session_approve.html`).
- **Stale "DRAFTS" comments.** `interactive_cli.go:91`, `apps_swap.go:79`, `apps_interactive.go:23`, `interactivecopy.go:8` and `auditdetail.go:77` still say the copy is a draft, though the Luna result is applied.
- **Each CLI frame costs two DB reads.** `wait` re-runs `check` on every frame (`apiinteractiveapproval.go:306-314`), so a chatty CLI drives reads on the single connection. Skip `check` on keepalives.
- **Same-second gestures collide.** `spent_gestures` keys on `auth_time` in seconds, so two real gestures by one person in the same second refuse the second. Acceptable; worth a comment.

## Checked and sound

- **Deadlocks:** no transaction touches `s.store.db` while open on the single connection.
- **Lifetimes:** legacy rows are backfilled at open, and placement is by membership only, so the re-check matches the door.
- **Binding:** an email or ordinary step-up replay cannot reach approve; the parked path is fixed and the binding is compared twice.
- **Off/on:** every race I traced between applying a settings approval and an `interactive` PUT ends gated or with a real owner gesture.
- **Wire:** `approve` is stripped before the box; old CLI and old console paths are additive.
- **Cookies:** the `__Host-` set and clear carry Secure and path `/`.
- **Tests:** no sleeps in the new console tests.

**READY AFTER FIXES**
