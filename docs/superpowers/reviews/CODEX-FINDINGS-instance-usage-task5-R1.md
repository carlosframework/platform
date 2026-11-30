No P1 findings. Three P2 findings:

1. **P2 — The usage route incorrectly refuses linked apps.**  
   [linkedpolicy.go:196](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/linkedpolicy.go:196) assigns `linkedRefuse`, so an authorized request for a linked app receives 409 before reaching the handler. Spec §8 reads this console’s own count objects; it neither reads nor manages the remote instances. Use `linkedAllow` and add an explicit linked-app admission test. The current policy-driven route walk accepts the incorrect classification.  
   **Fault family:** Local usage reads incorrectly restricted by remote app ownership.

2. **P2 — Rotation bypasses the usage switch.**  
   Both [apiservices.go:781](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/apiservices.go:781) and [svcpage.go:505](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/svcpage.go:505) call `RotateServicePrincipal` without checking `usageMintRefusal`. The [store update at svcprincipal.go:636](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/svcprincipal.go:636) checks neither the role’s app requirement nor the switch. Mint a usage credential with the switch on, restart with it off, and either owner-facing rotation door still returns a fresh secret. This misses brief item 2’s rotation requirement; the usage route itself remains closed. Check the stored credential’s role and app before rotation, with browser refusals before fresh authentication. Add tests for both rotation doors that verify refusal leaves the original secret unchanged.  
   **Fault family:** Usage credential issuance bypasses switch enforcement.

3. **P2 — CLI help does not list the new role.**  
   The role help at [services.go:173](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/services.go:173), usage error at line 184, and top-level services help at line 37 omit `usage`. Although parsing and `roleNames()` recognize it, users following the advertised role list cannot discover the credential intended for this feature. Spec §9 explicitly requires the CLI to list it. Generate these lists from `roleNames()` and test the rendered help.  
   **Fault family:** CLI role discovery diverges from the accepted catalogue.

Targeted tests could not start: Go attempted to update `go.mod`, which the read-only workspace refused. These findings are based on source inspection; no files were changed.

**READY AFTER FIXES**