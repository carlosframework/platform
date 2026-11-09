1. **P1 — Mux aliases bypass the security scanners.** Spec B2/B5; Task 2, scanner rewrite.

   At [svcroutes_test.go:1175](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/svcroutes_test.go:1175), `registrarViolations` checks `Handle` and `HandleFunc` only when `isMuxRegistration` recognizes a receiver field named `mux`. Consequently, this addition to `NewServer` escapes the check:

   ```go
   mux := s.mux
   mux.HandleFunc("GET /api/cli/unlisted", s.handleHome)
   ```

   The old registrar test rejected this call regardless of receiver spelling. The old `scanCLISource` also rejected its literal `/api/cli/` pattern. The new scanner reads only declarations, so neither check detects it.

   The equality test does not compensate: [routedecls_test.go:136](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/routedecls_test.go:136) reads `claimEntries`, which direct mux registrations never populate. An undeclared API route can therefore bypass the registration wrappers and remain invisible to both security scanning and equality checks.

   **Fix:** Restore rejection of all `Handle`/`HandleFunc` registrations outside `registerRoute`, without requiring the receiver spelling `*.mux`. Add an alias-registration negative fixture exercising `registrarViolations`.

   **Fault family:** Registration completeness—the scanners and runtime inventory must account for every served route.

No P2 or P3 findings.

Static comparison confirmed all 420 routes retain their patterns, handlers, wrappers, role sets, scope targets, refusal hooks, and configuration gates. Handler bodies are unchanged; `sourceAdmission`, team-role panics, and initialization ordering are preserved. The census changes only relocate the three registration units. I also checked the equality fixtures and mutation checks 1, 6, 8, 9, and 10 against their test code.

Targeted Go tests could not start: the read-only sandbox prevented creation of Go’s work directory. No files were edited.

**NOT READY**