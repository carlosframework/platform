# Review brief: S3 polling part 3 spec (rev 1, commit 3bc98d1e)

Review `docs/superpowers/specs/2026-11-27-s3-polling-3-design.md` on branch
`s3-polling-3` of carlos/platform (Go). Read-only. Verify claims against the
code in this worktree; cite file:line for every finding.

Focus, in order:

1. Fence safety of §3.1 (S1). Find any path where, under the proposed slot
   cache, a box or the console could take an effect (route mint/converge/
   remove/forward, adopt, hold, wake, run launch, local delete, record or
   bucket write) on a lifetime the slot no longer vouches for, for longer than
   today. Check the claim that record writes re-observe live at write time
   (updateRecordSeeding, claimRawUpdateRecord), and the "already re-scan over
   freshStore" claim in reconcile. Check that keying cache validity on the
   app scope generation is sound given the console's write orders (create:
   slot then record; retire: tombstone record, then slot, then delete;
   migrate; orphan retirement) and that §3.1's bumps cover every slot write.
2. Whether S1's cache can reach G1 given how passes actually run (scoped
   passes, instancesLoop, backstop Rebuild), and whether anything else reads
   slots in bulk that the appendix misses.
3. S2: whether porting part 2's relay commits (06dd3fb1, f9c1e72d, e3a59e52,
   5acbc3f3, 6b1522ab on origin/s3-polling-336-2) alone is coherent without
   part 2's later tasks, and anything on main since 2026-10-25 that changes
   the relay's write or serial-bump paths.
4. S3: correctness of caching closed metrics hours and of delimiter-listing
   box names (does any writer rewrite a closed raw hour; does the render rely
   on the flat listing for anything else).
5. S4: whether the witness as described is buildable with the existing fakes
   and fake clocks, and whether the ceilings are coherent.

Output: numbered findings, each P1 (unsafe or wrong), P2 (will not reach the
goal or will need rework), P3 (minor), with evidence and a concrete fix. End
with ACCEPT or NOT READY.
