# Review brief: #1722 Task 7 (an attached hostname's own path map), round 1 of 3, with its census

Repo carlos/platform, branch `path-maps-1722`, commit bd2b0af503ed5f1b27096dd1d47a9aba6a06ca3b.
Under review: commit bd2b0af503ed5f1b27096dd1d47a9aba6a06ca3b only (`git show bd2b0af503ed5f1b27096dd1d47a9aba6a06ca3b`): `attachAliasPaths`
(internal/edge/pathremote.go), its call in `Edge.Reload`, the test
`TestForwardAttachedNameOwnPathMap`, and the plan's Task 7. The rest of
the branch passed three rounds and census checks; do not re-review it.

## Fixed: do not re-argue

Paul's rulings (2026-12-06), recorded in the plan: a fleet front selects
only ungated hub-local targets (`fleetFrontTarget`), login handling for
forward hosts is main's, the published owner is main's, purge uses
`sameBoxTarget`, `.carlos` is refused at publish, derive and fold. Tito's
ti.to is one of thirteen names attached to one route; the map must apply to
ti.to only.

## What to check

1. Tenancy: can an attached name's own map select anything its claim's
   account could not (another account's route, another tenant's alias
   row with the same name, a row whose account/app differ from the alias
   row's)? Are alias rows and path rows both written from the same claim
   (`internal/domains/aliases.go`, `derivePaths`)?
2. Every box: on the hub's fleet forward entry, on a fleet box (where the
   attached name is an alias of a local route), and on a plain box. Does
   anything downstream (login re-resolution for non-forward hosts, purge,
   demo filtering, regional fold, the remote map, the edges file's owner)
   now behave wrongly for an alias that carries its own map?
3. That an attached name with no rows still inherits exactly as before.
4. The census card `docs/superpowers/notes/census-proposal-path-maps-1722.md`:
   a verdict for every unit and envelope, by its review question.

## Severity and output

P1 (unsafe, broken, test fails; blocks merge), P2 (fixed without another
round), P3 (follow-up). Findings with file:line evidence, then the census
verdicts, then: **READY**, **READY AFTER FIXES** or **NOT READY**, and
CENSUS APPROVED or CENSUS REJECTED (units). Do not edit files. Do not spawn
subagents. Targeted `go test -run` is fine (leave GOCACHE unset).
