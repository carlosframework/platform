# Luna copy result: passkey approval for interactive sessions (#1678 part 1)

Approved by delegation (Luna). Model gpt-5.6-luna via codex, reasoning high, read-only, run 2026-12-03 against docs/superpowers/specs/LUNA-COPY-BRIEF-INTERACTIVE-PASSKEY.md. Applied verbatim. Luna flagged nothing for Paul. Unedited below.

## Sections 1 and 2

| key | new | why |
|---|---|---|
| `copyPolicyMixed` | change interactive on or off in one request, and the approval settings in another | unchanged |
| `copyPolicyLoosenOwnerOnly` | only an owner of the account can turn approvals off, turn owner approval off, or raise or remove the session limit | unchanged |
| `copyPolicyOwnerNeedsPasskey` | owner approval needs passkey approval on: the person who asks approves first, then another owner | unchanged |
| `copyPolicyOwnerNeedsTwoOwners` | owner approval needs at least two owners in the account, so someone other than the person who asks can approve | unchanged |
| `copyPolicyLimitRange` | the session limit must be whole minutes from 5 minutes to 6 hours, or none | unchanged |
| `copyPolicyLoosenWhileOff` | interactive sessions are off for %s. turn them on first with carlos apps set %s --interactive on, then ask again | unchanged |
| `copyPolicySettingLive` | a change to %s's interactive settings is already waiting for approval: asked by %s, it expires at %s | unchanged |
| `copyPolicyResetBucketFailed` | passkey approval for %s is back on. the change to interactive sessions could not be confirmed (%s): check with carlos apps interactive %s | unchanged |
| `copyPolicyAppChanged` | %s changed while this request waited. run the command again | unchanged |
| `copyPolicyFailed` | could not change the interactive settings. try again | unchanged |
| `copyPolicyReadFailed` | could not read the interactive settings. try again | unchanged |
| `copyPolicyPasskeyOn` | passkey approval on | unchanged |
| `copyPolicyPasskeyOff` | passkey approval off | unchanged |
| `copyPolicyOwnerOn` | owner approval on | unchanged |
| `copyPolicyOwnerOff` | owner approval off | unchanged |
| `copyPolicyLimitNone` | no session limit | unchanged |
| `copyPolicyLimit` | a %s session limit | unchanged |
| `copyPolicyWordsJoin` | ,  | unchanged |
| `copyPolicyChangeNoWord` | no change | unchanged |
| `auditPolicyRequested` | asked for %s on %s, waiting for a passkey approval (code %s) | unchanged |
| `auditPolicyTightened` | set %s for %s (cli) | unchanged |
| `auditPolicyApproved` | set %s for %s, approved by %s with a passkey | unchanged |
| `auditPolicyReset` | turned passkey approval back on for %s, on a request to turn interactive sessions %s | unchanged |
| `auditPolicyCancelled` | cancelled the request for %s on %s | unchanged |
| `auditPolicyCancelledOff` | the request for %s on %s (code %s) was cancelled by a request to turn interactive sessions off | unchanged |
| `auditPolicyRefusedAtApply` | the request for %s on %s was cancelled: %s | unchanged |
| `auditSessionApproved` | approved their session on %s with a passkey (gesture at %s) | unchanged |
| `auditSessionOwnerApproved` | approved %s's session on %s as an owner, with a passkey (gesture at %s) | unchanged |
| `auditApprovalDenied` | denied %s's request for %s | unchanged |
| `auditApprovalForSession` | a session on %s | unchanged |
| `auditApprovalForChange` | %s on %s | unchanged |
| `copyApproveTitleSession` | Approve a terminal session | unchanged |
| `copyApproveTitleSetting` | Approve a settings change | unchanged |
| `copyApproveSignIn` | Sign in to approve a terminal session. | unchanged |
| `copyApproveTypeCode` | Type the code your terminal printed. | unchanged |
| `copyApproveCodeHint` | Codes look like WXYZ-4823 and last ten minutes. | unchanged |
| `copyApproveContinue` | Continue | unchanged |
| `copyApproveUnknown` | No request is waiting on that code. Check what your terminal printed. Codes last ten minutes. | unchanged |
| `copyApproveTooManyTitle` | Too many attempts | unchanged |
| `copyApproveTooMany` | Too many wrong codes. Wait a minute, then try again. | unchanged |
| `copyApproveChipYours` | Waiting for you | unchanged |
| `copyApproveChipOwner` | Waiting for an owner | unchanged |
| `copyApproveChipOthers` | Waiting for another owner | unchanged |
| `copyApproveCheck` | Same code on your terminal? | shorter and direct |
| `copyApproveLabelApp` | App | unchanged |
| `copyApproveLabelInstance` | Instance | unchanged |
| `copyApproveLabelCommand` | Command | unchanged |
| `copyApproveLabelChange` | Change | unchanged |
| `copyApproveLabelBy` | Asked by | unchanged |
| `copyApproveLabelWhen` | Asked | unchanged |
| `copyApproveLabelFrom` | From | unchanged |
| `copyApproveLabelCredential` | Credential | unchanged |
| `copyApproveLabelExpires` | Expires | unchanged |
| `copyApproveConsoleProcess` | The app's console process (the channel declares %s). | sentence case and punctuation |
| `copyApproveWhatSession` | Approving opens one terminal session on this instance. It takes your passkey. | unchanged |
| `copyApproveWhatOwner` | Approving as an owner lets this session open. It takes your passkey. | smoother sentence |
| `copyApproveWhatSetting` | Approving makes this change at once. It takes your passkey. | unchanged |
| `copyApproveWaitingOwner` | Waiting for another owner. Send them this page's link. | shorter and clearer |
| `copyApproveButton` | Approve with your passkey | unchanged |
| `copyApproveDeny` | That wasn't me | unchanged |
| `copyApproveDenyNote` | Not yours? Deny the request. | avoids repeating the decided-page warning |
| `copyApproveEmailTitle` | Sign in with your passkey | unchanged |
| `copyApproveEmail` | Approving needs your passkey. Sign out, sign in with your passkey, then open this link again. | follows the UX note |
| `copyApproveNotBoundTitle` | Not confirmed | unchanged |
| `copyApproveNotBound` | That confirmation was for something else. Nothing was approved. Try again from the link. | unchanged |
| `copyApproveSpent` | That passkey confirmation was already used. Nothing was approved. Try again from the link. | unchanged |
| `copyIxApprovalNeeded` | interactive sessions on %s need a passkey approval for each session. update the carlos CLI (carlos update), or ask an owner to turn approvals off with carlos apps set %s --interactive-passkey off | unchanged |
| `copyIxApprovalDenied` | the session on %s was denied in the console. nothing was opened | unchanged |
| `copyIxApprovalExpired` | nobody approved the session on %s within 10 minutes. run the command again for a fresh code | unchanged |
| `copyIxApprovalNoKeymail` | this console cannot ask for a passkey approval right now, so the session cannot open. try again later | unchanged |
| `copyIxApprovalOneOwner` | sessions on %s need a second owner's approval, and the account has one owner. add an owner, or ask an owner to turn owner approval off | unchanged |
| `copyIxApprovalLimit` | too many of your sessions are waiting for approval. approve or cancel one, or wait for it to expire, then try again | unchanged |
| `copyIxRevokedAccess` | your access to %s changed while the session waited for approval. nothing was opened | unchanged |
| `copyIxRevokedInstance` | %s changed while the session waited for approval. nothing was opened. run the command again | unchanged |
| `copyIxRevokedConsole` | %s's console process changed while the session waited for approval. nothing was opened. run the command again | unchanged |
| `copyIxRevokedSettings` | %s's interactive settings changed while the session waited. nothing was opened. run the command again | unchanged |
| `copyIxAppLimit` | %s's %s session limit | unchanged |
| `auditSessionRequested` | asked for a session on %s running %s, waiting for a passkey approval (code %s) | unchanged |
| `auditSessionRequestCancelled` | the session request on %s was cancelled: %s | unchanged |
| `auditSessionExpired` | nobody approved the session request on %s in time | unchanged |
| `auditSessionCancelGone` | the terminal closed | unchanged |
| `auditSessionCancelRevoked` | access or the instance changed while it waited | unchanged |
| `auditSessionCancelMoot` | passkey approval was turned off, so it was not needed | unchanged |
| `copyDecidedApprovedTitle` | Approved | unchanged |
| `copyDecidedApproved` | Your terminal opens the session now. | unchanged |
| `copyDecidedOwnerApproved` | %s's terminal opens the session now. | unchanged |
| `copyDecidedAppliedTitle` | Settings changed | unchanged |
| `copyDecidedApplied` | %s now has %s. | unchanged |
| `copyDecidedDeniedTitle` | Denied | unchanged |
| `copyDecidedDenied` | Nothing was opened or changed. If you did not ask for this, revoke the credential in your settings. | unchanged |
| `copyDecidedExpiredTitle` | Expired | unchanged |
| `copyDecidedExpired` | This request waited too long. Run the command again for a fresh code. | unchanged |
| `copyDecidedGoneTitle` | Terminal closed | unchanged |
| `copyDecidedGone` | The terminal that asked has closed or stopped waiting. Nothing was approved. | unchanged |
| `copyDecidedCancelTitle` | Cancelled | unchanged |
| `copyDecidedCancelled` | This request was cancelled. Nothing was approved. | unchanged |
| `copyDecidedUsedTitle` | Already used | unchanged |
| `copyDecidedUsed` | This approval opened its session. Nothing more to do. | unchanged |
| `copyDecidedRefusedTitle` | Not changed | unchanged |
| `copyDecidedRefused` | This change can't be made now: %s. Nothing was changed. | unchanged |
| `copyDecidedRefusedOff` | interactive sessions are off | unchanged |
| `copyDecidedRefusedRules` | the app's settings changed while it waited | unchanged |
| `copyDecidedWaitingTitle` | Waiting | unchanged |
| `copyDecidedWaiting` | This request is waiting for someone else. Nothing more to do here. | unchanged |
| `copyDecidedSettingsLink` | Your settings | unchanged |
| `copyDecidedHomeLink` | Go to your apps | unchanged |
| `appsInteractiveUsage` | usage: carlos apps interactive <app> [--account <sqid\|name>] [--account-id <sqid>] [--console <origin>]<br><br>whether interactive sessions are on for the app, who approves each session, and how long a session may last. any member of the app can read it; carlos apps set changes it. | unchanged |
| `appsInteractiveDirectMode` | apps interactive works through a console, but this shell is in direct bucket mode (CARLOS_DEPLOYMENT_BUCKET or CARLOS_DEPLOYMENT_DIR is set). log in instead with carlos auth login --console <url> | clearer instruction |
| `appsInteractiveNotFound` | not found: either %s is not an app in this account, or this console predates carlos apps interactive (update the console, then run this again) | unchanged |
| `appsInteractiveError` | apps interactive: %v | unchanged |
| `appsInteractiveUnreadable` | apps interactive: unreadable response: %w | unchanged |
| `appsSetPasskeyUsage` | --interactive-passkey on\|off            whether each session needs a passkey approval in the console. on unless an owner turned it off; turning it off needs that owner's passkey approval | unchanged |
| `appsSetOwnerUsage` | --interactive-owner-approval on\|off     whether each session also needs another owner's passkey approval, after the person who asks. requires passkey approval on and at least two owners | states both prerequisites plainly |
| `appsSetLimitUsage` | --interactive-limit <duration>\|none     how long a session may last: whole minutes from 5m to 6h, like 30m or 2h. none means no app limit; the 6 hour maximum still applies | clearer meaning of `none` |
| `appsSetFlagPasskey` | on or off: whether each terminal session needs a passkey approval in the console | unchanged |
| `appsSetFlagOwnerApproval` | on or off: whether each terminal session also needs another owner's passkey approval | unchanged |
| `appsSetFlagLimit` | how long a terminal session may last: whole minutes from 5m to 6h, like 30m or 2h, or none | unchanged |
| `appsSetBadOnOff` | apps set: --%s accepts on or off, not %q | clearer error |
| `appsSetBadLimit` | apps set: --interactive-limit is whole minutes from 5m to 6h, like 30m or 2h, or none, not %q | unchanged |
| `appsSetOffAndPasskeyOff` | apps set: --interactive off and --interactive-passkey off cannot be used together. turning interactive sessions off or on always turns passkey approval back on. turn sessions on first, then turn approvals off | clearer sequence |
| `appsSetPolicyNotFound` | not found: either %s is not an app in this account, or this console predates --interactive-passkey (update the console, then run this again) | unchanged |
| `appsSetPolicyPasskeyOn` | %s: each session needs a passkey approval in the console | unchanged |
| `appsSetPolicyOwnerOn` | %s: each session needs a passkey approval in the console, then another owner's approval | unchanged |
| `appsSetPolicyPasskeyOff` | %s: sessions open without a passkey approval | unchanged |
| `appsSetPolicyLimit` | %s: sessions end after %s | unchanged |
| `appsSetPolicyNoLimit` | %s: no session limit of its own. sessions end after 6 hours at most | unchanged |
| `appsSetPolicyWhileOff` |   these settings apply while interactive sessions are on | unchanged |
| `appsSetPasskeyReset` | %s: passkey approval is back on because turning interactive sessions on or off always turns it back on. an owner can turn it off again with carlos apps set %s --interactive-passkey off | smoother sentence |
| `appsSetPasskeyDefault` |   each session needs a passkey approval by default. an owner can turn that off with carlos apps set %s --interactive-passkey off | unchanged |
| `appsSetLimitHour` | 1 hour | unchanged |
| `appsSetLimitHours` | %d hours | unchanged |
| `appsSetLimitMinute` | 1 minute | unchanged |
| `appsSetLimitMinutes` | %d minutes | unchanged |
| `appsSetLimitJoin` |  and  | unchanged |
| `appsSetApprovalPrompt` | changing %s's interactive settings needs your passkey approval.<br>open %s<br>and check it shows %s; waiting up to 10 minutes; Ctrl-C cancels | lower-case CLI style and avoids a new sentence after the line break |
| `appsSetApprovalApproved` | approved. %s's interactive settings have changed | unchanged |
| `appsSetApprovalDenied` | apps set: the change to %s's interactive settings was denied in the console. nothing changed | unchanged |
| `appsSetApprovalExpired` | apps set: nobody approved the change to %s's interactive settings in time. nothing changed | unchanged |
| `appsSetApprovalCancelled` | apps set: the change to %s's interactive settings was cancelled in the console (%s). nothing changed | unchanged |
| `appsSetApprovalYouCancelled` | cancelled. nothing changed | unchanged |
| `appsSetApprovalCancelFailed` | could not cancel the request in the console (%v). nobody can approve it after 10 minutes | unchanged |
| `appsSetApprovalUnknown` | apps set: the console answered with an approval state this version of carlos does not know (%s) | unchanged |
| `sessionApprovalMsg` | %s needs your approval to open this session.<br>open %s<br>and check it shows %s; waiting up to 10 minutes; Ctrl-C cancels | lower-case CLI style |
| `sessionOwnerApprovalMsg` | %s: you approved. the session now waits for another owner of the account. send them %s and ask them to check it shows %s; Ctrl-C cancels | avoids a new sentence before the key instruction |
| `sessionAppLimitMsg` | %s: the session ended at %s | unchanged |

