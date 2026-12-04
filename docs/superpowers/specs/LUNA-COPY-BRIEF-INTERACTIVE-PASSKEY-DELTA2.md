# Copy pass brief (delta 2): passkey approval for interactive sessions

You are reviewing user-facing strings for a hosting platform's CLI, console
and docs. Paul, the owner, delegated this review to you. Apply his house
rules and return improved strings.

The feature: an app can let its members open a live terminal on a running
instance (`carlos console`, `carlos run -it`). From this release, each such
session needs a **passkey approval** by the person opening it: the CLI
prints a link and a code, the person opens the link in the console, checks
the code matches, and confirms with their passkey. This is **on by
default** for every app with interactive sessions on. An owner can turn it
off (`--interactive-passkey off`), which itself needs that owner's passkey
approval through the same link and code. An app can also require a
**second owner's** approval after the requester's
(`--interactive-owner-approval on`), and can set a **session limit**
(`--interactive-limit 30m`, 5 minutes to 6 hours). Turning interactive
sessions on or off always turns passkey approval back on. `carlos apps
interactive <app>` shows the settings. Every request, approval, denial and
session is in the app's activity log. The spec is
`docs/superpowers/specs/2026-12-03-interactive-passkey-gate-design.md`; read
it for anything this brief leaves unclear.

## House rules

- Plain words, short sentences, no jargon, no marketing tone, no
  exclamation marks.
- No em dashes or en dashes used as dashes. Where you would use one, end the
  sentence with a full stop and start a separate sentence that **continues
  in lower case**, the way Go error strings and this CLI write. Paul's own
  example: "could not provision the store — re-run `carlos store create` to
  resume" becomes "could not provision the store. re-run `carlos store
  create` to resume". If the second half is a bare command with no verb,
  give it a verb: "not approved for object storage. run `carlos store
  apply` to ask for it". Semicolons are fine; the rule is about em dashes.
- Casing by kind:
  - **CLI and door strings** (everything in sections 1 to 3 below except
    the rows marked *flash*, *alert*, *help paragraph* or *table*): lower
    case at the start and after every full stop, no full stop at the very
    end. Flag names, command names, variable names, `IP`, `CPU`, `IO`,
    `MiB`, `NAT64` and size names keep their own spelling.
  - **Browser flashes** (marked *flash*), the **alert** (marked *alert*),
    **help paragraphs** (marked *help paragraph*) and **docs** (section 4):
    ordinary sentence case with full stops, as the surrounding text has.
    They still use no em dashes.
  - **Table headings and cell words** (marked *table*): keep their form
    (upper-case headings, lower-case words).
- Keep every placeholder (`%s`, `%d`, `%q`, `%v`) and their order. Go cannot
  reorder them. If a placeholder must move, say so in Flags instead.
- Leave flag names (`--interactive`, `--interactive-passkey`, `--interactive-owner-approval`, `--interactive-limit`, `--account`, ...), command
  names (`carlos apps set`, `carlos apps show`, `carlos instances set`,
  `carlos status --layout`, `carlos auth login --console <url>`), JSON field
  names (`passkey`, `owner_approval`, `limit_seconds`,
  `interactive`), variable names exactly as they
  are.
- Do not name the product. Use neutral examples only (`shop`,
  `shop-a.example.com`, `10.0.5.20`, `shop-1`, `WXYZ-4823`); never a real customer.
- Human text only. Internal error fragments, log lines, diagnostics and
  JSON keys are out of scope and not listed.
- A `<br>` in a cell is a line break. Keep the breaks of a multi-line
  string where they are unless you have a reason.
## Scope

A second short delta (the main pass and delta 1 are applied). Paul ruled
that people who sign in to the console by an emailed link cannot approve
sessions (an email sign-in is not a passkey), and that the approve page,
the docs and the release notes must say so up front. Two console page
strings (browser text: sentence case with full stops) and the new docs
sentences below. Keep placeholders, flag and command names.

| key | current | context |
|---|---|---|
| `copyApproveChipEmail` | Needs a passkey sign-in | state chip on the approve page for someone signed in by email link |
| `copyApproveEmailOnly` | Approving needs a passkey sign-in. Email link sign-ins can't approve: sign out, then sign in with your passkey. | the notice under the chip; the Approve button is hidden, Deny stays |

Docs (sentence case), as a diff:

```diff
commit 2e37eb66974ca4014bb1d3c30616cddf52c71668
Author: Paul Campbell <paul@tito.io>
Date:   Fri Dec 4 13:23:27 2026 +0000

    console, docs: say up front that email sign-ins cannot approve
    
    Paul's ruling A: an email-link browser session stays unable to approve
    (fail-closed; the approve POST already refuses it). Until now that was
    found out only on pressing Approve. The approve page's GET now says it
    first for an email-method session that would otherwise approve: a
    "Needs a passkey sign-in" chip and one sentence, no Approve button and
    no "what approving does" line; Deny stays.
    
    docs/site/cli.md (Interactive sessions) and the release notes say that
    people who sign in by email link cannot approve sessions or turn
    approvals off, and that an account whose members all sign in by email
    cannot open sessions after the upgrade until someone signs in with a
    passkey; any member can still turn interactive sessions off.
    
    Co-Authored-By: Claude Opus 5.5 <noreply@anthropic.com>

