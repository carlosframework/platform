# Census approval: group-roll-verb

Ruling `census-ruling-group-roll-verb`. The independent reviewer approves or rejects every change below, 24 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

Envelopes re-pinned: `.`, `internal/grouproll`, `internal/grouprollaws`, `internal/release`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/grouproll/config.go:LoadConfig`: reads +file:ReadFile; written legacy, accepted-legacy, frozen
- new `internal/grouproll/depart.go:Engine.Depart`: reads +file:Create, +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/grouproll/engine.go:Engine.blocked`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/grouproll/engine.go:Engine.preflight`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `internal/grouproll/journal.go:Journal.read`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `internal/grouproll/plan.go:Engine.Plan`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `internal/grouproll/probe.go:Engine.Probe`: reads +file:Create; written legacy, accepted-legacy, frozen
- new `internal/grouproll/roll.go:Engine.Roll`: reads +file:Create, +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/grouproll/roll.go:Engine.closeLost`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/grouproll/state.go:State.ActiveID`: reads +file:Lstat ×2, +file:Read, +file:ReadDir; written legacy, accepted-legacy, frozen
- new `internal/grouproll/state.go:State.Create`: reads +file:Create; written legacy, accepted-legacy, frozen
- new `internal/grouproll/state.go:State.Read`: reads +file:Read, +file:ReadAll; written legacy, accepted-legacy, frozen
- new `internal/grouproll/state.go:randomHex`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `internal/grouproll/state_unix.go:lstatOwner`: reads +file:Lstat; written legacy, accepted-legacy, frozen
- new `internal/grouproll/state_unix.go:privateFile`: reads +file:Fstat, +file:Open; written legacy, accepted-legacy, frozen
- new `internal/grouproll/state_unix.go:syncDirectory`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `internal/grouprollaws/group.go:Adapter.TemplateRelease`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `internal/grouprollaws/pty_linux.go:openPTY`: reads +file:Open ×2; written legacy, accepted-legacy, frozen
- new `internal/grouprollaws/pty_unix.go:pty.run`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `internal/grouprollaws/pty_unix.go:runVersion`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `internal/grouprollaws/session.go:newNonce`: reads +file:Read; written legacy, accepted-legacy, frozen
- new `internal/grouprollaws/transport.go:boundBody.HandleDeserialize`: reads +file:ReadAll; written legacy, accepted-legacy, frozen
- new `internal/grouprollaws/transport.go:boundedBody.Read`: reads +file:Read ×2; written legacy, accepted-legacy, frozen
- new `system_group.go:runSystemGroup`: reads +file:Lstat; written legacy, accepted-legacy, frozen

Seal: `499c08fd29787c5de2aa0197c05f82f6db0ab7760eb7d980bb24211e289e4c24` → `9668105384b1abd5009d76a73e37eef7f5c358eb5b08a3d1fe35f7c411e4d200`.

Overlay: `internal/provision/testdata/plan14-root-reads-group-roll-verb.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
