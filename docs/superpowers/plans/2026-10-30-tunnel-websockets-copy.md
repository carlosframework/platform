# Tunnel WebSockets: copy deck

Every user-facing string of the tunnel WebSockets feature (spec
`docs/superpowers/specs/2026-10-30-tunnel-websockets-design.md` rev 4, plan
`docs/superpowers/plans/2026-10-30-tunnel-websockets.md`). The gate is
`approved_tunnel_websockets_copy_test.go` at the repo root, which reads this
deck in the format of `2026-10-30-fleet-public-routes-copy.md`: columns id,
file, text, status. Ids are `TWS-C01` upward, never renumbered.

Every row was a `pending` draft until copy review settled the words. Paul
approved all three unchanged on 2026-10-30
(`.superpowers/sdd/2026-10-30-tunnel-websockets/copy-approved.json`). A row
comes back `approved` with its final text. No later task writes a row that is
not `approved`, and each adds its ids to `tunnelWebSocketsCopyBuilt` in the
commit that writes them.

The rules:

- The file cell is the exact repo-relative file the owning task writes the
  string into. The parenthesis after it names where in that file the string
  goes.
- A `\n` in a text is a line break inside one literal. A pipe inside a text is
  written `\|`, because Markdown needs it escaped in a table cell and Go must
  not print the backslash.
- No em dashes and no en dashes. A pause is a full stop and a new sentence.
- Console and CLI output is lower case after a full stop. TWS-C03 is a page
  body a visitor reads, so it is a sentence.
- No row has a placeholder.

## Task 5: the tunnel WebSockets strings

| id | file | text | status |
|---|---|---|---|
| TWS-C01 | internal/apperr/availability.go (`causeText[CauseTunnelBusy]`) | the fleet box has too many open connections | approved |
| TWS-C02 | internal/apperr/availability.go (`causeText[CauseTunnelUpgradeUnsupported]`) | the fleet box runs a release that cannot carry WebSockets | approved |
| TWS-C03 | internal/edge/tunnel.go (503 body when a box is at its cap) | Too many open connections to this app's box. Try again shortly. | approved |
