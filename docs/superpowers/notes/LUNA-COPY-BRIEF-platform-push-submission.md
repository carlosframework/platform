# Copy pass: platform push submission, rows pending review

You are the copy-review gate itself for this set. Paul delegated copy review
of this work to you on 2026-11-20 ("Luna can do copy review"), so your
verdicts are the review. Do NOT run the copy-review skill and do NOT start
any server. You are writing a review report into a scratch file.

CARLOS is a hosting platform. Apps on it will be able to send Apple push
notifications (the alerts, badges and Live Activity updates on an iPhone or
Mac) without holding Apple's signing key: each app instance hands a
notification to its own box, and a small service on the box, which alone
holds the key, sends it to Apple. A platform operator decides which apps may
use which Apple topic, and can pause an app's notifications. App owners can
see whether their app is paused and which boxes are set up.

The readers are app owners and their developers, and platform operators.
They read these strings in `carlos` CLI usage and output, CLI refusals, and
the docs page. They are technical but are not Apple push experts.

## What to review

`docs/superpowers/plans/platform-push-submission-copy.json`: every entry
(PPS-C1 to PPS-C11). The `note` says where each one appears. The design is
`docs/superpowers/specs/2026-11-20-platform-push-submission-design.md`
(decision 6 for the pause, §5 for "set up", which the code calls "armed");
read it to check facts. Nothing is built yet, so the strings are judged as
written. Change nothing on disk.

`carlos push status` prints PPS-C2 or PPS-C3, then one PPS-C4 or PPS-C5 line
per box (or PPS-C6). Example:

```
Push: paused by ops@example.com at 2026-11-20T10:00:00Z
box-a  ready
box-b  not set up: push notifications from instances here fail until an operator sets it up
```

## House rules (Paul's)

- Plain, direct voice. Say what happened, then what to do. No marketing
  tone, no exclamation marks, no "simply", no throat-clearing.
- No em or en dashes used as dashes. Use a full stop and a new sentence.
- Human text only. Leave error fragments, log keys, JSON keys and flag names
  alone.
- No tenant or customer names. Examples use neutral names (shop,
  example.com, box-a).
- Keep every placeholder (`%s`, `%d`, `%v`) in the same order. If you must
  reorder one, say so in "why".
- CLI refusals are lower case, like the rest of the CLI's errors, and end
  without a full stop.
- Never tell an app owner to run a command on a box. Point to a `carlos`
  command, the console, or "an operator".
- Undefined jargon is not fine. "Build", "release", "box", "deploy",
  "instance" and "push notification" are the product's words. "Armed",
  "pusher", "APNs" and "topic" are not, except that "topic" may appear once
  in the docs if it is explained.
- Status output leads with the state, in about a dozen words.

## What to return

Write `<the output path in your prompt>` with:

1. A table `key | new | why`, with only the rows you change. Rows you leave
   alone are approved as they are.
2. A `## Flags` section with only what needs a person: a fact in the copy
   that conflicts with the design, a placeholder you can't make work, or a
   string that needs splitting or a product decision. Keep it short. Write
   "none" if there are none.

## Round 2 (2026-11-20)

Round 1 is applied (your result:
`docs/superpowers/notes/LUNA-COPY-RESULT-platform-push-submission.md`); leave
the rest alone. A design review then found that the status output implied
more than the console knows: a box being "set up" does not mean this app is
allowed to send, and a pause reaches the boxes within seconds, not at once.
Review only the rows whose `note` says "Round 2": PPS-C1 (only the changed
phrase), PPS-C2, PPS-C4, PPS-C11 (only the changed phrase) and the new
PPS-C12. Example output now:

```
Push: not paused
box-a  set up
box-b  not set up: push notifications from instances on this box fail until a platform operator sets it up
Which Apple app identifiers this app may use is not shown here. A platform operator sets them.
```

Return the same format as round 1.

## Round 3 (2026-11-20)

Rounds 1 and 2 are applied. The design review found that a pause cannot be
promised "within seconds": a box whose read of the pause fails keeps
sending until it can read it, and an operator can stop push on one box
directly (by disarming it, a box-local step). Review only the pause
paragraph of PPS-C11 (its `note` says "Round 3"). Same format.
