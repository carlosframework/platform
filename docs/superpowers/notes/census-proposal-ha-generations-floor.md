# Census approval: ha-generations-floor

Ruling `census-ruling-ha-generations-floor`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `internal/hafresh`, `internal/lease`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/lease/tombstone.go:readLockFields`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- quiet `internal/lease/tombstone.go:readLock`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `4abde13ec40d53a479684b7f1e2079fbedb6c40cb1a28819c97853cdab768b2f` → `7ca068c5c146a679b4726d74fe43cf9c47f97080f9c08b761a36a9a12a5a3c54`.

Overlay: `internal/provision/testdata/plan14-root-reads-ha-generations-floor.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
