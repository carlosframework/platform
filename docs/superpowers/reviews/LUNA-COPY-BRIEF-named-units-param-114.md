You are the copy-review gate itself for this set. Paul delegated copy review of platform CLI, operator and docs copy to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report into a file.

Read docs/superpowers/reviews/named-units-param-114-copy-deck.md (the deck) and, for facts, docs/superpowers/specs/2026-11-19-named-units-from-parameters-design.md. Do not edit any other file.

House rules (Paul's):
- Plain, direct voice. No jargon a platform operator would not know; no throat-clearing.
- No em dashes or en dashes anywhere. Use commas, colons, full stops or parentheses.
- CLI output and errors are plain ASCII (straight quotes). Errors and refusals after a "prefix: " start lower-case, as the rest of this CLI does; full-sentence notices start with a capital.
- Docs prose (NU-D rows) may use curly quotes for quoted words, but code spans keep straight characters.
- Keep every <placeholder>, flag, path, JSON literal and command exactly.
- Neutral examples only (shop, example.com); never a customer name.
- Say what happened and what to do next, where the reader must act.
- Do not change facts. If a string contradicts the spec, flag it rather than inventing.

Write your result to docs/superpowers/reviews/LUNA-COPY-RESULT-named-units-param-114.md as:
1. A table | id | new text | why |, one row per deck id, in deck order. Write "unchanged" in new text when you keep it.
2. A "Flags for Paul" list: only fact conflicts, unclear placeholders or choices you genuinely could not make. Empty if none.
