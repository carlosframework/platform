# Release notes draft: a passkey approval for every interactive session

Draft for the release that ships the interactive passkey gate.

---

**After the console upgrade, every app with interactive sessions on needs a passkey approval for each session.** When someone runs `carlos console` or `carlos run -it`, `carlos` prints a link and a code, and the session opens once they approve it in the console with their passkey. An owner can turn this off for an app with `carlos apps set <app> --interactive-passkey off`, and that change itself needs the owner's passkey approval.

- **Older CLIs are refused, not left waiting.** An older `carlos` gets a message telling the person to update with `carlos update`, or to ask an owner to turn approvals off. `carlos run -it` and `carlos console` already need a terminal, so no unattended job breaks.
- **Two new settings control the gate.** `--interactive-owner-approval on` makes each session also wait for another owner's passkey approval. `--interactive-limit 30m` ends sessions sooner than the 6 hour maximum. `carlos apps interactive <app>` shows all of them to any member.
- **Turning interactive sessions on again turns approvals back on.** Any `carlos apps set <app> --interactive on`, including one a deploy script repeats on every run, requires approval again for an app an owner had made ungated. Owner approval and the limit are kept.
- **Passkey approval requires a passkey sign-in.** Each person approves their own session. Someone who signs in to the console with an email link cannot open a console session or turn passkey approval off. The approve page tells them this before they try. An owner who signs in with a passkey can turn passkey approval off for the app. The person can also start signing in with a passkey. Any member can still turn interactive sessions off.
- **Older CLIs report a shorter app limit as a 6-hour limit.** The session still ends at the app's limit.
- **Plain `carlos run` is not covered.** A run without `-it` needs no approval, as before.
- **A console rolled back to before this release removes the gate.** It ignores the approval settings and opens sessions without an approval.
- **No box roll is needed.** Only the console and the CLI change.
