# Census approval: static-live-in-seconds

Ruling `census-ruling-static-live-in-seconds`. The independent reviewer approves or rejects every change below, 3 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/edge/edge.go` `Edge.staticHandlerFor` | body | unchanged (3) | reuses the live handler of the same account, app and channel across reloads (weak pointer, cleared by EnableStatic and SetStaticRecheck), and gives a new one the process's change-index watch. in-memory wiring only: no read added, read sites unchanged (3), and the reused handler was built from the same three route fields. |
| `internal/edge/static.go` `newStaticHandler` | body | unchanged (3) | sets one more field, a constant duration. no read added, read sites unchanged (3). |

Envelopes re-pinned: `internal/edge`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/edge/edge.go` `Edge.staticHandlerFor`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route;rev3=census-ruling-devbox-mode;basis=devbox mode (#474): when WithLocalStatic set localStaticRoot (only edge.ServeDevbox sets it, run by carlos devbox serve as the unprivileged carlos-devbox user), a static route is handed to newLocalStaticHandler instead of the release store. Reads the same Route (its App) as before; with the root unset the store path is byte-for-byte unchanged. No new read;rev3=census-ruling-static-sweep-periodic;basis=hands each static handler the process staticTrees record (ss.trees) and registers it there (weak pointer); in-memory wiring only, no read added; read sites unchanged (3)
- `internal/edge/static.go` `newStaticHandler`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=J1;basis=root-route

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/edge/static.go:staticSite.extractRelease`: reads +file:CreateTemp, +file:Stat ×2; written legacy, accepted-legacy, frozen
- new `internal/edge/static_refresh.go:guardedReader.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- quiet `internal/edge/static.go:staticSite.ensureExtracted`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `a9604d438b28d78314477ff78abff8c88f37a8244305ecb70bb23521ed58b0ef` → `016422c649b2d1f88c76aca589d11593ed55314a12b1909b9571c84eb36a8904`.

Overlay: `internal/provision/testdata/plan14-root-reads-static-live-in-seconds.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
