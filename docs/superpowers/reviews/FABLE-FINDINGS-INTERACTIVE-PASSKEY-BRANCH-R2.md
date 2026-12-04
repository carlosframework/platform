Reviewer: Fable (claude-fable-5-2, claude -p, read-only tools), tip 8e373bedb. Final answer verbatim below.

# Whole-branch review, round 2 (Fable): interactive passkey gate at `8e373bedb`

No P1. Two P2s and three P3s. Targeted tests pass: `internal/console` (`TestIx|TestSessionApprov|TestStepUp|TestInteractivePolic|TestApproval|TestAuditEnded|TestTeamRole`) and the root package (`TestAppsSet|TestInteractive|TestSession`). The root-package run needed the sandbox off because the default Go cache is read-only inside it. `go build ./...` and `go vet` were not completed for the same reason, and I did not rerun them. No files edited.

## Round-1 P2s

- **Fable P2-1** (email sign-ins cannot approve, unsaid): partly. The page, docs and release notes now say it (`2e37eb669`), but the docs sentence is incomplete (P2-2 below).
- **Fable P2-2** (spent approval, CLI gone, no trail): resolved. Both sites write the row (`apiinteractiveapproval.go:154`, `apiinteractive.go:354`).
- **Fable P2-3** (cancelled refusal always blames the instance): resolved (`cancelledRefusal`, `apiinteractiveapproval.go:434`).
- **Astra P2-1** (Ctrl-C says "nothing changed" after an approval): partly. The Ctrl-C arm is fixed; the 11-minute limit arm still makes the claim (P2-1 below).
- **Astra P2-2** (background expiry has no activity row): resolved. Every expiry path sets `audited = 0` and the sweep writes one row, after housekeeping.

## P2

**P2-1. The limit arm still says "nothing changed" when the outcome is unknown.**
- **Evidence:** `apps_swap.go:684-689`. On `limit.C`, any `cancelApproval` answer other than approved-with-policy returns `appsSetApprovalExpired` ("nobody approved… nothing changed"). That includes the zero state a failed DELETE returns.
- **Failure:** the laptop loses its network at minute 7 of `--interactive-passkey off`. Polls fail silently (`continue`, line 701). The owner approves on a phone at minute 8, and the policy is loosened. At minute 11 the DELETE fails too. The CLI prints "could not cancel…" and then "nobody approved the change… nothing changed".
- **Why it is reachable:** the server expires the approval at 10 minutes and the CLI waits 11, so this arm only runs when polls have been failing.
- **Fix:** on the limit arm, report cancelled, denied or expired as today, and anything else with `appsSetApprovalCancelUnknown`, as `reportCtrlC` does. Add a test for the limit arm with a failed DELETE; none exists.
- **Invariant:** only a state that rules the change out says nothing changed (Astra R1 P2-1's family).

**P2-2. The email sign-in paragraph names a way back that does not work for the people it describes.**
- **Evidence:** `docs/site/cli.md:294` and the release-notes bullet say "nobody can open a session until someone signs in with a passkey". But only the requester can approve their own session (`sessionapprove.go:140-145`), and a non-Keymail address has no passkey sign-in at all (`emailsignin.go:105-121`).
- **Failure:** in a mixed account, a member who signs in by email reads that a colleague's passkey sign-in fixes it. It does not. Their own `carlos console` still waits 10 minutes and expires.
- **Fix:** say that each person approves their own session, so someone who signs in by email cannot open one. Name the two real ways back: an owner with a passkey turns passkey approval off for the app, or the person gets a passkey sign-in. Give `copyApproveEmailOnly` the same shape; "sign in with your passkey" is a dead end for someone who has none.
- **Process note:** the two new strings and both doc paragraphs from `2e37eb669` have no Luna result on the branch. The delta 2 brief exists but is untracked. Fold this fix into that pass before merge.
- **Invariant:** an upgrade that removes a working capability names a way back that works (Fable R1 P2-1's family).

## P3

- **A ready or owner-pending row that expires is logged as "nobody approved".** `endedApprovalRow` uses `auditSessionExpired` for every expired session row, so the log can read "approved" and then "nobody approved… in time". The door wrote the same sentence before. A sentence keyed on the state at expiry would be truer, but the row no longer holds that state once expired.
- **An owner still sees the requester's deny copy.** "That wasn't me" and "Not yours? Deny the request." (`interactivecopy.go:136-137`) show to an owner deciding someone else's request. Carried from round 1; could ride delta 2.
- **A Ctrl-C at the limit is logged as a CLI cancel, not an expiry.** `CancelApproval` has no expiry condition, so a DELETE on a lapsed pending row writes "cancelled" rather than "expired". Harmless.

## Checked and sound

- **Task 7 reader fit (`bfc60e552`):** `spliced` is set before the leg writers start and before `open` is sent, so no terminal frame is dropped. `awaitBox` and the wait both consume `alive`. `rc.spent` cannot be true on a rolled-back consume, because `lifetimesStep` returns the function's own result and a cancelled context fails the commit.
- **Main's owner roles (v0.45.0):** `approvalStage` and the owner count read roles inside the applying transaction, so a demotion mid-approval is refused without the member lock. Role changes use the unchanged `requireFreshAuth` path. "Add an owner" in `copyIxApprovalOneOwner` is now something a person can do.
- **Expiry audit:** the 90-day prune cannot outrun the sweep. Rows from before the column default to audited. A claim-gated console skips both the sweep and the audit.
- **Merge bookkeeping:** the census chain order, seal and `routeDecls` digest are the only conflict hunks, and the console tests pass on the merged tree.
- **Tests:** the new tests assert state and copy, use seams rather than sleeps, and the email GET test also checks the passkey session's page is unchanged.

**READY AFTER FIXES**
