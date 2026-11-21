# Copy pass 6: media conversion, the spike's values (spec §11 A7)

You are the copy-review gate itself for this set. Paul delegated copy review of platform UI, CLI, email and docs copy inside a plan to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report.

Same feature, house rules and rulings as `docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion.md` (read it). What changed is spec amendment A7 in `docs/superpowers/specs/2026-11-16-video-conversion-design.md` §11 (read it): the dev spike's measured values and Paul's ruling that a minute of video above 1080p counts twice against the allowance. The code is in the tree and you may read it (`internal/console/media_copy.go`, `internal/media/`, `internal/mediajobs/`, `internal/mediahandler/probe.go`).

In `docs/superpowers/notes/media-conversion-copy-deck.md`, review ONLY the rows marked "(pending Luna pass 6)". There are eight:

1. **Two job error messages** (section "Job errors"): `media.job.source_too_long_hdr` and `media.job.needs_long_class_hi`. Readers are app developers reading a failed job's `error.message` from the API; their code may show it to their own users. `source_too_long_hdr` is the `source_too_long` message for an HDR video up to 1080p over its own maximum, 75 minutes by default; its `%s` is that maximum as `mediaDuration` writes it (`75 minutes`, `1 hour`). `needs_long_class_hi` is the `needs_long_class` message when the short class refuses a video above 1080p, whatever its length; it has no placeholder. Each sits beside its approved sibling (`media.job.source_too_long`, `media.job.needs_long_class`) and should read as one family with it. The fix for both `needs_long_class` messages is the same: send the same request again with `"class": "long"`.
2. **Six docs rows** (section "Luna docs pass (Task 11)"): `docs.media.limits.4`, `docs.media.limits.6`, `docs.media.limits.8a` (a new table line), `docs.media.allowance.2`, `docs.media.allowance.3` on the media page (`docs/site/media-conversion.md`, "Limits" and "The allowance"), and `docs.plans.media.allowance` on the plans page (`docs/site/plans.md`). Readers are app developers and account owners. Read each in its table or paragraph on the page. Table rows keep their column count and the `\|` escapes as the deck writes them.

The facts these rows must state, all from A7:

- A video above 1080p (longer side over 1920 or shorter side over 1080) converts only in the long class. The short class refuses it with `needs_long_class` however short it is.
- The short video class converts up to 10 minutes, at or below 1080p.
- Maximum length: 2 hours for video up to 1080p, 75 minutes for HDR video up to 1080p, 30 minutes above 1080p (HDR or not); 8 hours for audio. These are now the spike's measured values, no longer provisional, but each is a deployment setting an operator can change.
- Allowance weights: a minute of video up to 1080p counts 1, above 1080p 2, audio 0.1.
- A done job is charged its source's length at its weight. A failed job is charged the engine time it used, at 2 a minute if the probe found the video above 1080p, otherwise at 1 (0.1 for audio); or the full reserved time if the engine loses the task record. A job that never starts is uncharged.
- While a job runs, the most it could cost is held against the allowance. A long video job is held at 2 a minute, because nothing is known of the picture until the engine reads the file.

## Rules for this set, on top of pass 1's house rules

- Job error messages: lower case, no trailing full stop, as their siblings are. Keep `%s` in `source_too_long_hdr`, and add no placeholder to `needs_long_class_hi`.
- Not copy, leave them: job codes (`source_too_long`, `needs_long_class`), the class names `short` and `long`, `"class": "long"`, preset names, setting names (`video_max_hdr`, `media_minutes_month`, `account_minutes`, `CARLOS_MEDIA_LIMITS`), and the figures above.
- Say "1080p" as the deck already does; don't introduce "Full HD", "4K" or pixel counts the rows don't need.
- Change a row only when the change helps the reader act or avoids a misreading: a sentence that misleads, can't be parsed, contradicts its sibling or a fact above, or doesn't say what to do when the reader can do something. Consistency with the approved rows around it matters more than polish on one line. Don't rewrite for taste.

## What to return

A table `key | new | why`, with only the rows you change, each with its full new text in the row's own form. Unchanged rows are approved as they are. Then `## Flags` with only what Paul must decide or a fact you could not verify against the spec or code, each with your recommendation, or "none".
