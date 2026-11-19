# Copy pass 4: media conversion, Task 10 rows

You are the copy-review gate itself for this set. Paul delegated copy review of platform UI, CLI and email copy inside a plan to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report.

Same feature, house rules and rulings as `docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion.md` (read it). In `docs/superpowers/notes/media-conversion-copy-deck.md`, review ONLY the table headed "Pending Luna pass 4": the usage lines and flag help of `carlos media convert`, `carlos media status` and `carlos system media status`, and the `system media status` image line when the image's build date is unknown. Match the voice and layout of existing `carlos` usage and flag help (grep the repo's root package for siblings) and of the deck's approved `cli.system_media.*` lines; keep placeholders and column alignment.

Return a table `key | new | why` with only rows you change (unchanged rows are approved), then `## Flags` or "none".
