# Copy pass brief (delta 1): passkey approval for interactive sessions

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

A short delta after the main pass (`LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md`,
already applied). Nine new strings came from review fixes. Same house
rules, same casing: all nine are CLI-style lower-case lines (the
`audit*` ones are activity-log sentences shown after a name; keep their
case style). Keep every placeholder and its order.

| key | current | context |
|---|---|---|
| `appsSetApprovalApprovedFirst` | the change to %s's interactive settings was approved before the cancel reached the console. it has been applied | CLI, after Ctrl-C, when the console says the change was already approved. %s = app |
| `appsSetApprovalCancelUnknown` | could not confirm whether the change to %s's interactive settings was cancelled. carlos apps interactive %s shows the settings in force | CLI, after Ctrl-C when the cancel's answer is unknown. %s = app, app |
| `auditPolicyExpired` | nobody approved the request for %s on %s in time | activity log. %s = the change (e.g. "passkey approval off"), the app |
| `auditSessionCancelGoneApproved` | the terminal went away after it was approved | activity log: the reason part of "the session request on %s was cancelled: <reason>" |
| `copyIxRevokedTrashed` | %s was trashed while the session waited for approval. nothing was opened | CLI refusal. %s = app |
| `copyIxRevokedRenamed` | %s was renamed while the session waited for approval. nothing was opened | CLI refusal. %s = app |
| `copyIxRevokedMoved` | %s was moved to another account while the session waited for approval. nothing was opened | CLI refusal. %s = app |
| `copyIxRevokedRemoved` | %s was removed while the session waited for approval. nothing was opened | CLI refusal. %s = app |
| `copyIxRevokedRestart` | the console restarted while the session waited for approval. nothing was opened. run the command again | CLI refusal |

## Answer

A Markdown table `key | new | why` for all nine (`new` equal to current
where no change is needed), then `Flags` for anything Paul must decide.
Do not edit any files.
