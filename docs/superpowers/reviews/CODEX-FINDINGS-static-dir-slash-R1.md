Reviewed `origin/main...cba536da6d3c0b25ddaf7d7c6e62aeb14cfbcabe`, round 1.

**P1 — Redirect rules: splat and placeholder rules create a loop.**

With `about/index.html` and `_redirects` containing `/about/* /about 301!`:

- `/about/` redirects to `/about`.
- `/about` skips the rule’s self-redirect, then the new branch redirects to `./about/`.
- Following redirects never reaches the page.

Verified with direct `serveTree` calls. The same failure occurs with `/:slug /:slug 301!` and a host-specific splat rule.

Evidence: `internal/edge/static.go:539–555` uses `names` to suppress the automatic redirect, but `internal/edge/redirects.go:429–434` excludes splats and placeholders. The self-redirect skip is at `internal/edge/redirects.go:404–405`.

Concrete fix: add a separate check for slash canonicalization that recognizes matching forced rules, including splats and placeholders, when their self-redirect is skipped. Keep the probe guard’s narrower `names` semantics unchanged. Add regression tests for these cases.

Fault family: **automatic canonicalization must not introduce cycles with existing site redirects.**

No P2 or P3 findings.

The content-type test still checks that identical bytes with different representation types receive different validators. Cache admission excludes 301s; password and protection checks remain before the new response; analytics requires GET/200.

Validation: direct handler checks passed. Existing HTTP tests were blocked by the sandbox refusing a loopback listener. No tracked files were edited; the temporary test file was removed.

Census verdicts:

- **Approve — `staticSite.serveTree`:** unchanged filesystem reads and containment; no added root authority or weakened protection check.
- **Approve — `internal/edge` envelope:** the changed production function preserves its recorded read boundary. The redirect correctness defect above independently blocks merge.

**NOT READY**