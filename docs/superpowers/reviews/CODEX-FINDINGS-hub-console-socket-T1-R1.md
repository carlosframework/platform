No P1 findings. One P2:

- **P2 — Task 1: the guard validates only the first directory in a list.** At [runtimedir_guard_test.go:242](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/caps/runtimedir_guard_test.go:242), `strings.HasPrefix(s.value, "carlos-")` checks the entire assignment. `RuntimeDirectory` is list-valued, as [render.go:169](/Users/paulcampbell/github.com/carlosframework/platform-console-addr/internal/caps/render.go:169) already documents. Changing an allowlisted writer’s existing assignment to `RuntimeDirectory=carlos-runsc evil` preserves its site count and passes the prefix check while assigning an unreserved directory.
  
  **Fix:** Require a single literal directory under `carlos-`, or validate every directory in the assignment; add a mixed-list fixture. **Fault family:** guard coverage of the platform runtime-directory namespace. This is a missing regression check; the current allowlisted writers use reserved names.

Other checks:

- Ship, adopt, converge, and service rendering reach `ValidCapabilities`. Its only behavioral change is rejecting `carlos-*`; `scanClaims` is unchanged.
- `RuntimeDirClaimant` propagates encountered non-absence read errors as claimed. It scans generated **service** drop-ins, matching Task 1’s scope—not all configuration systemd applies. Socket drop-ins and operator-named drop-ins are excluded; it does not establish general systemd-wide exclusivity.
- The scanner handles the specified literal concatenations, property maps, and site counts. Its named-constant/runtime-assembly limitation is documented.

The focused test command could not start because the read-only sandbox denied Go’s temporary build directory. No files were edited and no full suites were run.

**READY AFTER FIXES**