diff --git a/docs/site/cli.md b/docs/site/cli.md
index 6b305a96c..5d819b107 100644
--- a/docs/site/cli.md
+++ b/docs/site/cli.md
@@ -291,6 +291,8 @@ Any member can make sessions stricter: turn an approval on, or set or lower the
 
 Turning interactive sessions on or off always turns passkey approval back on. Owner approval and the limit are kept. A deploy script that runs `carlos apps set <app> --interactive on` each time therefore turns approvals back on for an app an owner had turned them off for.
 
+Approving needs a passkey sign-in. If you sign in to the console with an email link, you cannot approve sessions or turn approvals off: the approve page says so and offers only **That wasn't me**. In an account whose members all sign in by email, nobody can open a session until someone signs in with a passkey. Any member can still turn interactive sessions off.
+
 After the console upgrade that brought this in, approval is on for every app that already had interactive sessions on. An older `carlos` is refused with a message telling you to update it with `carlos update`. Sessions need a terminal, so no unattended job is affected. Plain `carlos run`, without `-it`, needs no approval.
 
 #### carlos apps interactive
diff --git a/docs/superpowers/notes/release-notes-interactive-passkey.md b/docs/superpowers/notes/release-notes-interactive-passkey.md
index 5256a24ff..a1225adde 100644
--- a/docs/superpowers/notes/release-notes-interactive-passkey.md
+++ b/docs/superpowers/notes/release-notes-interactive-passkey.md
@@ -9,6 +9,7 @@ Draft for the release that ships the interactive passkey gate.
 - **Older CLIs are refused, not left waiting.** An older `carlos` gets a message telling the person to update with `carlos update`, or to ask an owner to turn approvals off. `carlos run -it` and `carlos console` already need a terminal, so no unattended job breaks.
 - **Two new settings control the gate.** `--interactive-owner-approval on` makes each session also wait for another owner's passkey approval. `--interactive-limit 30m` ends sessions sooner than the 6 hour maximum. `carlos apps interactive <app>` shows all of them to any member.
 - **Turning interactive sessions on again turns approvals back on.** Any `carlos apps set <app> --interactive on`, including one a deploy script repeats on every run, requires approval again for an app an owner had made ungated. Owner approval and the limit are kept.
+- **Approving needs a passkey sign-in.** People who sign in to the console with an email link cannot approve sessions or turn approvals off; the approve page says so before they try. An account whose members all sign in by email cannot open console sessions after this upgrade until someone signs in with a passkey. Any member can still turn interactive sessions off.
 - **Older CLIs report a shorter app limit as a 6-hour limit.** The session still ends at the app's limit.
 - **Plain `carlos run` is not covered.** A run without `-it` needs no approval, as before.
 - **A console rolled back to before this release removes the gate.** It ignores the approval settings and opens sessions without an approval.
```

## Answer

A Markdown table `key | new | why` for the two constants, then the full
new text of each changed docs paragraph or bullet keyed `DOC-cli-1`,
`DOC-notes-1` (in order), then `Flags`. Do not edit any files.
