# Review brief, round 1: S3 polling part 4 spec

Review `docs/superpowers/specs/2026-11-27-s3-polling-4-design.md` (rev 1) on
branch `s3-polling-3`. Context: part 3 (`2026-11-27-s3-polling-3-design.md`
§0 and §3.4, and `CODEX-FINDINGS-S3-POLLING-3-R1..R3.md`) cut a slot cache
after four fence flaws. Part 4 keeps every slot read live and in
record-then-slot order and only narrows WHICH records each bulk reader
judges, using body fields read first. Read-only. Cite file:line.

Attack G2 ("decisions identical to today's"): for each reader in §3.1-§3.2,
find any output (route mint/converge/remove, holds, LifetimeIndex, HA
ingress, replica observations, departures, report and completeness flags,
asset-authority confirmations, moves idle, console reader actions and rows,
retention pins) that depends on a verdict for a record the filter skips.
Check the eight selection rules in §3.1 against reconcile.go's consumers
(hosts counts, protect, unread, stale, observed, FleetOwners, dispute maps),
and §3.2's table against each console/housekeeper reader. Check that §4's
differential test would actually catch a missed dependency (what it
compares, what fixtures it needs). Flag any reader still judging in bulk
that the spec misses.

P1 (a decision changes), P2 (goal missed or rework), P3 (minor). End with
ACCEPT or NOT READY. Max three rounds.
