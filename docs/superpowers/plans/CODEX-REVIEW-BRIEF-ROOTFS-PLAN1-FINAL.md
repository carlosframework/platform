# Final whole-branch review: rootfs apps Plan 1 (ship), branch rootfs-apps-1-ship

You are the final reviewer before merge. Review commits 88ac7070..460eec0f (Plan 1's
code; the docs before 88ac7070 are the already-reviewed spec and plans). The
full diff is in `.superpowers/sdd/2026-10-24-rootfs-apps-1-ship/review-88ac7070..460eec0f.diff`
(read it; it is large, review in passes).

Read: the spec `docs/superpowers/specs/2026-10-24-rootfs-apps-design.md` (rev 5),
the index `docs/superpowers/plans/2026-10-24-rootfs-apps-0-index.md` (contract
and rulings), Plan 1 `docs/superpowers/plans/2026-10-24-rootfs-apps-1-ship.md`,
`AGENTS.md`, and the build ledger extract
`.superpowers/sdd/2026-10-24-rootfs-apps-1-ship/final-review-ledger.md` (every
controller ruling, every deferred minor, every item carried to later plans).

Report, in priority order:
1. Defects that make the shipped code wrong or unsafe: a rootfs release an old
   box would stage (C2); an app's kind or hibernation changing after its first
   ship (§5.0); untrusted image input escaping (paths, links, sizes); scratch,
   containers or spool left behind; anything from an image or release reaching
   the developer's docker/podman CLI environment; a console door that reads
   upload bytes before refusing or lets one tenant block others; copy that
   differs from the approved deck.
2. Cross-task integration problems no single task review could see.
3. Triage of the deferred minors in the ledger: which must be fixed before
   merge (say why), which can stay deferred.
4. Census overlays and the record-write census entries that misstate what a
   unit reads.
Do not re-argue the spec's rulings R1-R11 or the ledger's controller rulings
unless one is unsafe; then say exactly why. For each finding: severity
(Critical / Important / Minor), file:line, failure scenario, smallest fix.
End with a verdict: ready to merge, ready after fixes, or not ready.
