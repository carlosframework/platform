# Census approval: ha-lease-fixes

Ruling `census-ruling-ha-lease-fixes`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/lease/owed.go` `SetObligationDir` | body | unchanged (2) | loads one more optional field of the same obligation file, sent (the bytes of a lock this process wrote without an answer); same directory, same files, same name and field checks; the field only lets the release recognise that lock as its own, byte for byte (#2178) |
| `internal/lease/owed.go` `persistLocked` | body | unchanged (1) | writes that same optional field (sent) in the obligation file; same temporary file, fsync, rename and directory fsync; a take in doubt is never written to disk (#2178) |

Envelopes re-pinned: `internal/lease`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/lease/owed.go` `SetObligationDir`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-p1a;basis=new (region HA P1a), the agent as carlos, once at start with <data>/.ha-owed: creates it 0700 and loads every <sha256>.json obligation in it (+file:ReadDir, +file:ReadFile), refusing one whose name is not the hash of its own bucket and key or whose fields are missing; /data is chowned to carlos 0750 by bootstrap, so only the agent (and root) can write the directory; an obligation is a marker PUT the agent retries with its own credentials
- `internal/lease/owed.go` `persistLocked`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-region-ha-p1a;basis=new: writes an obligation durably into the obligation directory: os.CreateTemp (+file:CreateTemp), write, fsync, rename to <sha256(bucket/key)>.json, fsync the directory; agent-run as carlos

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/lease/legacytake.go:readLockBody`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- quiet `internal/lease/legacytake.go:readViewClock`: reads nothing now; retired while it reads nothing (or its row keeps no sites)

Seal: `2324549ace5fb3a3e62e382e3e17b008fe34bc91a2657a85b8254c6fdd74256a` → `6c1f57676c1d3d3ff006008dd63be4438b67845dbdfa0aee3f9675abb7bc0124`.

Overlay: `internal/provision/testdata/plan14-root-reads-ha-lease-fixes.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
