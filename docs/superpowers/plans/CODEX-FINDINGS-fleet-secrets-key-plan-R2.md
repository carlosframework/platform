- R1 #1: resolved — append-only fingerprints preserve exclusion after failed replacement.
- R1 #2: resolved — entry-point ownership avoids reacquiring the account lock.
- R1 #3: resolved — replacement uses a separate “any sealed values” query.
- R1 #4: resolved — public-key encoding and context-based selection are specified.
- R1 #5: resolved — remote sentinel encoding is included.
- R1 #6: partly resolved — identity-based calls are covered; sealer constructions remain incomplete.
- R1 #7: resolved — CLI stale counts and their repair test are specified.
- R1 #8: resolved — mutations now distinguish successful rendering from refusal witnesses.

1. **P1 — Task 6: relay readiness still requires the deployment key. Invariant: fleet credential delivery uses the app’s selected key.**  
   The migration names `relayApplyConfig` and `relayApplyConfigIn` ([plan:171](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/docs/superpowers/plans/2026-10-29-fleet-secrets-key.md:171)), but omits `relayReady`, which refuses when `s.cfg.SecretsPub` is empty ([relayops.go:484](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/internal/console/relayops.go:484)). `relayEnable` calls this before reaching the migrated sealer ([relayops.go:979](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/internal/console/relayops.go:979)); rotation and owned-environment delivery also call it. Consequently, a fleet with a registered key still cannot receive relay credentials when the console has no deployment public key.  
   **Fix:** separate general relay readiness from per-app key selection; use `sealKeyFor` before each app’s mutation. Add HTTP witnesses with a registered fleet key and empty deployment key, plus a keyless-fleet refusal before mutation.

2. **P2 — Task 6, carried from R1 #6: the guard still misses sealer construction. Invariant: I1 sealing-boundary coverage.**  
   [Plan:181](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/docs/superpowers/plans/2026-10-29-fleet-secrets-key.md:181) scans calls but specifies no check for composite literals inside `internal/appconfig`. A second function there can construct a fully populated `Sealer` from an arbitrary key; its callers and subsequent `Sealer.Seal` calls pass the proposed guard. Unexported fields do not prevent that. This remains short of the requirement to inventory **every construction** ([spec:245](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/docs/superpowers/specs/2026-10-29-fleet-secrets-key-design.md:245)).  
   **Fix:** enforce construction in `NewSealer` alone, inspect typed composite literals throughout the package, and add a negative fixture for another constructor. This is the second round in the same fault family; stopping rule 2 applies.

3. **P2 — Task 4: the registration client has no session. Invariant: interface completeness.**  
   The declared free function receives only context, account, fleet and key ([plan:136](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/docs/superpowers/plans/2026-10-29-fleet-secrets-key.md:136)). `apiAcct` contains only `Seg` and `Exact` ([apimode.go:437](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/apimode.go:437)); the authenticated client belongs to `apiSession`.  
   **Fix:** declare `func (s *apiSession) setFleetSecretsKey(...)`, following the existing fleet methods, and use the CLI’s resolved session.

4. **P2 — Task 0: draft status disagrees with the prescribed gate. Invariant: validation instructions match the reused parser.**  
   [Plan:52](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/docs/superpowers/plans/2026-10-29-fleet-secrets-key.md:52) requires `draft` rows and then copies the rootfs gate expecting PASS. That gate accepts `pending`, `approved` and `struck` ([approved_rootfs_copy_test.go:155](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-fleet-secrets-key/approved_rootfs_copy_test.go:155)).  
   **Fix:** use `pending`, or explicitly specify a fleet-specific parser status list accepting `draft`.

NOT READY