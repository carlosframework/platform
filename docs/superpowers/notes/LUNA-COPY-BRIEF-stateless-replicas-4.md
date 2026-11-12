# Copy pass: stateless replicas (#511), rows pending review

You are the copy-review gate itself for this set. Paul delegated copy review
of platform CLI, UI and docs copy to you on 2026-10-25, so your verdicts are
the review. Do NOT run the copy-review skill and do NOT start any server. You
are writing a review report into a scratch file.

CARLOS is a hosting platform. Stateless replicas let an app that keeps no
data on the box (its database and Redis live elsewhere) run as several
copies, one per box of a customer's own fleet. A deploy runs the app's
release command once, then switches the copies box by box. If a box dies,
the other copies keep serving.

The readers are app owners and their developers. They read these strings in
`carlos` CLI output, in the console's app page, in refusals from a command
they just ran, and in the docs page. They are technical but not platform
operators.

## What to review

1. `docs/superpowers/plans/2026-11-01-stateless-replicas-copy.md`: every
   row whose status is pending or provisional (SR-1 to SR-4). Rows already
   approved stay as they are unless they contradict a fact.
2. `docs/site/stateless-replicas.md`: the whole page.

You may read the code a row names to check a fact (the branch is
`stateless-replicas-4`). Change nothing on disk.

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
- Undefined jargon is not fine. "Copy", "box", "fleet", "release command"
  and "deploy" are the product's words; "permit", "ACK", "term",
  "coordinator", "lifetime" and "incarnation" are internal and must not
  reach the user.

## What to return

Write `/home/paulca/.cache/tmp/claude-1001/sr4-copy/luna-review.md` with:

1. A table `key | new | why`, with only the rows you change. Rows you leave
   alone are approved as they are. For the docs page, use the key
   `docs:<heading or first words of the paragraph>`.
2. A `## Flags` section with only what needs a person: a fact in the copy
   that conflicts with the code, a placeholder you can't make work, or a
   string that needs splitting or a product decision. Keep it short. Write
   "none" if there are none.
