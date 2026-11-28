# Plan review brief, round 1: S3 polling part 3

Review `docs/superpowers/plans/2026-11-27-s3-polling-3.md` against its spec
`docs/superpowers/specs/2026-11-27-s3-polling-3-design.md` (rev 5, S2-S4 only)
on branch `s3-polling-3`. Read-only. Cite file:line.

Check: every spec requirement has a task; each task's interfaces and tests
match the code on this branch (names, packages, import cycles such as
internal/release importing internal/s3meter via s3compat); the smithy
middleware placement counts every attempt and keeps the Hetzner quirk; the
relay port (part 2 commits 6b1522ab, 06dd3fb1, f9c1e72d, e3a59e52, 5acbc3f3
on origin/s3-polling-336-2) is fully covered including owned environments
and relayenv.go/ownership.go inline publishers; the metrics ETag sweep keeps
today's freshness; anything a task needs that no task provides.

P1 (wrong or unsafe), P2 (will cause rework), P3 (minor). End with ACCEPT
or NOT READY. Max three rounds for this plan.
