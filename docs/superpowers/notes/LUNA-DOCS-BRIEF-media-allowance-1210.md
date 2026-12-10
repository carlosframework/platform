# Docs pass: media conversion page, the media allowance and the carlos media CLI (2026-12-10)

You are the copy-review gate itself for this set. Paul delegated copy review of platform docs copy to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report.

Readers are app developers on Carloku or on their own CARLOS deployment. Plain, direct, no em or en dashes, no filler, no marketing tone. Prose uses curly quotes and apostrophes where it already does; code, paths, commands and flags stay as they are. Neutral examples only (`shop`, `shop.example.com`); never a customer or tenant name.

## What changed and why

Media conversion is live on Carloku, and Carloku installs a new catalog and price book, `2026-12-10-v1`, today:

- `media_minutes_month`: Free 10, Personal 150, Teams (catalog key `community`) 300, Business 3,000;
- a media pack adds 1,000 media minutes a month, on every paid plan (Personal, Teams, Business).

## Review ONLY these passages (diff against origin/main with `git diff origin/main -- docs/site`)

1. `docs/site/media-conversion.md`: the new `## Before you start` section.
2. `docs/site/media-conversion.md`: the new `## From a terminal` section.
3. `docs/site/media-conversion.md`: the new paragraph under `### The allowance` that starts “On Carloku”.
4. `docs/site/plans.md`: the changed “As a starting point” sentence in the `media_minutes_month` paragraph.
5. `docs/site/cli.md`: the changed paragraph under `#### carlos media convert`.

Then, separately, read the rest of `docs/site/media-conversion.md`, the `media_minutes_month` paragraph of `docs/site/plans.md` and `docs/site/live-streams-bring-your-own-livekit.md` for FACTS ONLY, against the code on this commit: `internal/media/` (limits.go, media.go), `internal/mediajobs/`, `internal/console/media*.go`, `internal/console/plancaps_copy.go`, `media_cli.go`, `media_api.go`. Report a fact that is wrong. Write-only store credentials (`carlos store credential`) are merged but switched OFF on every deployment; the pages must describe them as coming, never as usable today. Don't rewrite unchanged passages for taste.

Check in particular:

- that the CLI examples and flags in passages 2 and 5 match `media_cli.go` (`--preset`, `--class`, `--wait`, and what happens with no class);
- that the requirement list in passage 1 matches the console: what refuses with `not_configured`, whether conversion itself needs `carlos store uploads enable` (it should be listed only for browser uploads), and that `carlos media` from a terminal really uses the person's own sign-in.

## What to return

A table `key | new | why`, with only the passages you change. In `new`, write the file, then the exact current text you replace and its replacement: `file: “<exact current text>” → “<new text>”`, so it can be applied verbatim (keep the current text exact, including its curly quotes and backticks; a sentence or paragraph is enough). Unchanged passages are approved as they are. Then `## Facts` with any wrong fact elsewhere in the three pages (file, current text, what the code says, with the code path and line). Then `## Flags` with anything you could not verify or Paul must decide, each with your recommendation, or "none".
