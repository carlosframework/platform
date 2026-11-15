# Census approval: omr-run

Ruling `census-ruling-omr-run`. The independent reviewer approves or rejects every change below, 1 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `move.go` `mover.roundTrip` | body | unchanged (1) | sendOnce (set only by carlos move offline run): a POST gets GetBody nil so the HTTP transport cannot resend it by itself. Request building only; it reads nothing new and the response handling is unchanged. |

Envelopes re-pinned: `.`, `internal/moves/offlinerun`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `move.go` `mover.roundTrip`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-moves-offline;basis=the carlos CLI on a person's machine, as that person (no box unit): main's body with the offline status view's waiting sentence read from the reply (WireWaiting); read site unchanged, offset moved

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `move_offline_run.go:mover.offlineRun`: reads +file:OpenFile; written legacy, accepted-legacy, frozen

Seal: `e8043922abe9911a69ed6f5a9f8ec1d8f1db1aaf0c250f369cadff8ed394b079` → `f82b5e513d7434e1440c13aa4aa8bc06348745749a21593cf453f761ded0781b`.

Overlay: `internal/provision/testdata/plan14-root-reads-omr-run.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
