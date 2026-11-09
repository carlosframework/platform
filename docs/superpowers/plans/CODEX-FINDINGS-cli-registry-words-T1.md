Reviewed `fb0bba0d^..fb0bba0d`, round 1 of 3. No P1 findings.

1. **P2 — `consumed` loses the spelling actually supplied.**  
   **Evidence:** [dispatch.go:34](internal/clireg/dispatch.go:34) and line 42 append `c.Name` instead of `args[0]`.  
   **Failure scenario:** With branch `system` aliased as `sys`, `sys unknown` reaches the fallback with `consumed=["system"]`. An aliased transparent word is likewise rewritten. A2 promises the words dropped; only `Invocation.Path` is explicitly canonical. A fallback cannot recover the original spelling.  
   **Fix:** Append `args[0]` to `consumed` before advancing. Add fallback tests for branch and transparent aliases; existing alias tests only reach leaves.  
   **Fault family:** Preservation of dispatch input.

2. **P2 — Validation permits ambiguous command identities.**  
   **Evidence:** [validate.go:97](internal/clireg/validate.go:97) checks only empty names; line 102 skips empty aliases. [clireg.go:127](internal/clireg/clireg.go:127) joins names without checking uniqueness.  
   **Failure scenario:** A root leaf named `"apps list"` and a branch `apps` containing leaf `list` both pass validation and produce the same projected ID, despite dispatching different argv shapes. Separately, two siblings with alias `""` pass validation even though both match an empty argument, violating A8’s duplicate-alias rule.  
   **Fix:** Reject whitespace in command names and aliases, and reject empty aliases. Preserve the unnamed `DefaultLeaf` exception and valid flag-like aliases such as `--help`. Add negative fixtures for both cases.  
   **Fault family:** Unique command identity and projection coverage.

3. **P2 — Transparent nodes bypass the internal-audience rule.**  
   **Evidence:** [validate.go:28](internal/clireg/validate.go:28) returns before the audience check at line 34.  
   **Failure scenario:** `{Name: "router", Transparent: true, Audience: Internal}` passes validation, although A8 refuses internal audience on a word without the `__` prefix. The existing negative fixture covers only an ordinary leaf.  
   **Fix:** Apply the audience check before the transparent-node return and add this negative fixture.  
   **Fault family:** Audience declaration validation.

The stricter fallback requirement is correct: any case excluded by `DefaultOn` needs a fallback when no child matches. It accommodates the audited dispatchers, including `config destinations`.

Targeted tests and `go vet` could not start because the read-only sandbox prevented Go build-directory writes; these were infrastructure failures, not test failures. `git diff --check` passed. No files changed.

READY AFTER FIXES (no P1)