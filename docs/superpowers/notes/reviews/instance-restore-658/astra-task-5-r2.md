Task 5 review, round 2 of 3, scoped to `f2dbba60..55229427ea209bac47033d8bdf19436450a3a265` and the three round 1 findings. Checked against the plan's admission table and the controller's recorded rulings. Round 1 found one P1 and two P2s; all three are resolved. No new P1, P2 or P3 findings in the fix diff.

1. **P1 — Corrupt current record: RESOLVED.**

   `internal/console/restore_proof.go:175-179` now maps both `LifetimeCorrupt` and `LifetimeUnreadable` to R1/503 before duplicate detection or eligibility. The judge reports malformed bodies and key/body identity mismatches as corrupt (`internal/provision/lifetime_judge.go:67-72`) and preserves that result (`internal/provision/lifetime_judge.go:87-88`). Tests cover malformed JSON and mismatched account, app and host at `internal/console/restore_proof_test.go:340-349`. `TestRestoreProofCorruptRecordPrecedence` pairs corruption with every later refusal row at `internal/console/restore_proof_test.go:534-542`. Refusal assertions reject any body, region or retirement payload at `internal/console/restore_proof_test.go:266-267`.

   Fault family: **fail-closed source reads / admission row 1**.

2. **P2 — Explicit home region on a non-home console: RESOLVED.**

   `RegionSpecified` preserves request presence separately from the normalized region (`internal/console/restore_proof.go:66-75`). The comparison at `internal/console/restore_proof.go:233-236` now rejects an explicitly named home region when this console's region differs, including when normalization produces an empty string. It also retains the previous check for nonempty region values. `TestRestoreProofNonHomeConsole` verifies omitted region and explicit `uk` are eligible, while explicit home `ie` receives R5 on the `uk` console (`internal/console/restore_proof_test.go:549-568`).

   Fault family: **explicit region selection / admission row 11**.

3. **P2 — Undecodable retained body: RESOLVED.**

   `retiredBody` now propagates `DecodeRecord` errors separately from eligibility refusals (`internal/console/restore_proof.go:325-327`), and its caller maps them to R1/503 (`internal/console/restore_proof.go:219-224`). Missing retirement and missing body remain R8 (`internal/console/restore_proof.go:314-323`). Separate tests assert malformed body → R1, absent retirement → R8, and absent body → R8 (`internal/console/restore_proof_test.go:418-426`).

   Fault family: **fail-closed source reads / admission row 1**.

The remaining read paths were traced for swallowed errors: mark and slot (`internal/console/restore_proof.go:152-158`), pending count (`:166-168`), history mode (`:187-189`), lineage (`:201-203`), newest retirement (`:215-217`), and staging (`:240-242`). Each propagates read errors to R1. The store accessors propagate query, scan and iteration errors (`internal/console/lifetimes_store.go:174-192`, `:303-318`, `:402-409`); malformed slots and history modes also propagate errors. No additional swallowed failure or decode error was found in the scoped changes.

Out of scope: Task 6 must carry `RegionSpecified` from the raw request through both proof calls, as the fix report states. This task has no production callers yet; this review does not certify that future wiring.

Verification: `nice go test ./internal/console -run 'TestRestoreProof' -count=1` passed in 67.610 s with the default GOCACHE. `git diff --check f2dbba60..55229427` passed. No full suites, implementation edits or subagents. This round has no P1, so the review stops under stopping rule 1.

READY
