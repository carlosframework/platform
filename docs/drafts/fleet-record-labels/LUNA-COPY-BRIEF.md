# Copy pass: fleet record labels (#1008 option B), 66-string deck

You are the copy-review gate itself for this set. Paul delegated copy review
of platform CLI, UI and docs copy inside a plan to you on 2026-10-25, and the
release manager (8a3d302) applied that delegation to this deck on 2026-11-14,
so your verdicts are the review. Do NOT run the copy-review skill and do NOT
start any server. You are writing a review report into a scratch file.

CARLOS is a hosting platform. A fleet is a customer's own set of boxes
(machines) that run their apps' instances. Each instance should be "tied" to
one box of the fleet, the box that runs it. Some older instances on a fleet
are not tied to any box, so every box carries them, and features such as
running several copies refuse them. `carlos instances label` lets the
account owner tie such an instance to the box serving it now. The console
only has evidence of which box serves it (what the boxes reported), not
proof, so the command shows that evidence in a dry run first and only ties
it to the box the evidence agrees on.

The readers are account owners and their developers, plus operators who
read box logs (C43-C45). They read these strings in `carlos` CLI output, in
refusals from a command they just ran, in box logs, and on the CLI docs
page. They are technical but not platform engineers.

## What to review

`docs/drafts/fleet-record-labels/strings.json`: every entry. Each has an
`id` (the copy key), the `text`, a `context` saying where a person sees it,
and `notes` explaining each placeholder. `docs/drafts/fleet-record-labels/README.md`
shows the real CLI output these strings make up (the UX pass). You may read
the code (`instances_cli.go`, `internal/console/instancelabel.go`,
`internal/console/fleetcreate.go`, `internal/console/appcopies.go`,
`internal/activator`) and the spec
(`docs/superpowers/specs/2026-11-14-fleet-record-labels-design.md`) to check a
fact. Change nothing on disk.

## House rules (Paul's)

- Plain, direct voice. Say what happened, then what to do. No marketing
  tone, no exclamation marks, no "simply", no throat-clearing.
- No em or en dashes used as dashes. Use a full stop and a new sentence.
  Example: "could not provision the store — re-run carlos store create" becomes
  "could not provision the store. re-run carlos store create to resume".
- CLI strings are lower case and end without a full stop. Continuations
  after a full stop stay lower case. Docs prose is normal sentence case and
  uses curly quotes (“ ” ‘ ’) where it quotes.
- About a dozen words per CLI line. Split a long line into two sentences
  rather than chaining clauses.
- Human text only. Leave flag names, command names, JSON keys and log keys
  alone.
- No tenant or customer names. Examples use neutral names (shop,
  shop.example.com, box-1, fleet pi).
- Keep every placeholder (`%s`, `%d`, `%v`) in the same order. If you must
  reorder one, say so in "why".
- Never tell the user to run a command on a box. Point to a `carlos`
  command.
- Undefined jargon is not fine. "Instance", "box", "fleet", "tie", "drain",
  "copies", "release" and "console" are the product's words; "label",
  "binding", "hub stamp", "coordinator", "lease", "checkpoint" and "floor"
  are internal. Where an internal word must stay (the box log lines C43-C45
  are for operators and may say "lease" and "checkpoint"; the command is
  named `label`), keep it and say so; otherwise replace it.
- Facts must match the code: the command only ties to the box the evidence
  agrees on; without `--box` it is a dry run; a 200 that did not apply is
  not "tied"; an unknown outcome tells the user how to check.

## Example renderings (current drafts, for tone)

    shop.example.com is not tied to a box of fleet pi
      last binding reported: box-1 (3m05s ago)
      the hub sends its requests to box-1
      these agree: box-1 looks like the box serving it
    only an account owner can tie an instance to a box
    no box of fleet pi can take a new instance right now. try again in a minute

## What to return

Write `/home/paulca/.cache/fleet-record-labels-copy/luna-review.md` with:

1. A table `key | new | why`, with only the rows you change, keyed by the
   strings.json `id`. Rows you leave alone are approved as they are.
2. A `## Flags` section with only what needs a person: a fact in the copy
   that conflicts with the code, a placeholder you can't make work, or a
   string that needs a product decision. Keep it short. Write "none" if
   there are none.
