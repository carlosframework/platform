# Copy pass 2: media conversion, five added rows

You are the copy-review gate itself for this set. Paul delegated copy review of platform UI, CLI and email copy inside a plan to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report.

Same feature, house rules and controller rulings as `docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion.md` (read it). The deck is `docs/superpowers/notes/media-conversion-copy-deck.md`. Review ONLY the five rows marked "(pending Luna pass)":

- `email.media_over`, `email.media_refused`: lines in the owners' monthly usage email, one list item each (they start with "- "). Siblings of the approved banner lines `banner.media_over` / `banner.media_refused` in the same deck.
- `jobs.label.media_pass`: the label of the background worker on the operators' jobs page, beside existing labels such as "Virus scan" and "Scan queue".
- `system_media.forbidden`: the 403 body when someone who is not a deployment operator runs `carlos system media status`. Sibling of the existing "pdf status needs a deployment operator (CARLOS_SYSTEM_OPERATORS or CARLOS_STORE_OPERATORS)".
- `cli.system_media.check_error`: a line of `carlos system media status` when the console could not read the engine's task definition for one preset and class (a network or permission error, not a failed safety check). Siblings: the approved `cli.system_media.check_ok` and `check_refused` rows; keep the column layout.

Return a table `key | new | why` with only rows you change (unchanged rows are approved), then a short `## Flags` section, or "none".
