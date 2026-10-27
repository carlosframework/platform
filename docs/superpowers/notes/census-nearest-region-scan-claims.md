# CLAIMS for the root-read census, branch nearest-region-scan (amadan #437, #438; nearest-region never-reuse Task 11).
# Format (AGENTS.md "The census"): <file>:<unit><TAB><what changed>. Lines starting with # are ignored.
# Base: 0a32ce38 (origin/main). No root-read unit changed, so there are no unit claims.
# The internal/layout envelope is re-pinned for one change: HostsFromBoxListing (internal/layout/hostsused.go),
# a pure mapping with no I/O, now skips instances/_probe and .instances/_probe (instancectl.ProbeDirName, the
# readiness probe's own directory, made at bootstrap) with anything below them, by exact name, instead of
# reporting them unmapped. Its only caller is console hosts-used activate (cmd/console, out of scope); root
# never calls it. No read added.
