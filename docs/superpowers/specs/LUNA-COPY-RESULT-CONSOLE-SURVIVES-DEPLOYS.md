# Luna copy result: console sessions and runs survive deploys (#2090)

Approved by delegation (Luna). Model gpt-6-luna via codex, reasoning high, read-only, run 2026-12-22 against docs/superpowers/specs/LUNA-COPY-BRIEF-CONSOLE-SURVIVES-DEPLOYS.md. Applied verbatim except DOC-cli-2's added sentence "The deploy does not wait.", which is not applied: it contradicts the paragraph's next sentence (a release command waits for a running `carlos run`). That one sentence is flagged for Paul. Unedited below.

| key | new | why |
|---|---|---|
| `sessionSupersededMsg` | `%s: build %s is now live. this session keeps running build %s until it ends` | Clear and concise; keeps the placeholders in order. |
| `sessionSupersededLine` | `interactive session %s keeps running build %s. build %s is now live` | Clear and concise; keeps the placeholders in order. |
| `runSupersededLine` | `run %s keeps running build %s. build %s is now live` | Clear and concise; keeps the placeholders in order. |
| `DOC-cli-1` | With `-it`, the command runs in a terminal session instead: what you type goes to it and its screen comes back, so a REPL or a shell works. The app must allow it first, with `carlos apps set <app> --interactive on`, which only an owner can do. A session ends when the command exits, after 30 minutes without a keystroke, at 6 hours or at the app's shorter limit, or soon after your connection drops. A deploy or a restart of the app leaves an open session running the build it started on until it ends. The deploy does not wait, and carlos prints a line naming the build that is now live. A deploy that stops the instance before it starts the new build, a move of the instance and a restart of its box end the session. `Ctrl-C` and `Ctrl-D` go to the command. One session at a time per instance, beside any run. Who opened it, where, when it ended and how are in the audit log. What you type and what it prints are not kept. | Clarifies that the deploy does not wait while preserving the existing explanation of which build the session keeps. |
| `DOC-cli-2` | A deploy or a restart of the app leaves a running command on the build it started on, and `carlos logs` says so. The deploy does not wait. When the app's new build declares a release command, that release waits for a running command to end. | Clarifies that the deploy does not wait and retains the release command behavior. |

## Flags

None.

## Paul's copy review, 2026-12-22

Paul approved, unedited, in copy review ghud36ecft62cgz2cv6e7x2qw4
(generation 2): both docs passages as now in docs/site/cli.md (the sessions
paragraph, including its last sentence written after the Luna pass, and the
run paragraph without "The deploy does not wait."), the terminal lines
`sessionSupersededMsg` and `sessionRestartedMsg` (interactive_cli.go), and
the `carlos logs` lines of `sessionSupersededLine`
(internal/host/interactive.go) and `runSupersededLine`
(internal/host/runevents.go), both the new-build and the restart forms.
