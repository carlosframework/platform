# Copy pass 7: media conversion, three hours of SDR video (spec §11 A9)

You are the copy-review gate itself for this set. Paul delegated copy review of platform UI, CLI, email and docs copy inside a plan to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server, and do not edit any file. You are writing a review report.

Same feature, house rules and rulings as `docs/superpowers/notes/LUNA-COPY-BRIEF-media-conversion.md` and pass 6 (`LUNA-COPY-BRIEF-media-conversion-6.md` and its result `LUNA-COPY-RESULT-media-conversion-6.md`; read all three). What changed is spec amendment A9 in `docs/superpowers/specs/2026-11-16-video-conversion-design.md` §11 (read it): on 2026-11-25 Paul raised the length limit for SDR video at or below 1080p from 2 hours to 3, so LiveKit Cloud recordings (up to 3 hours a file) convert in one job.

In `docs/superpowers/notes/media-conversion-copy-deck.md`, review ONLY the rows marked "(pending Luna pass 7)", and the one row marked "removed by A9". There are three:

1. `docs.media.limits.8`, a table line in "Limits" on `docs/site/media-conversion.md`. Only the figure changed, 2 hours to 3. Read it in its table, beside the HDR row (75 minutes) and the above-1080p row (30 minutes). Table rows keep their column count and the `\|` escapes as the deck writes them.
2. `docs.livekit.convert.2`, a paragraph in "Converting and playing the recording" on `docs/site/live-streams-bring-your-own-livekit.md`. Only "up to 2 hours" changed to "up to 3 hours".
3. `docs.livekit.unsupported.long`, an item removed from that page's "Not yet supported" list. Read the list as it now stands (one item left) and say whether the section still reads right, or whether the removal leaves anything on the page that still says or implies 2 hours.

Readers are app developers. The facts these rows must state, all from A9 and A7:

- A long video job converts up to 3 hours of SDR video at or below 1080p, 75 minutes of HDR video at or below 1080p, and 30 minutes of video above 1080p (HDR or not). Audio converts up to 8 hours. Each is a deployment setting an operator can change.
- A room composite from LiveKit is 720p SDR, so its limit is the 3-hour one. LiveKit Cloud limits a room-composite file to 3 hours.
- Unverified, and deliberately not promised on the page: whether a recording LiveKit stops exactly at its 3-hour limit reports a duration at or under 3 hours. The probe refuses a source even 1 ms over the maximum. Do not add a promise that every recording at the limit converts. If you think the page needs a sentence about this, propose it under Flags, not in the table.
- While a long video job runs it holds 2 media minutes per minute of its grant against the allowance (A7), so a 3-hour job holds 360 media minutes until it ends, and a done 3-hour SDR job is charged 180. The media page's allowance section already says how holding works; say under Flags if you think the LiveKit page needs the figure.

## Rules for this set, on top of pass 1's and pass 6's house rules

- Not copy, leave them: job codes (`needs_long_class`, `source_too_long`), the class names `short` and `long`, `"class": "long"`, preset names, setting names, and the figures above.
- Say "1080p" as the deck already does; don't introduce "Full HD", "4K" or pixel counts the rows don't need.
- No em dashes. Plain, direct sentences.
- Change a row only when the change helps the reader act or avoids a misreading: a sentence that misleads, can't be parsed, contradicts its sibling or a fact above, or doesn't say what to do when the reader can do something. Consistency with the approved rows around it matters more than polish on one line. Don't rewrite for taste.

## What to return

A table `key | new | why`, with only the rows you change, each with its full new text in the row's own form. Unchanged rows are approved as they are. Then `## Flags` with only what Paul must decide or a fact you could not verify against the spec or code, each with your recommendation, or "none".
