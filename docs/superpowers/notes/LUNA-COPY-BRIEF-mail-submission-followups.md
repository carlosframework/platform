# Copy pass: mail submission follow-ups, rows pending review

You are the copy-review gate itself for this set. Paul delegated copy review
of platform CLI, UI and docs copy to you on 2026-10-25, so your verdicts are
the review. Do NOT run the copy-review skill and do NOT start any server. You
are writing a review report into a scratch file.

CARLOS is a hosting platform. An app can send email through the platform in
two ways: with an SMTP credential the platform delivers into its
environment, or, once the app owner switches "email submission" on, by
posting each message to a socket on its own box, so the app holds no
credential. A build has to declare that it can do the second: it is
shipped with `--mail submit`. Until this change only `carlos ship` took the
flag, but app owners are told to use `carlos deploy` (ship, promote and
wait until the URL serves the build) and `carlos canary` (the same onto a
throwaway host for a branch). This change gives both of them `--mail
submit`, with the same meaning and the same refusals as ship. While email
submission is on, the console refuses to promote a build that does not
declare it.

The readers are app owners and their developers. They read these strings in
`carlos` CLI usage lines and in the docs page. They are technical but not
platform operators.

## What to review

`docs/superpowers/plans/mail-submission-followups-copy.json`: every entry
(MSF-C1 to MSF-C5). The `note` says where each one appears. MSF-C1 and
MSF-C2 are usage lines: only the `[--mail submit]` part is new, and the
rest of each line must stay as it is. MSF-C3 to MSF-C5 are in
`docs/site/cli.md` (sections "carlos deploy", "carlos canary" and
"carlos email"); read the paragraphs around them for tone and facts.

The record's `reused` field lists strings that are already approved and are
not changing, but now appear in more places. Do not rewrite them. Flag one
only if it reads wrongly in its new place.

You may read the code to check a fact (the branch is
`feat/mail-submission-followups`, checked out in this directory; see
`deploy.go`, `canary.go`, `ship_mail.go`). Change nothing on disk.

## House rules (Paul's)

- Plain, direct voice. Say what happened, then what to do. No marketing
  tone, no exclamation marks, no "simply", no throat-clearing.
- No em or en dashes used as dashes. Use a full stop and a new sentence.
- Human text only. Leave error fragments, log keys, JSON keys and flag names
  alone.
- No tenant or customer names. Examples use neutral names (shop,
  example.com, box-a).
- Keep every placeholder (`%s`, `%d`, `%v`, `{{...}}`) in the same order. If
  you must reorder one, say so in "why".
- CLI refusals are lower case, like the rest of the CLI's errors, and end
  without a full stop where the existing rows do.
- Never tell the user to run a command on a box. Point to a `carlos` command
  or the console.
- Undefined jargon is not fine. "Build", "release", "box", "deploy",
  "promote", "channel" and "email submission" are the product's words.

## What to return

Write `/Users/paulcampbell/.cache/tmp/claude-mailfollowups/luna-review.md` with:

1. A table `key | new | why`, with only the rows you change. Rows you leave
   alone are approved as they are.
2. A `## Flags` section with only what needs a person: a fact in the copy
   that conflicts with the code, a placeholder you can't make work, or a
   string that needs splitting or a product decision. Keep it short. Write
   "none" if there are none.

## Round 2 (2026-11-17)

Round 1 approved MSF-C1 to MSF-C5 (your result is
`docs/superpowers/notes/LUNA-COPY-RESULT-mail-submission-followups.md`);
leave those alone. A code review then found that the canary usage text and
the docs both said "Promotion into a canary is never refused", which is no
longer true: once email submission is on, the console refuses to promote a
build without `--mail submit` onto any channel, canaries included. Review
only the two new rows, MSF-C6 (the usage text in `canary.go`, `canaryUsage`)
and MSF-C7 (`docs/site/cli.md`, section "carlos canary"). Each `note` gives
the old text. Read the whole paragraph each sits in: your rewrite may cover
the paragraph's remaining sentences if they need it for flow, and then the
`new` cell holds the full paragraph. The usage text wraps at about 78
columns.

Write `/Users/paulcampbell/.cache/tmp/claude-mailfollowups/luna-review-r2.md`
in the same format as round 1.
