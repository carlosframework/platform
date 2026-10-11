# Astra round 4 brief: instance key provision, rev 3.1 (confirming)

**Review:** `docs/superpowers/plans/2026-10-10-instance-key-provision.md`, rev 3.1 (0317f5d1). It answers your round 3 (`CODEX-PLAN-INSTANCE-KEY-R3.md`):

- **P2, replica exclusion (ruling 25, Task 3b).** Every replica launch strips `CARLOS_INSTANCE_KEY` from its composed env. An app that adopted rastrillo's helper and has no key of its own then refuses to start as a replica (`ErrNoInstanceKey`) until the follow-up delivers the home's key. Apps that use their own key are unaffected.
- **P3, dependency order.** O7 now ships before O6.

**Judge:**
1. Are both findings closed?
2. Is refusing to start safe and honest as the replica behaviour, or does it introduce an availability regression the plan must gate? For example, it could forbid adopting the helper on apps that have replicas until the follow-up.
3. Is anything new introduced?

Give findings as P1/P2/P3 with file:line, then a verdict: ready to build, or not.
