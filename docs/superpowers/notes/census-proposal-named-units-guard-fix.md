# Census approval: named-units-guard-fix

Ruling `census-ruling-named-units-guard-fix`. The independent reviewer approves or rejects every change below, 2 with a new disposition; nothing goes to the census owner (Paul, #280, 2026-10-26).

| unit | change | read sites | what changed |
|---|---|---|---|
| `internal/host/unitops.go` `RunSystemNamedUnitsInstall` | body | unchanged (1) | InstallNamedUnits now also returns the unguarded reason; the verb prints it beside the installed path. No new read |
| `internal/host/unitops.go` `consoleGuardHost` | body | unchanged (1) | the guard read now distinguishes an untrusted chain, which is treated as unguarded (Paul's ruling 2026-11-19): it walks <opt>/system/guard first with rootstate.OpenTrustedDir (same root-trusted walk as before); os.ErrPermission from that walk is ok=false, no error, with an unguarded reason; absent is ok=false as before; then it opens console-ready.json in the walked directory with rootstate.OpenTrustedFileIn (same file checks as OpenTrustedFile: no symlink, root-owned, one link, not group/other-writable) and an untrusted, oversized or hostless marker still refuses. No new read: the same marker through the same checks, split in two |

Envelopes re-pinned: `.`, `internal/host`, `internal/rootstate`.

Review: a model from the other family than the author reads the branch's diff against main on the amadan.net remote (`origin` or `amadan`, whichever points at amadan.net) and gives a verdict for every unit and every re-pinned envelope above. For a unit, compare the change with its recorded disposition and basis below; for an envelope, read every changed function in the package and what it reaches. Reject if the change lets root open, run, query or follow anything it did not before from a path or input a tenant, an app or a box agent can create, write or name; if it weakens a check, refusal, validation, argument or environment the basis relies on; or if the diff cannot settle either. Otherwise approve. Record each verdict on #280 with the tip. A rejected unit goes back to the author to correct; nothing escalates to the census owner.

Recorded dispositions, which each change must still satisfy:

- `internal/host/unitops.go` `RunSystemNamedUnitsInstall`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-named-units-param-114;basis=new (Task 7, renamed from RunSystemNamedUnits): carlos system named-units install <file>: refuses unless euid 0, reads the operator-given <file> by root's own choice at the command line and hands it to InstallNamedUnits, which now also runs both decoders and the console guard rule under the lock
- `internal/host/unitops.go` `consoleGuardHost`: legacy, task accepted-legacy. Basis: accepted-legacy;rev3=census-ruling-named-units-param-114;basis=new (Task 2/4): root's trusted read (rootstate.OpenTrustedFile, MaxRecord cap) of <opt>/system/guard/console-ready.json, the marker root's guard-arm writes; absent is unguarded, any other failure or a marker naming no valid live host is an error that refuses the install; the host is taken only when the bytes equal release.LiveLink(opt, host)

New dispositions, which census-propose wrote and the reviewer checks against the unit's reads and the diff:

- new `internal/rootstate/file_linux.go:OpenTrustedDir`: reads +file:Open; written legacy, accepted-legacy, frozen
- new `internal/rootstate/file_linux.go:OpenTrustedFileIn`: reads +file:Fstat; written legacy, accepted-legacy, frozen

Seal: `879cc401365966a2ca23962245ce9dff4b7879fe7a27b7691c3d91a4e70ff6e8` → `aa2c0729fe761d6438d2e8b9ef4ef2c1a20699f5e81dded1783c9a008dfafba9`.

Overlay: `internal/provision/testdata/plan14-root-reads-named-units-guard-fix.tsv`, appended to `internal/provision/testdata/plan14-root-reads-chain.tsv`.
