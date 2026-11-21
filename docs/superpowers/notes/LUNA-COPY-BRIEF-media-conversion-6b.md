# Copy pass 6b: media conversion, one allowance row after review

You are the copy-review gate itself for this one row. Paul delegated copy review of platform UI, CLI, email and docs copy inside a plan to you on 2026-10-25; your verdict IS the review. Do NOT run the copy-review skill or start any server. You are writing a review report.

Same feature, house rules and rulings as `docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion.md` and pass 6 (`LUNA-COPY-BRIEF-media-conversion-6.md` and its result `LUNA-COPY-RESULT-media-conversion-6.md`; read all three).

Review ONLY the row marked "(pending Luna pass 6b)" in `docs/superpowers/notes/media-conversion-copy-deck.md`: `docs.media.allowance.3`, the second paragraph of "The allowance" on `docs/site/media-conversion.md`. Readers are app developers and account owners.

Why it changed: the branch's billing review (Astra round 1, `docs/superpowers/reviews/CODEX-FINDINGS-media-spike-values.md`, the second P2) found that pass 6's text, "A failed job is charged for the engine time it used at the same weights; a video the engine never got to read counts as up to 1080p", overstates the charge. The facts, from spec §11 A7 "Charge" and `chargeWeight` in `internal/mediajobs/track.go`:

- A done job: its source's length at its weight (1 up to 1080p, 2 above, 0.1 audio).
- A failed job: the engine time it used, at 1 for video and 0.1 for audio. The only failed job charged at 2 is a long-class video whose result the console read and which says the video is above 1080p. A short-class job is never charged at 2: the short class refuses a video above 1080p before converting it. A failed job with no result for the console to read (the engine stopped it, it ran past its time, it crashed) is charged at 1.
- A job whose task record the engine lost: the full time it was allowed to run (its deadline plus a 30-second stop grace), at 1 for video and 0.1 for audio.
- A job that never starts: nothing.
- While a job runs, the most it could cost is held; a long video job is held at 2.

Change the row only where it misleads, can't be parsed, or contradicts a fact above. Keep it a plain paragraph. Don't add the 30-second figure unless it helps the reader act.

## What to return

A table `key | new | why` with the row if you change it (its full new text), or the single line "approved as written". Then `## Flags` with anything you could not verify, or "none".
