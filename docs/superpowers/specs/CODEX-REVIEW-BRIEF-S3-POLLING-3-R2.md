# Review brief, round 2: S3 polling part 3 spec rev 2

Review `docs/superpowers/specs/2026-11-27-s3-polling-3-design.md` (rev 2) on
branch `s3-polling-3`. Your round 1 findings are in
`CODEX-FINDINGS-S3-POLLING-3-R1.md`; rev 2 marks its answers **(codex N)**
and answers a builder check marked **(builder N)**. Read-only. Cite file:line.

1. For each round 1 finding, say ADDRESSED or NOT ADDRESSED, with reason.
2. Attack the new design in §3.1 (mandatory slot journal + cache): the
   ordering argument under S3 strong consistency; the intent/done protocol
   and a console dying between steps; CAS contention on the journal; the
   floor; per-event live reads refreshing cache entries; the writer_build
   bootstrap and rollback guard; whether every slot write really goes
   through provision.WriteHostIncarnation; whether any bulk reader is still
   missing from the appendix.
3. S2's environment additions and S3's ETag listing: anything still wrong.
4. S4: buildable with existing fakes; counter wrapper placement.

Only new or unaddressed problems. P1 (unsafe or wrong), P2 (will not reach
the goal or needs rework), P3 (minor). End with ACCEPT or NOT READY.
