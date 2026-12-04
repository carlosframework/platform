# Luna copy result, delta 2: passkey approval for interactive sessions

Approved by delegation (Luna). Model gpt-5.6-luna via codex, reasoning high, read-only, run 2026-12-04 against docs/superpowers/specs/LUNA-COPY-BRIEF-INTERACTIVE-PASSKEY-DELTA2.md. Superseded by delta 3 (its docs wording named a way back that does not work; Fable branch R2 P2-2); not applied. Unedited below.

| key | new | why |
|---|---|---|
| `copyApproveChipEmail` | `Needs a passkey sign-in.` | Adds the required sentence-ending full stop. |
| `copyApproveEmailOnly` | `Approving needs a passkey sign-in. You signed in with an email link, so you cannot approve sessions or turn passkey approval off. Sign out, then sign in with your passkey.` | Uses direct, plain wording and states both restrictions clearly. |

**DOC-cli-1**

Approving needs a passkey sign-in. If you sign in to the console with an email link, you cannot approve sessions or turn passkey approval off. The approve page says so and offers only **That wasn't me**. In an account whose members all sign in by email, nobody can open a session until someone signs in with a passkey. Any member can still turn interactive sessions off.

**DOC-notes-1**

- **Approving needs a passkey sign-in.** People who sign in to the console with an email link cannot approve sessions or turn passkey approval off. The approve page tells them before they try. An account whose members all sign in by email cannot open console sessions after this upgrade until someone signs in with a passkey. Any member can still turn interactive sessions off.

**Flags**

None. No placeholders or command and flag names were changed. No files were edited.