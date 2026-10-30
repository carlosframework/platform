# Fleet public routes: copy deck

Every user-facing string of the fleet public routes feature (spec
`docs/superpowers/specs/2026-10-29-fleet-public-routes-design.md` rev 4, plan
`docs/superpowers/plans/2026-10-30-fleet-public-routes.md`). The gate is
`approved_fleet_routes_copy_test.go` at the repo root, which reads this deck in
the format of `2026-10-29-fleet-secrets-key-copy.md`: columns id, file, text,
status. Ids are `FPR-C01` upward, never renumbered.

Every row was a `pending` draft until copy review settled the words. Paul
approved all eight unchanged on 2026-10-30
(`.superpowers/sdd/2026-10-30-fleet-public-routes/copy-approved.json`), and
FPR-C06 and FPR-C07's file cells moved to `internal/console/fleetfloor.go`,
where `fleetCreateFloorRefusal` lives (preflight #11). A row comes back
`approved` with its final text. No later task writes a row
that is not `approved`, and each adds its ids to `fleetRoutesCopyBuilt` in the
commit that writes them.

The rules:

- The file cell is the exact repo-relative file the owning task writes the
  string into. The parenthesis after it names where in that file the string
  goes.
- A `\n` in a text is a line break inside one literal. A pipe inside a text is
  written `\|`, because Markdown needs it escaped in a table cell and Go must
  not print the backslash.
- No em dashes and no en dashes. A pause is a full stop and a new sentence.
- Console and CLI output is lower case after a full stop.
- Placeholders are Go verbs, filled in the order the row gives them. FPR-C05 is
  a `const` and cannot format, so the floor is written into its text at build
  time, as RD-32 writes `v0.31.0` (`layoutintent.go:296`); the row keeps its
  `%s`, and Task 8 checks the applied text against `"v"+FleetForwardFloor.String()`.
- Diagnostics and log lines are not copy, except the override log line
  (FPR-C04), which is, as the regional floor's RD-31 is (plan ruling P-2). The
  CLI shows only the flag's help text (FPR-C05). The held-host reason
  (FPR-C08) is computed by the console from its own registry (plan ruling P-3).

Placeholders by row:

- FPR-C01: the host, the app, the fleet.
- FPR-C02: the channel, its release, the floor, the target release.
- FPR-C03: the channel, the floor, the target release.
- FPR-C04: the target release, the floor, the channel.
- FPR-C05: the floor.
- FPR-C06: the channel, its release, the floor, the floor.
- FPR-C07: none.
- FPR-C08: the fleet.

## Tasks 3, 8, 9 and 11: the fleet public routes strings

| id | file | text | status |
|---|---|---|---|
| FPR-C01 | cli.go (`carlos add`, `route`, `remove` on a forward host; Task 3) | %s is app %s on fleet %s. its route follows the app's instance record, so change the app instead: carlos apps place or carlos instances delete | approved |
| FPR-C02 | internal/console/fleetfloor.go (409, a channel move across the floor; Task 8) | %s runs %s. this deployment has a customer fleet, so it must run %s or later. %s is not one. to move the channel there anyway, pass --allow-below-fleet-forward-floor | approved |
| FPR-C03 | internal/console/fleetfloor.go (409, a first publication below the floor; Task 8) | %s has no release yet. this deployment has a customer fleet, so its first release must be %s or later. %s is not one. to publish it anyway, pass --allow-below-fleet-forward-floor | approved |
| FPR-C04 | internal/console/fleetfloor.go (console log on the override; Task 8) | moving to %s below %s on %s with --allow-below-fleet-forward-floor: the hub keeps serving fleet apps it can no longer retire. remove their routes first | approved |
| FPR-C05 | internal/release/layoutintent.go (`FleetForwardFloorOverrideUsage`, flag help; Task 8) | allow a release below %s while customer fleets exist. a hub on that release keeps serving fleet apps it can no longer retire | approved |
| FPR-C06 | internal/console/fleetfloor.go (409, fleet create while a channel is below the floor; Task 9) | this deployment's %s channel is on %s, below %s. new fleets wait until every channel is on %s or later. try again after the deployment's next update | approved |
| FPR-C07 | internal/console/fleetfloor.go (503, fleet create when a channel pointer cannot be read; Task 9) | could not check this deployment's release channels. try again in a minute | approved |
| FPR-C08 | internal/console/apiinstances.go (REASON, a fleet-placed instance whose host another route holds; Task 11) | another route on the router holds this name, so requests do not reach fleet %s. the deployment's operator can remove that route | approved |
