# Astra review, egress names (#1732), round 4

Reviewer: Astra (codex exec -m gpt-6-astra, effort high, read-only), brief CODEX-REVIEW-BRIEF-egress-names-1732-R4.md, range 061e193da..aa6bc43ec. Round 4 approved by Paul ("1732 round 4", 2026-12-13). Final answer verbatim below.

Round 3’s P1 — **resolved**.

No new findings in `061e193da6834971c8d2e59bb88dfb4ebac02ea2..aa6bc43ecf6d590cb14c8937c8faa35db65ab1d1`.

- **Retention and cap:** [cache.go:244](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache.go:244) now preserves existing held addresses through `keptHeld`, removing only current refusals. Incomplete answers use the same helper and add only within the cap. `Seed` and complete answers establish the cap; `failLocked` leaves addresses unchanged.
- **Host rewrite:** [egress_names.go:284](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/host/egress_names.go:284) preserves unresolved tokens and serializes resolved cache addresses unchanged. The repaired sequence cannot supply nine addresses for root to truncate.
- **Guard:** [cache_test.go:499](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/egressname/cache_test.go:499) checks both all-refused variants followed by an incomplete answer containing the displaced address. It asserts the exact eight retained addresses, the cap, unchanged status and reported failure. By source inspection, round 3’s code fails at the first all-refused step by restoring nine addresses.

**Census — APPROVE** the re-pinned `internal/egressname` envelope at [overlay:38](/home/paulca/amadan.net/carlos/egress-dns-1732/internal/provision/testdata/plan14-root-reads-egress-dns-1732.tsv:38). The change filters agent memory; it adds no root reads or authority and weakens no validation. Earlier unit and envelope verdicts carry forward.

Focused tests could not run: the sandbox blocked Go’s work directory, and the escalation request was rejected with “approval request failed.” Validation is source-based; `git diff --check` passed. Concurrent uncommitted changes are outside this verdict.

**READY**