Reviewed census round **2 of 3** at `ba87593d93fc8c7cbe2a987d6220c5d1e1271454`, against merge base `40d86b44c2412c76348b106c680ed1e8fc5a6897`, focusing on the fix wave after `5e4b79c3`.

The overlay changes exactly the eight named units and two envelopes. Their `legacy/accepted-legacy` dispositions remain appropriate. Unchanged units, the schema, and the `.`, `internal/domains`, and `internal/host` envelopes retain round 1 approval.

| Unit | Decision | Lines read and basis |
|---|---|---|
| `PathFront` | APPROVE | [pathroute.go][predicate], 10–22. Requires an empty import gate; narrows eligibility using the existing route value. |
| `PathTarget` | APPROVE | [pathroute.go][predicate], 24–31; [importgate.go][gate], 35–54. Retains ready-route eligibility; the selected target remains subject to its import gate. |
| `var PathEligibilityCases` | APPROVE | [pathroute.go][predicate], 42–71. Adds literal cases for import-gated and rollback-closed routes; no runtime authority or external read. |
| `Edge.selectFromServedFront` | APPROVE | [pathselect.go][selection], 410–442. Extracted front validation preserves exact-name, entry-shape and account checks. |
| `requestSelection.haRouteName` | APPROVE | [pathselect.go][selection], 93–110. Uses the target’s HA identity only when a qualifying front selected it; other names retain their requested identity. |
| `Edge.selectUpstream` | APPROVE | [pathselect.go][selection], 120–164, 312–352. Adds `FrontAccount` only after front validation. Pin, door and verified-hop restrictions remain intact. |
| `isFrontRoute` | APPROVE | [pathselect.go][selection], 434–442. Requires the route’s own exact entry and rejects aliases, platform aliases and regional entries before applying `PathFront`. |
| `pathRouteKind` | APPROVE | [pathroute.go][predicate], 33–40. Preserves the shared kind and exclusion checks; no additional input source. |

| Re-pinned envelope | Decision | Lines read and basis |
|---|---|---|
| `internal/edge` | APPROVE | Selection units above, including `selectForUnservedFront`, 451–481; [haingress.go][ha], 44–143; [homemap.go][homes], 449–485, 603–710, 1281–1293, 1433–1457; [upgradetriggers.go][triggers], 1–68; [upgrades.go][upgrades], 213–290; [pathhop.go][hop], 108–267. New triggers revalidate existing reservations through the shared ownership verdict after releasing snapshot/key locks. No new root-controlled destination, executable input or storage access. |
| `internal/registry` | APPROVE | [pathroute.go][predicate], 1–71. Changes are confined to predicates over existing route fields and shared test fixtures. No new database or filesystem operation. |

**Findings**

- **P1:** None found.
- **P2:** None found.
- **P3:** None raised.

**Validation:** Changed Go files pass formatting and diff-whitespace checks. Targeted tests could not start because the read-only sandbox prevented Go from creating its build directory. This is source-review approval, not a passing test result. No files were edited, no subagents were spawned, no full suites ran, and `GOCACHE` remained unset.

[predicate]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/registry/pathroute.go:10
[selection]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathselect.go:93
[gate]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/importgate.go:35
[ha]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/haingress.go:44
[homes]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/homemap.go:449
[triggers]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/upgradetriggers.go:1
[upgrades]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/upgrades.go:213
[hop]: /home/paulca/.paseo/worktrees/03ai90xp/path-routes-across-boxes/internal/edge/pathhop.go:108

READY