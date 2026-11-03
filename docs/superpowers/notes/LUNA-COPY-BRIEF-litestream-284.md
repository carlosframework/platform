# Copy pass: litestream memory cap and restart alert (#284 slice A)

You are reviewing copy for CARLOS, a hosting platform. This change stops the
backup replicator on a box from being killed for lack of memory, and alerts
operators when any platform service on a box restarts in a loop. In the
incident behind it, the replicator restarted over 900 times in two hours
and nothing said so.

Readers are platform operators: technical people running the fleet, reading
an alert on a phone or a line in a terminal.

The deck is `docs/superpowers/notes/copy-litestream-284.md`, at this brief's
commit. Read all of it, including "What the feature does": the copy must
match those facts. You may read the code it names to check a fact. Change
nothing on disk.

## House rules (Paul's)

- Plain, direct voice. Say what happened, then what to do. No marketing
  tone, no exclamation marks, no "simply", no throat-clearing.
- No em or en dashes used as dashes. Use a full stop and a new sentence,
  starting in lower case where the original sentence continued.
- Human text only. Leave error fragments, diagnostics, log lines and JSON
  keys alone. The deck already leaves them out; don't add them back.
- No tenant or customer names. Examples use neutral names (box-a, shop,
  example.com).
- Keep every placeholder (`%s`, `%d`, `%v`) in the same order. If you must
  reorder, say so in "why".
- Box-side text (group A, B) may go to Slack or email, so never name a
  channel ("you will get another email").
- Group A is lower case by convention, like every box alert. Its subject
  stays ASCII and under 100 characters.
- Operator-facing, so technical words (systemd, drop-in, journal, unit) are
  fine. Undefined jargon is not.

## What to return

1. A table `key | new | why`, with only the rows you change. Rows you leave
   alone are approved as they are.
2. A `## Flags` section with only what needs a person: a fact in the copy
   that conflicts with "What the feature does" or the code, a placeholder
   you can't make work, or a string that needs splitting. Keep it short.
   Write "none" if there are none.
