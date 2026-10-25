# Edge protection Plan 2: copy record

Every user-facing string that edge protection Plan 2 writes
(`2026-10-25-edge-protection-2-hard-probe-watch.md`): the block page, the
`carlos explain` lines and the CLI docs. The gate is
`approved_edge_protect_copy_test.go` at the repo root. It reuses the moves
gate's parser, so the format is the moves record's: one table per heading,
with columns id, file, text and status.

The rules:

- A row is `pending` until Paul approves it in the copy review (the
  `copy-review` skill). His edits are applied to the text here verbatim,
  and the row becomes `approved`.
- Pending CLI and edge text may be wired into code while the branch is
  being built (`edgeProtectCopyWired`). The branch does not merge until
  every row is approved and built. Docs rows are never wired: they are
  written only once approved.
- In a Go file the text is one string literal, or one `fmt.Sprintf` or
  `fmt.Fprintf` format. It equals the row, with a format verb where the
  row has a `<placeholder>`. No trailing newline goes inside the literal.
- A table cell holds one line, so a row writes a line break as `\n`.
- No em dashes. Use a full stop and a new sentence instead, continuing in
  lower case. CLI lines are lower case. The block page and the docs use
  sentence case.

Placeholders:

- `<code>`: a 40-character reference code.
- `<time>`: `2006-01-02 15:04 UTC`.
- `<tier>`: `hard` or `probe`.
- `<rule>`: a rule id such as `hard.secrets.env`.
- `<hash>`: 8 hex digits.
- `<method>`, `<path>`, `<host>` and `<status>`: as the record stores them.

## The block page

| id | file | text | status |
|---|---|---|---|
| EP-1 | internal/edge/guard.go | Not found.\n\nIf you expected a page here, send this reference to the site's owner: <code> | approved |

## `carlos explain`

| id | file | text | status |
|---|---|---|---|
| EP-2 | explain_cmd.go | usage: carlos explain <code> --app <a> [flags]\n\nWhat a reference code from a page the edge answered says: which protection rule fired, when, and the request it answered, while a record of it is kept. --json prints the console's answer as it is. | approved |
| EP-4 | explain_cmd.go | checked   yes. this deployment sealed the code | approved |
| EP-5 | explain_cmd.go | checked   no. the console has no key to check the seal with, so treat the rest as unchecked | approved |
| EP-6 | explain_cmd.go | checked   no. the code is not sealed, so anyone could have written it. treat the rest as unchecked | approved |
| EP-7 | explain_cmd.go | rule      not in this console's catalogue (hash <hash>) | approved |
| EP-8 | explain_cmd.go | reference <code>\nwhen      <time>\ntier      <tier> | approved |
| EP-9 | explain_cmd.go | request   <method> <path> on <host>, answered <status> | approved |
| EP-10 | explain_cmd.go | request   not kept. it was sampled away, or is older than 7 days | approved |
| EP-11 | explain_cmd.go | request   the records could not be read just now. try again in a minute | approved |
| EP-12 | explain_cmd.go | no reference code like that for this app. check the code, and that it came from one of this app's pages | approved |
| EP-13 | explain_cmd.go | rule      <rule> | approved |
| EP-14 | main.go (a fragment of the usage text) | explain         what a reference code from a page the edge answered says | approved |

## Docs

| id | file | text | status |
|---|---|---|---|
| EP-3 | docs/site/cli.md | `carlos explain <code> --app <a>` reads a reference code from a page the platform's edge protection answered. It says which rule fired and when, and shows the request while a record of it is kept, for 7 days. | approved |
