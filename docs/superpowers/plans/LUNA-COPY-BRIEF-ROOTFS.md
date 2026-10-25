# Copy review brief: rootfs apps deck (delegated by Paul, 2026-10-24)

Paul asked for this deck to be reviewed by you instead of string by string
by him. You are the copy editor; your edits will be applied as approved copy.

Read `docs/superpowers/plans/2026-10-24-rootfs-apps-copy.md` (372 rows,
IDs RFS-<plan>-C<nn>). For what a string does, search the plan named in its
section for the ID. Existing approved copy in this repo shows the house voice:
`docs/superpowers/plans/2026-10-08-carlos-run-copy.md` and `docs/site/cli.md`.

House rules (Paul's, all binding):
- No em dashes, ever. Usually a full stop and a new sentence, and the new
  sentence stays lower case in CLI and error strings ("could not provision
  the store. re-run `carlos store create` to resume"). If the second half
  would be a bare command, give it a verb ("run `carlos store apply` to ask
  for it").
- CLI and error strings start lower case and have no trailing full stop,
  like Go errors and the rest of this CLI. Docs prose is normal sentence case.
- Plain words. No jargon a user would not know; say what to do next.
- Neutral names only (shop, example.com). Never a tenant's name.
- Keep every placeholder exactly (`<app>`, `%s`, `%q`, `%d`), Markdown
  links, backticked commands and flags, and line breaks in multi-line blocks.
- Do not change meaning or the facts a string states. If a string states a
  fact that contradicts its plan, flag it, don't rewrite it.
- Flag strings that are not human text (internal fragments, diagnostics,
  JSON keys); they should leave the deck rather than be edited.

Output, as Markdown:
1. A table of changes only: ID | current text | new text | why (a few words).
   Leave unchanged strings out.
2. A list of flagged strings: ID | problem (fact conflict, not human text,
   placeholder unclear).
3. One line: how many rows you changed, flagged, and left alone.
