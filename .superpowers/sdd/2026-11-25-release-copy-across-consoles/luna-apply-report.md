# Luna apply report

Applied verbatim: rows 1-14 and 16. Skipped: 15 (stale), 17 (no-op).
- 1,2 release_pull.go:40-41 (call site drops len(m.Artifacts); m now unused, assignment is `_`)
- 3,4,5 ship_from_release.go:33,39,155
- 6,7,8 internal/console/apiship_expect.go:44,48,51 (row 8 call site passes key, e.Size, rootfsSize)
- 9,10,11 internal/console/apiship_expect.go:76,78,80 (successor lines; helpers moved code)
- 12 parity/parity.tsv:41, make parity-doc regenerated docs/parity.md
- 13,14,16 docs/site/cli.md:309,312,1072 (curly apostrophes in prose only)
Tests updated: release_pull_test.go, release_copy_e2e_test.go, internal/console/apiship_expect_test.go.
Results: go vet ok; console TestAPIShip|TestAPIRelease ok; root targeted tests ok; docsite, parity ok; code-health PASS (below-record notes only); darwin and windows builds ok.