## Section 3

| key | final text |
|---|---|
| `copyApproveCheck` | Same code on your terminal? |
| `copyApproveWaitingOwner` | Waiting for another owner. Send them this page's link. |
| `copyApproveDenyNote` | Not yours? Deny the request. |
| `stepUpUnavailable` | Keymail can't confirm your passkey right now. Nothing was changed. Try again in a moment. |
| `copyApproveEmail` | Approving needs your passkey. Sign out, sign in with your passkey, then open this link again. |

## Section 4

| key | new |
|---|---|
| `DOC-cli-1` | `--interactive on` lets any member open a terminal session on the app's instances with `carlos run -it` or `carlos console`. A session can read and change everything the instance can, so it is off until an owner turns it on. Any member can turn it off. Each session also needs a passkey approval. [Interactive sessions](#interactive-sessions) below explains how that works and how to change it. |
| `DOC-cli-2` | Every terminal session, from `carlos run -it` or `carlos console`, needs a passkey approval in the console before it opens. This is on for every app with interactive sessions on, so a stolen CLI credential alone cannot open a shell on your instances. [carlos run](#carlos-run) shows what you see when you open one. |
| `DOC-cli-3` | `--interactive-passkey on\|off`: whether each session needs a passkey approval. It is on unless an owner turns it off. |
| `DOC-cli-4` | `--interactive-owner-approval on\|off`: whether each session also needs another owner of the account to approve it with their passkey, after the person who asked. It needs passkey approval on and at least two owners. |
| `DOC-cli-5` | `--interactive-limit <duration>\|none`: how long a session may last, in whole minutes from `5m` to `6h`, such as `30m` or `2h`. `none` leaves the 6 hour maximum. A change applies from the next session. |
| `DOC-cli-6` | Any member can make sessions stricter: turn an approval on, or set or lower the limit. Making them less strict, by turning an approval off or raising or removing the limit, is for owners and needs the owner's passkey too. `carlos apps set` prints a link and a code, and waits up to 10 minutes while you approve the change in the console. `Ctrl-C` cancels it. Passkey approval can only be turned off while interactive sessions are on. |
| `DOC-cli-7` | Turning interactive sessions on or off always turns passkey approval back on. Owner approval and the limit are kept. A deploy script that runs `carlos apps set <app> --interactive on` each time therefore turns approvals back on for an app an owner had turned them off for. |
| `DOC-cli-8` | After the console upgrade that brought this in, approval is on for every app that already had interactive sessions on. An older `carlos` is refused with a message telling you to update it with `carlos update`. Sessions need a terminal, so no unattended job is affected. Plain `carlos run`, without `-it`, needs no approval. |
| `DOC-cli-9` | Shows whether interactive sessions are on for an app, who approves each session, and how long a session may last. Any member of the app can run it. `carlos apps set` changes these settings. |
| `DOC-cli-10` | With `-it`, the command runs in a terminal session instead: what you type goes to it and its screen comes back, so a REPL or a shell works. The app must allow it first, with `carlos apps set <app> --interactive on`, which only an owner can do. A session ends when the command exits, after 30 minutes without a keystroke, at 6 hours or at the app's shorter limit, or soon after your connection drops. A deploy, a restart or a move of the instance ends it too. `Ctrl-C` and `Ctrl-D` go to the command. One session at a time per instance, beside any run. Who opened it, where, when it ended and how are in the audit log. What you type and what it prints are not kept. |
| `DOC-cli-11` | Before the session opens, you approve it with your passkey. `carlos` prints a link and a code: |
| `DOC-cli-12` | Open the link in a browser signed in to the console, on this computer or another device such as your phone. Check that the page shows the same code, the app, the instance and the command, then approve with your passkey. If you did not ask for it, choose **That wasn't me**. With owner approval on, `carlos` then prints a second link. Send it to another owner of the account, and the session opens once they approve it too. If nobody approves within 10 minutes, nothing opens. Run the command again for a fresh code. [Interactive sessions](#interactive-sessions) explains how an owner changes this. |
| `DOC-cli-13` | `carlos run` exits with the command's own status, 128 plus the signal number when a signal ended it, 124 when it timed out, 125 when it was interrupted or the instance let go of it without a result, 130 when you cancelled it, 3 when the box refused it or did not pick it up within 60 seconds, and 2 when the console refused it. |
| `DOC-cli-14` | A session exits with the command's own status, 124 when it ended for lack of keystrokes or at its time limit, 125 when it was interrupted or its box's connection dropped, 130 when you cancelled it before it started, 3 when the box refused it or none opened it within 60 seconds, 2 when the console refused it, and 1 when `carlos` lost its connection to the console. |
| `DOC-cli-15` | It needs the same passkey approval before it opens, with the same link and code. See [carlos run](#carlos-run). |
| `DOC-rootfs-1` | A console runs the same way, in a terminal session. Sessions are off until an owner turns them on for the app, and each one needs a passkey approval in the console ([interactive sessions](/docs/cli#interactive-sessions)). Then `carlos console` starts the app's console process, and `carlos run -it` starts any other command, such as a shell. |
| `DOC-notes-1` | Draft for the release that ships the interactive passkey gate. |
| `DOC-notes-2` | **After the console upgrade, every app with interactive sessions on needs a passkey approval for each session.** When someone runs `carlos console` or `carlos run -it`, `carlos` prints a link and a code, and the session opens once they approve it in the console with their passkey. An owner can turn this off for an app with `carlos apps set <app> --interactive-passkey off`, and that change itself needs the owner's passkey approval. |
| `DOC-notes-3` | - **Older CLIs are refused, not left waiting.** An older `carlos` gets a message telling the person to update with `carlos update`, or to ask an owner to turn approvals off. `carlos run -it` and `carlos console` already need a terminal, so no unattended job breaks. |
| `DOC-notes-4` | - **Two new settings control the gate.** `--interactive-owner-approval on` makes each session also wait for another owner's passkey approval. `--interactive-limit 30m` ends sessions sooner than the 6 hour maximum. `carlos apps interactive <app>` shows all of them to any member. |
| `DOC-notes-5` | - **Turning interactive sessions on again turns approvals back on.** Any `carlos apps set <app> --interactive on`, including one a deploy script repeats on every run, requires approval again for an app an owner had made ungated. Owner approval and the limit are kept. |
| `DOC-notes-6` | - **Older CLIs report a shorter app limit as a 6-hour limit.** The session still ends at the app's limit. |
| `DOC-notes-7` | - **Plain `carlos run` is not covered.** A run without `-it` needs no approval, as before. |
| `DOC-notes-8` | - **A console rolled back to before this release removes the gate.** It ignores the approval settings and opens sessions without an approval. |
| `DOC-notes-9` | - **No box roll is needed.** Only the console and the CLI change. |

## Flags

- I omitted `approvalStatePending`, `approvalStateApproved`, `approvalStateDenied`, `approvalStateExpired`, `approvalStateCancelled`, `appsInteractiveNoSetting`, `appsSetApprovalIncomplete`, and `appsSetApprovalNoPolicy` because the brief classifies them as internal state or diagnostic fragments rather than human-facing copy.
- No placeholders were reordered or removed.
- No files were edited.