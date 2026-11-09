Round-1 P1: **partly resolved**. The alias and method-value cases are now rejected at [svcroutes_test.go:1178](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/svcroutes_test.go:1178), but registration completeness still has a bypass.

1. **P1 — An external mounting helper can register unseen routes.** Spec B2/B5; Task 2.

   `registrarViolations` checks selector names against four registration helpers and `Handle`/`HandleFunc`. It does not prevent passing the mux to another package. The source walk covers only `internal/console` ([svcroutes_test.go:914](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/svcroutes_test.go:914)).

   For example, importing the existing `internal/instanceupdates` package and adding this to `NewServer` escapes those checks:

   ```go
   instanceupdates.Mount(s.mux, "probe",
       func() (string, error) { return "probe", nil },
       func(string) (instanceupdates.Report, error) {
           return instanceupdates.Report{}, nil
       },
   )
   ```

   `Mount` registers `GET /updates` directly through `mux.HandleFunc` at [control.go:36](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/instanceupdates/control.go:36). That route never passes through `registerRoute`, receives no `claimEntries` entry, and has no declaration for the security scanners to inspect. The equality test also misses it because its runtime inventory comes exclusively from `claimEntries` ([routedecls_test.go:136](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/console/routedecls_test.go:136)).

   **Concrete fix:** Enforce a boundary around raw mux access: permit only the reviewed initialization, serving wrapper, and registrar uses; reject aliases, escapes to other functions, and replacements. Add an external-mount negative fixture exercising that enforcement.

   **Fault family:** Registration completeness. Every served route must pass through the registrar and appear in the scanned inventory. This is a remaining bypass, not new production behavior introduced by `acfe4a88`.

No additional P1/P2 breakage found in the fix commit.

**Census re-pin: approved.** [parity_guard_census_test.go:23](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-parity-guard/internal/provision/parity_guard_census_test.go:23) replaces the three relocated registration units with `var routeDecls`, preserving the `key-site` classification and `lit:instances,lit:sidecars` coverage. No record-write site is added or dropped.

This is the second round finding the same fault family. AGENTS.md stopping rule 2 applies: before another fix, choose an up-front refusal of mux escapes, cut the completeness guarantee, or enforce one mux-access boundary with a guard test. I recommend the last option.

Verification was static. The targeted registrar tests could not start because the read-only sandbox prevented Go from creating its work directory. No files were edited.

**NOT READY**