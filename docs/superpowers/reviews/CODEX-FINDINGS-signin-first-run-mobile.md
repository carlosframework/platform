**P1 — The callback invariant probe still expects the old redirect.**

At [emailsignin.go:291](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/signin-first-run-mobile/internal/console/emailsignin.go:291), successful sign-in now returns `303 Location: /`. But [claim_invariant_probes_nonapp_test.go:117](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/signin-first-run-mobile/internal/console/claim_invariant_probes_nonapp_test.go:117) still requires `/a/`. Its helper returns the callback response without following the landing hop.

Consequently, `TestClaimConsoleMutationInvariant`’s callback probe will reject a successful sign-in as an “auth redirect” at [claim_invariant_probes_test.go:129](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/signin-first-run-mobile/internal/console/claim_invariant_probes_test.go:129). This is verified from the source; execution was blocked by the sandbox.

**Fix:** Update the probe to expect `/`, retain its live-session assertion, and explicitly permit this successful callback in the probe census. Changing only the expected Location is insufficient: the census currently permits `/` only for signout. Add an assertion for the subsequent landing GET.

**Invariant:** Every registered non-app mutation must have a passing probe that verifies its successful effect.

**P2:** None. **P3:** None.

Targeted console and domains tests could not start because Go could not create its build directory on the read-only filesystem. `git diff --check` passed. No files were changed.

**Census verdict — APPROVE `internal/domains` envelope** at `71c3c5532a2a6c7653e95b64712ff1b1d364990c`.

Reviewed [NextAccountID and its worker closure](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/signin-first-run-mobile/internal/domains/mint.go:141), the changed tests, and the reached parser, store implementations, reserved-ID logic, and mint caller. The change preserves manifest selection, claimed-ID handling, unreadable-manifest refusal, and create-only allocation. Reads are bounded to 16 concurrent operations and joined before return. It introduces no new root-readable paths or weaker validation.

**NOT READY**