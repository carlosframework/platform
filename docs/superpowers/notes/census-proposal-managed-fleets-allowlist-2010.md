# Census approval: managed-fleets-allowlist-2010

Ruling `census-ruling-managed-fleets-allowlist-2010`. The independent reviewer approves or rejects every change below, 0 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `system_managedfleets.go` `runSystemManagedFleets` | body | unchanged (1) | Adds mutually exclusive account list and clear flags for the system operator. Only --file reads settings from disk, as before. No new root read. |

Envelopes re-pinned: `.`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `system_managedfleets.go` `runSystemManagedFleets`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-managed-fleets-2a;basis=Explicit operator CLI reads only the --file JSON settings input with os.ReadFile, then sends it to an authenticated configured-system-operator API; not called by a root unit or tenant request. Copy (approved review 2026-11-02): usage text and the invalid-JSON message now say managed fleet settings; no read changed.;rev3=census-ruling-cli-registry-words;basis=argument routing: the show/set word check, bare usage (stderr, exit 2), help (stdout, exit 0) and unknown word (log.Fatal) moved into systemManagedFleetsCommand's children and Fallback; runSystemManagedFleets now takes the verb as a parameter (verb, args) instead of args[0]; the same flags, the same set/show --file rule, the same one os.ReadFile of --file; no root read added

Seal: `4cec573e38610b0f2e35eaa803dfb91ca9e41436c8e551bb7e8d1d5d6a795416` → `9cf195f82a6c5becfad960b4e14b31cdb3f46753cbab04c5d503c3b556269719`.

Overlay: `internal/provision/testdata/plan14-root-reads-managed-fleets-allowlist-2010.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
