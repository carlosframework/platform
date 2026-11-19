# Docs and copy pass 5: media conversion page

You are the copy-review gate itself for this set. Paul delegated copy review of platform UI, CLI, email and docs copy inside a plan to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report.

Read `docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion.md` for the feature and Paul's house rules, and `docs/superpowers/specs/2026-11-16-video-conversion-design.md` (§5, §7, §11 A1-A4) to check facts. Then review:

1. Every row under "Pending Luna docs pass" in `docs/superpowers/notes/media-conversion-copy-deck.md` (the docs.media.* rows and the plans.md sentence). Readers are app builders and operators. Plain, direct, no em dashes, no filler, no marketing tone, neutral examples (`shop`, `shop.example.com`). Flag any statement the spec contradicts or that promises more than the spec (for example exact figures marked provisional).
2. Two already-approved rows that turned out factually wrong: `media.job.engine_unavailable` and `media.job.engine_lost` say "upload the file again to try once more", but the job id is derived from the key, the object's ETag, the preset and the class, so the same bytes uploaded to the same key map to the same failed job. Propose corrected text that tells the developer what actually works (uploading under a new key), keeping the voice of the other `media.job.*` rows (lower case, no trailing full stop).

Return a table `key | new | why` with only rows you change (unchanged rows are approved), then `## Flags` with facts you could not verify or Paul must decide, or "none".
