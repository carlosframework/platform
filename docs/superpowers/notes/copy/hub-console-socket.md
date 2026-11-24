# Hub console socket: UX pass and copy

Plan Task 6 (`docs/superpowers/plans/2026-11-24-hub-console-socket.md`).
The UX pass comes first, then the copy review in the layout below.

## UX pass (2026-11-24)

The question an operator brings: "does this hub hand boxes' calls to its
console, and how?" `carlos system status` already prints one line per box
(label, platform, channel, release, state). The console's answer goes on its
own indented line under a box that has a console or takes box calls, so the
box line keeps its columns and the answer leads with its state.

First draft put the answer at the end of the box line. Rendered at 48
columns (the 390 px case) the box line already wraps at about 60
characters, and the suffix landed mid-line on the wrap, hard to find. Moved
to its own line, which starts in column 3 at every width.

Rendered, 160 columns, no colour (states in colour: `ok` green, a status
code red, `socket not ready` amber, `no call yet` plain):

```
carlos-flagship-ie   linux-arm64  stable  v0.42.0    current
  console  ok · socket · 2m00s ago
carlos-dev-ie        linux-arm64  stable  v0.42.0    current
  console  ok · env · 40s ago
  socket not ready: root's console fleet record is not exclusive: console.service sets RuntimeDirectoryPreserve=yes, so /run/carlos-console would outlive the console
carlos-dev-ie-b      linux-arm64  stable  v0.42.0    current
  console  503 · route scan · 1m05s ago
  socket not ready: lstat /run/carlos-console: no such file or directory
carlos-hub-b         linux-arm64  stable  v0.42.0    current
  console  no call yet
```

Rendered, 48 columns:

```
carlos-flagship-ie   linux-arm64  stable  v0.42
.0    current
  console  ok · socket · 2m00s ago
carlos-dev-ie-b      linux-arm64  stable  v0.42
.0    current
  console  503 · route scan · 1m05s ago
  socket not ready: lstat /run/carlos-console: n
o such file or directory
```

What the pass changed:
- State first: the result (`ok`, or the status code) is the first word
  after `console`, then the source, then the age.
- "Socket not ready" is shown only when the socket is not ready, never
  "socket ready" (a healthy hub prints one short line).
- The reason is on its own line and is the system's own words; it can be
  long, and wraps without hiding the state above it.
- No colour still reads: every state is a word, never a colour alone.
- On a light background the green and red are the CLI's existing `ok` and
  `bad` colours already used on the same screen (`colorFor`); amber is its
  `warn`. Nothing new to check for contrast.

## Strings for copy review

C1  `console` (the line's label)
C2  `ok` (a 2xx answer), or the status code
C3  sources: `socket`, `env`, `route scan`
C4  `<age> ago` (the CLI's `agoText`)
C5  `no call yet`
C6  `socket not ready: <reason>`

Log lines:
L1  edge: `edge: fleet replica calls do not use the console socket: <reason>`
L2  root: `console fleet: <outcome>, exclusive=<true|false>[: <reason>]`
L3  console: `console: no fleet socket: <dir> does not exist (root's drop-in gives console.service that runtime directory); serving TCP only`
L4  console: `console: no fleet socket: <dir> <refusal>; serving TCP only`, `console: no fleet socket: <error>; serving TCP only`
L5  console: `console: fleet socket listening on <path>`
L6  console: `console: <addr> stopped serving: <error>; the main listener carries on`

Root's reasons (C6 and L2 carry them):
R1  `the drop-in is not in effect: console.service has no RuntimeDirectory=carlos-console`
R2  `console.service sets RuntimeDirectoryPreserve=<v>, so /run/carlos-console would outlive the console`
R3  `console.service's RuntimeDirectoryMode is <m>, not 0755`
R4  `a capability drop-in for <host> also claims /run/carlos-console`
R5  `/run/carlos-console exists while console.service is <state>, so something else made it`
R6  `no console.service on this box`
R7  `cannot record a pending reload, so nothing was changed: <error>`
R8  `changing <path>: <error>; the next pass reloads`
R9  `daemon-reload after changing <path>: <error>; the next pass retries`
R10 `daemon-reload owed by an earlier pass failed: <error>`

## Copy review

(Luna pass result below.)

Luna pass, 2026-11-24 (`codex exec -m gpt-5.6-luna -s read-only`, brief
`LUNA-COPY-BRIEF-hub-console-socket.md`): every row C1-C6 and R1-R10
approved as drafted. Log lines L1-L6 are not copy and were not reviewed.

## Strings added after the first pass (task reviews, rounds 1-4)

Root's reasons (after `socket not ready: root's console fleet record is not exclusive: `, and in root's journal line):
R11 `/run/carlos-console belongs to uid <n>, not console.service's user (uid <m>)`
R12 `console.service sets DynamicUser=<v>, so its user cannot be checked`
R13 `console.service runs as <user>, whose uid cannot be found: <error>`
R14 `console.service runs as root, and a listener that started as root and dropped to another user still reads as root, so the socket's listener cannot be proved`
R15 `checking /run/carlos-console: <error>`

The edge's own reasons (after `socket not ready: `):
E1  `root's console fleet record is not exclusive: <reason>`
E2  `root's console fleet record: <error>`
E3  `a change to console.service's drop-in is waiting for a daemon-reload`
E4  `/run/carlos-console belongs to uid <n>, not the console's (uid <m>)`
E5  `/run/carlos-console is not a directory only its owner can write (<mode>)`
E6  `/run/carlos-console/fleet.sock is not a socket (<mode>)`

Luna pass 2, 2026-11-24 (same brief): R11-R15, E1-E3 and E6 approved; E4
and E5 rewritten by Luna and applied verbatim:
E4 `/run/carlos-console belongs to uid <n>, not the console user (uid <m>)`
E5 `/run/carlos-console is not a directory that only its owner can write (<mode>)`
