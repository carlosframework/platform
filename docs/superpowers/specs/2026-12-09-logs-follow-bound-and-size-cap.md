# Logs API: follow bound and answer size cap

Discussion #1830, slice A (Paul's ruling, 2026-12-09: "#1830 A1"). Amends
the logs API of `2026-08-10-carlos-logs-design.md` §6 (private repo),
additively. Review history:
`docs/superpowers/reviews/REVIEW-logs-follow-size-cap-R{1,2}-*.md`.

## What changes

- **A follow reads back to its cursor.** With a cursor and no `since`,
  the read starts a second before the cursor, and never more than an
  hour ago (`followMaxBehind`). It also reads each box's last chunk of
  the hour before that start: a batch held across failed flushes ships
  under its first line's hour, and only a box's last chunk of an hour can
  carry lines past the turn. A cursor older than an hour reads from
  exactly an hour ago and answers `gap`.
- **An idle follow moves its cursor** to 15 minutes before now (never
  past the `until` it read to), so a filter that matches nothing does not
  read further back on every poll.
- **Answers fit what a CLI reads.** Records are trimmed to 900 KiB of
  JSON unless `max_bytes` asks for more (clamped to 64 KiB..16 MiB). A
  tail drops its oldest lines, a follow its newest. Every CLI so far
  reads 1 MiB.
- Wire, additive: `max_bytes` in, `gap` out.

## Stated limits

1. **A follow can miss lines from a batch held across more than one hour
   turn** (a box that could not ship for over an hour, then shipped late).
   Only the hour before the follow's start is checked for spill. Boxes
   from the release that cuts chunks at every hour turn (#1830 B, branch
   `feat/logship-hour-cut`) write no such chunks; older chunks age out
   with retention.
2. **A record that cannot fit in `max_bytes` on its own is skipped**: the
   answer holds no records, its cursor moves past that record, and `gap`
   is set. `max_bytes` has a 64 KiB floor and a box's lines are capped at
   about 8 KiB at the tee (`execLogLineMax`), so only a forged chunk can
   produce such a record.
3. A follow that found nothing moves its cursor to 15 minutes before now,
   so a matching line shipped more than 15 minutes late, or stamped by a
   box clock that far behind the console's, can be missed.
