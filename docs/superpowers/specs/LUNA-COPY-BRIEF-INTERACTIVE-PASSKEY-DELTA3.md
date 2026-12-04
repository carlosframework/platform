# Copy pass brief (delta 3): email sign-ins and the passkey gate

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
## Facts (from review; your delta-2 wording got one wrong)

- Each person approves their OWN session. Nobody else's passkey sign-in
  lets an email-signed-in person open a session.
- Someone who signs in to the console with an emailed link cannot approve
  a session and cannot approve turning passkey approval off.
- The two ways back that work: an owner who signs in with a passkey turns
  passkey approval off for the app (`carlos apps set <app>
  --interactive-passkey off`, approved with their passkey); or the person
  starts signing in with a passkey.
- Any member can still turn interactive sessions off.
- The approve page shows the email notice instead of the Approve button;
  **That wasn't me** (deny) stays.

## Strings (drafts written from the facts; your delta 2 is the base)

| key | draft | context |
|---|---|---|
| `copyApproveChipEmail` | Needs a passkey sign-in. | approve page state chip (browser text) |
| `copyApproveEmailOnly` | Approving needs a passkey sign-in. You signed in with an email link, so you cannot approve this. Each person approves their own session. An owner who signs in with a passkey can turn passkey approval off for the app. | approve page notice under the chip (browser text) |
| `DOC-cli-1` | Approving needs a passkey sign-in. Each person approves their own session, so someone who signs in to the console with an email link cannot open a session, and cannot turn passkey approval off either. The approve page says so and offers only **That wasn't me**. There are two ways back: an owner who signs in with a passkey turns passkey approval off for the app, or the person starts signing in with a passkey. Any member can still turn interactive sessions off. | docs/site/cli.md, Interactive sessions |
| `DOC-notes-1` | - **Approving needs a passkey sign-in.** Each person approves their own session, so people who sign in to the console with an email link cannot open console sessions after this upgrade, or turn passkey approval off. The approve page tells them before they try. There are two ways back: an owner who signs in with a passkey turns passkey approval off for the app, or the person starts signing in with a passkey. | release notes bullet |

## Answer

A Markdown table `key | new | why` for all four, then `Flags`. Keep the
facts true. Do not edit any files.
