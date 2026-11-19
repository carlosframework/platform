# Copy pass: media conversion (door errors, job errors, CLI output, billing usage row, uploads verb)

You are the copy-review gate itself for this set. Paul delegated copy review of platform UI, CLI and email copy inside a plan to you on 2026-10-25; your verdicts ARE the review. Do NOT run the copy-review skill or start any server. You are writing a review report into a scratch file.

CARLOS is a hosting platform for app builders. This feature lets an app convert a video or audio file in its own object store into files that play everywhere: an app uploads the original, asks the console to convert it, and polls for the result. People reading these strings are app developers (CLI and JSON errors from the API, which their code may show their own users), account members on the billing page, and the deployment's operator (`carlos system media status`).

The deck is `docs/superpowers/notes/media-conversion-copy-deck.md` at this brief's commit; the usage-row mockup is beside it. The spec is `docs/superpowers/specs/2026-11-16-video-conversion-design.md` if a fact needs checking. Read the whole deck, including any notes or flags it carries.

## House rules (Paul's)

- No em or en dashes used as dashes. Use a full stop and a new sentence.
- CLI and JSON errors: lower case, no trailing full stop. Browser text (billing page, banners, flash): sentence case, curly quotes.
- Plain, direct, calm. No exclamation marks, no marketing tone, no "Oops", no "simply", no "please" padding.
- Say what happened, then what to do. If the reader cannot fix it themselves, say who can.
- Developer-facing, so technical words (preset, key, ETag, SSE-KMS, CORS) are fine where the reader needs them. Undefined jargon is not.
- Keep every placeholder (`%s`, `%d`, `%q`) in the same order and count. If you must reorder, say so in "why".
- Neutral examples only (`shop`, `shop.example.com`, `uploads/a1b2.mov`); never a customer name.
- Match the existing PDF strings' shape where the deck says a string is a PDF sibling.

## Controller rulings already made (don't re-argue)

- "store uploads status: rules changed" stays unfixable by members; its copy points to the deployment's operator.
- `system media status` says "check", not "gate".
- The job ids, error codes and JSON keys are not copy; leave them.

## What to return

1. A table `key | new | why`, with only the rows you change. Rows you leave alone are approved as they are.
2. A `## Flags` section with only what Paul must decide: a fact you cannot verify, a placeholder you cannot make work, or a choice between two good readings (the deck flags one: the usage-row label "Media minutes" versus "Media"). Keep it short; give your recommendation for each flag.
