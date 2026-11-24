# Copy review brief: hub console socket (delegated by Paul's standing rule)

Paul delegated copy review for plan copy to you. You are the copy editor, and
your edits are applied as approved copy.

## What the change is

A tunnel hub hands fleet boxes' console calls to the console on the same
box. Until now it found the console by a setting an operator had to put on
the box, or not at all. Now root gives the console a private socket and the
hub uses it. `carlos system status` gains one indented line under a box that
has a console or takes box calls, saying how the hub's last box call went:
its result, which way it went (the private socket, the operator's setting
`env`, or the old route scan), and how long ago. When the socket is not
usable, a second line says why, using the system's own reason.

The layout, the UX pass and the strings are in
`docs/superpowers/notes/copy/hub-console-socket.md`. Read it first: review the
copy in that layout.

## House rules (Paul's, all binding)

- No em dashes or en dashes, ever. Use a full stop and a new sentence.
- Plain words, short sentences. Say what to do next where there is a next
  step.
- Keep every placeholder (`<reason>`, `<host>`, `<path>`), every backticked
  name, unit name, path and setting exactly.
- Do not change meaning or the facts a string states. If a fact looks
  wrong, flag it.
- CLI status words are lower case, like the neighbouring `current`,
  `UNREACHABLE`, `behind → <version>`.
- Log lines (L1-L6) are not copy: do not review them.

## The rows

C1-C6 and R1-R10 in the note. R1-R10 print after `socket not ready: ` and
also in root's journal line, so they read as a clause, lower case, no full
stop at the end.

## Output

A table: key, new text (or "approved"), why. Then one line: done.
