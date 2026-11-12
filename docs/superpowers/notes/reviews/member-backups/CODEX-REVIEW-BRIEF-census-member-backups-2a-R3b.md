# Census re-confirmation: member-backups-2a after two residual P2 fixes

Repo carlos/platform, branch `member-backups-2a`, commit 52ed2b9a32d61e23159110fd17fb0b8728ab754b.
Round 3 (`CODEX-FINDINGS-census-member-backups-2a-R3.md`, READY) approved the
card at bee2b497 (seal ecd4ad1e). Since then 26e0ed44 fixed two residual
P2s and 5ef39d64 re-proposed (seal b130b2d6): `lease.CheckDBContext` now
marks damage only for integrity_check != ok, no tables, or SQLite's own
corrupt/not-a-database errors (open and I/O errors come back unmarked);
the drill classifies only marked damage or LTX checksum/format errors as
failed; scratch cleanup moved before the empty-fleet returns. One claim was
added (`lease.CheckDBContext`) and `hibernateRun.run`'s updated.

Confirm only `git diff bee2b497..52ed2b9a32d61e23159110fd17fb0b8728ab754b` (code, card, overlay, claims, chain):
same rejection rules (AGENTS.md "The census: the reviewer decides", ls284).
Verdict per changed unit, then exactly one: READY or NOT READY. Do not
edit files, spawn other models, or run full suites; leave GOCACHE unset.
