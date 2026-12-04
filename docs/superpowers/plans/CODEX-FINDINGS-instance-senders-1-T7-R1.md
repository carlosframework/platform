# Tasks 7-8 review, round 1 (Astra, gpt-6-astra, on 4ad0bb3d8)

Reviewed `7dc39e668..4ad0bb3d85ae3752841324b26ce68ed03fe42859`. **No P1 findings; six P2 findings.** Static review only; no files changed or tests run.

1. **P2 — Domain conflicts never reach the required 409 response.**
   [apimail.go:1074](internal/console/apimail.go:1074) and [apimail.go:1233](internal/console/apimail.go:1233) do not handle `AddressesInUseError`. Removing a domain used by an instance address, or adding it to another app, falls through to generic 502 advice to retry. The new mapping in `writeInstanceSenderError` is never called by these handlers.
   **Fix:** map this error in both domain handlers to 409 with the approved count/pin message; test grants, reservations and releases through HTTP.
   **Invariant:** persistent address dependencies produce an actionable conflict, not a transient backend failure.

2. **P2 — Pausing a nonexistent sender returns 502 instead of 404.**
   [apiinstancesender.go:413](internal/console/apiinstancesender.go:413) calls `SetSenderPaused`, which returns `ErrNotProvisioned` for a missing sender ([walk.go:1368](internal/mail/walk.go:1368)). The error mapper does not handle it, so the later nil-sender 404 is unreachable. A removing sender also takes this generic failure path.
   **Fix:** distinguish missing and removing senders inside the mutation path and map them to 404 and 409 respectively.
   **Invariant:** sender lifecycle refusals retain their documented HTTP meaning.

3. **P2 — Failed hold-state reads can report “sending.”**
   [apiinstancesender.go:234](internal/console/apiinstancesender.go:234) logs an app-sender read failure and continues. If that record carries `InstancesPause`, the response omits the hold and reports `sending` for an otherwise unpaused sender. This affects status and mutation replies.
   **Fix:** return 502 when the app sender cannot be read; add a read-failure witness with an existing plan hold.
   **Invariant:** unknown enforcement state must not be reported as permission to send.

4. **P2 — New error-returning CLI verbs still terminate the process during setup.**
   [mail_instance_cli.go:106](mail_instance_cli.go:106) and [mail_instance_cli.go:241](mail_instance_cli.go:241) call `requireMailAPISession`, whose failure paths call `log.Fatal` ([mail_cli.go:259](mail_cli.go:259)). For example, invoking a new verb in direct-bucket mode exits instead of returning its error to the dispatcher.
   **Fix:** use error-returning session/account resolution and propagate setup failures through the new verbs.
   **Invariant:** new commands return errors; the dispatcher owns process termination.

5. **P2 — Required boundary witnesses are replaced by lower-level checks.**
   [apiinstancesender_test.go:176](internal/console/apiinstancesender_test.go:176) tests pause/cap functions directly, never the `host` HTTP routing or its three request shapes. [apiinstancesender_test.go:233](internal/console/apiinstancesender_test.go:233) classifies two invented keys with `{}` bodies rather than capturing actual create/grant/revoke/remove writes through `ClaimMailStore`. These tests can pass despite a broken handler or an additional incorrectly scoped write.
   **Fix:** implement the planned HTTP pause/cap matrix and capture/classify every actual mutation from all four operations.
   **Invariant:** witnesses exercise the production authority boundary and complete write set.

6. **P2 — CLI documentation promises a cap operation the CLI cannot perform.**
   [cli.md:2832](docs/site/cli.md:2832) says `pause`/`resume --host` changes the cap. Neither command accepts a cap flag, and its request contains only `paused` and `host`. The three explicitly planned command headings are also absent; their text was appended under the existing email section.
   **Fix:** correct the behavioral claim or implement the cap flag, and add the `email instance`, `email addresses`, and `email per-instance` headings.
   **Invariant:** documented commands expose the behavior they promise.

The inspected role registrations admit `mail` to exactly the five sender doors, with Admin included. Mint and resolve reject account-wide mail rows. App binding precedes existence checks; writes select the principal-kind budget. The six claim fixtures, read probe and six `linkedRefuse` entries are present.

Census verdicts, including earlier-slice changes against local `origin/main`:

- **`.` — APPROVE:** CLI dispatch, requests and rendering; no new root-local authority. Reviewed `mail_cli.go:2098`, `mail_instance_cli.go:106`, and `services.go:175`.
- **`internal/svcrole` — APPROVE:** catalogue addition preserves explicit door admission and Admin’s union (`svcrole.go:90`).
- **`internal/mailer` — APPROVE:** sender lookup derives from the stamped host and validates ID, scope, host and removal; tenant remains app-derived (`policy.go:150`, `policy.go:277`, `ses.go:80`).
- **`internal/mailsubmit` — APPROVE:** additive refusal code only (`proto.go:54`).
- **`internal/mailwire` — APPROVE:** additive projections, canonical address checks, reversible tag validation and app-exclusive domain enforcement (`instance.go:49`, `instance.go:115`, `instance.go:138`, `mailwire.go:108`).

Round 1 has no P1: apply the P2 fixes without reopening review, retaining the required census and changed-security checks.

**READY AFTER FIXES**