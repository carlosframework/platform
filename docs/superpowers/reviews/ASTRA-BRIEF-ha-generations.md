# Astra design review: region HA per-holder storage generations (round N of max 3)

Worktree /home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-generations, branch design-ha-generations.
Spec: docs/superpowers/specs/2026-11-12-region-ha-storage-generations-design.md (read the commit named in the prompt).
Reading only: no edits. Leave GOCACHE unset if you build anything.

Context: this is your wake-race review's option 2 (~/.cache/ha-flakes/wake-race/FINDINGS.md). Paul ruled
(2026-11-12): containment now (branch ha-unclean-marker-waits, region HA spec rev 6.7), this spec now, build
after G6. Fixed decisions, do not re-argue: generations are per holder; build after G6; clean markers keep the
drain's fast handover. The three questions in spec section 10 are open for Paul: give your recommendation.

Review question: does the design guarantee G1-G5 (spec section 2) for every writer and reader, so that no
successor's history can contain or be replaced by a write an earlier holder sent, without any time wait? Check
against the code: the take protocol (section 4) and its races, Litestream 0.5.14 behaviour on a restored database
with the union client (section 5.1, db.go checkDatabaseBehindReplica, Replica.Sync, compaction, retention), the
reader inventory (section 6.1; is any reader missing?), PITR (6.2), moves (6.3), files (7), retention and the
7-day noncurrent expiry (8), the old-binary fence and gate (9: verify old HAOn/ParseOwner really refuse).
A mechanism that is named, bounded and assigned to a slice is complete at spec level; do not ask for plan detail.
If this is round 2 or 3: first a disposition table of the previous round's findings, then only new findings.

Output: findings P1/P2/P3 with file:line or spec section citations; verdict READY / READY AFTER FIXES / NOT READY.
Concise.
