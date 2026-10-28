# Census approval: console-slow-writes

Ruling `census-ruling-console-slow-writes`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/edgesfile`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/release/program.go:readProgramManifest`: reads +file:ReadAll; written legacy, accepted-legacy, frozen

Seal: `886863e79986b005cf52aa11445a49c1bbc3fb9b55bce25915fc21d0e65f1b7f` → `fe61ef9b2ecbb7d3d2049b8e6c9746ee08d3ea32dc1e65455e126771447f403f`.

Overlay: `internal/provision/testdata/plan14-root-reads-console-slow-writes.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.

## Branch context

Branch `console-slow-writes` makes the console's slow CLI writes faster
(ship, instance create, app create, promote). The two envelopes move
because two functions in root-binary packages changed shape. One new unit
appears, from Astra's round 1 memory finding.

- `internal/release`, `PreviousProgram` (program.go): the wrong-program
  rule reads the 20 newest manifests ten at a time instead of one after
  another, then judges them in the listing's order exactly as before. The
  first store error in that order still fails the check closed; missing
  and unparseable manifests are still skipped and logged with the same
  text. New helpers `readProgramManifest` (one manifest's read and
  verdict) and `forEachBounded` (a bounded worker pool). Callers: both
  ship doors (the console's API ship and the direct-bucket `carlos ship`).
  Root does not call it.
- New unit `readProgramManifest` (`+file:ReadAll`): after round 1 it opens
  the same key with `OpenQualified` (the streaming twin of `GetQualified`:
  same key, same not-found answer) and reads at most
  `maxProgramManifestBytes` (1 MiB) and one byte with
  `io.ReadAll(io.LimitReader(...))`. The ReadAll is over that capped
  object-store body, not a file path. A manifest over the cap is skipped as
  one that does not validate; a worker keeps only program, built-at and
  version once judged. Before, the whole body came through `GetQualified`
  with no cap.
- `internal/edgesfile`, `ReadLiveSnapshot` (snapshot.go): its join half
  is split out as `JoinLive(snap, boxes, complete, loadErr, now)`, and
  `ReadLiveSnapshot` now calls it with the same two reads in the same
  order. The rulings, the completeness flags and the once-said logs are
  the same lines. The console calls `JoinLive` after reading the edges
  files and the box reports at once.

The record-write census (9B8) gains a layer on main's newest inventory
(`consoleSlowWritesWriteCensusInventory`, on
`teamScopedCredentialsWriteCensusInventory`): `Server.runningThings` is
re-pinned, still key-site, now naming `RecordsPrefix` beside
`ParseRecordKey` because it lists each counted app's records prefix
instead of the account's whole prefix. It writes nothing. Astra approved
this row, and both envelopes, in round 1 at d38e5827.
