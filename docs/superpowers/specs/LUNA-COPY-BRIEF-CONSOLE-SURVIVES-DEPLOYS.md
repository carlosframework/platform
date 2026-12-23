# Copy pass brief: console sessions and runs survive deploys (#2090)

You are reviewing user-facing strings for a hosting platform's CLI and docs.
Paul, the owner, delegated this review to you, as for earlier copy passes
(LUNA-COPY-RESULT-INTERACTIVE-PASSKEY.md). Apply his house rules and return
improved strings.

The feature: a member can open a live terminal on a running instance
(`carlos console`, `carlos run -it`), or run a one-off command on it
(`carlos run`). Until now, a deploy or a restart of the app ended both. From
this change, a deploy or restart leaves an open session or run running the
build it started on, until it ends by itself or reaches its own limits
(30 minutes without a keystroke, 6 hours, or the app's shorter limit for a
session; the run's own timeout for a run). The deploy does not wait for it.
The person in the session is told once, by a line printed in their
terminal, which build is now live and which build the session keeps.
`carlos logs` gets one line for each session or run that keeps its build.

Three things still end a session or run: a deploy that has to stop the
instance before it starts the new build (most deploys do not), a move of the
instance, and a restart of the box it runs on. And when the new build
declares a release command (a migration step), that release still waits for
a running non-interactive `carlos run` to end; sessions do not hold it.

## House rules

- Plain words, short sentences, no jargon, no marketing tone, no
  exclamation marks.
- No em dashes or en dashes used as dashes. End the sentence with a full
  stop and start a separate sentence that continues in lower case, the way
  Go error strings and this CLI write. Semicolons are fine.
- Casing: CLI strings and log lines are lower case at the start and after
  every full stop, with no full stop at the very end. Docs paragraphs are
  ordinary sentence case with full stops.
- Keep every placeholder (`%s`) and their order. Go cannot reorder them. If
  a placeholder must move, say so in Flags instead.
- Leave command names (`carlos logs`, `carlos run`, `carlos apps set`) and
  flags exactly as they are.
- Do not name the product. Never a real customer.

## Section 1: the CLI line

`sessionSupersededMsg`, printed once inside a running session, on its own
line. Placeholders: the instance's host, the build now live, the build the
session keeps. Builds are version names such as `v2025-12-22-1`.

    %s: build %s is now live. this session keeps running build %s until it ends

## Section 2: `carlos logs` lines

Existing lines for context (do not change them): `interactive session %s
opened by %s`, `interactive session %s ended with exit %d after %s`, `run %s
started by %s`.

- `sessionSupersededLine`: placeholders session id, build kept, build live.

      interactive session %s keeps running build %s. build %s is now live

- `runSupersededLine`: placeholders run id, build kept, build live.

      run %s keeps running build %s. build %s is now live

## Section 3: docs (docs/site/cli.md, section `carlos run`)

DOC-cli-1 is an approved paragraph; only its fifth sentence is new (it was
"A deploy, a restart or a move of the instance ends it too."). Change only
the new sentences unless something else is now untrue.

DOC-cli-1:

> With `-it`, the command runs in a terminal session instead: what you type
> goes to it and its screen comes back, so a REPL or a shell works. The app
> must allow it first, with `carlos apps set <app> --interactive on`, which
> only an owner can do. A session ends when the command exits, after 30
> minutes without a keystroke, at 6 hours or at the app's shorter limit, or
> soon after your connection drops. A deploy or a restart of the app leaves
> an open session running the build it started on until it ends, and carlos
> prints a line naming the build that is now live. A deploy that stops the
> instance before it starts the new build, a move of the instance and a
> restart of its box end the session. `Ctrl-C` and `Ctrl-D` go to the
> command. One session at a time per instance, beside any run. Who opened
> it, where, when it ended and how are in the audit log. What you type and
> what it prints are not kept.

DOC-cli-2: three sentences appended to the paragraph on plain `carlos run`
(the paragraph before them ends "Output is kept until carlos has read all of
it, and for 24 hours at most."):

> A deploy or a restart of the app leaves a running command on the build it
> started on, and `carlos logs` says so. When the app's new build declares a
> release command, that release waits for a running command to end.

## Answer

Return a Markdown table with columns `key`, `new`, `why` for
`sessionSupersededMsg`, `sessionSupersededLine`, `runSupersededLine`,
`DOC-cli-1` and `DOC-cli-2`, with `new` equal to the current text where no
change is needed. Then a section `Flags` for anything Paul must decide: a
fact conflict, a placeholder you could not keep in order, or a meaning you
could not tell. Do not edit any files.
