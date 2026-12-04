# Luna copy result, delta 3: passkey approval for interactive sessions

Approved by delegation (Luna). Model gpt-5.6-luna via codex, reasoning high, read-only, run 2026-12-04 against docs/superpowers/specs/LUNA-COPY-BRIEF-INTERACTIVE-PASSKEY-DELTA3.md. Applied verbatim. Unedited below.

| key | new | why |
|---|---|---|
| `copyApproveChipEmail` | Passkey sign-in required. | States the blocked approval state directly. |
| `copyApproveEmailOnly` | You signed in with an email link, so you cannot approve this request. Each person must approve their own session with a passkey. An owner must sign in with a passkey to turn passkey approval off for the app. | Covers both blocked actions and the valid owner recovery path. |
| `DOC-cli-1` | Passkey approval requires a passkey sign-in. Each person approves their own session. Someone who signs in to the console with an email link cannot open a session or turn passkey approval off. The approve page explains this and offers only **That wasn't me**. An owner who signs in with a passkey can turn passkey approval off for the app. The person can also start signing in with a passkey. Any member can still turn interactive sessions off. | Makes the per-person rule and both recovery paths explicit. |
| `DOC-notes-1` | - **Passkey approval requires a passkey sign-in.** Each person approves their own session. Someone who signs in to the console with an email link cannot open a console session or turn passkey approval off. The approve page tells them this before they try. An owner who signs in with a passkey can turn passkey approval off for the app. The person can also start signing in with a passkey. Any member can still turn interactive sessions off. | Keeps the release note concise while preserving the restrictions and recovery options. |

Flags

- No placeholders were present.
- No flag, command, or JSON field names changed.
- No em dashes or en dashes used.
- No files were edited. Pre-existing working-tree changes were left untouched.