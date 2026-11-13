Reviewed `fd950fe37504f5623a9659acef0740e1838486ae`. No files changed, tests run, or AWS calls made.

1. **P1 — Task 6: recovery explicitly bypasses the activation guard.**  
   [Plan:200–206](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/plans/2026-11-12-edge-proxy-protocol.md:200) requires recovery to restore a featureless binary on an armed box. This contradicts [spec §7.3:239](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:239). The prerequisite order checks the running and bootstrap binaries; it does not establish that every recovery candidate supports PPv2. `carlos.prev` is retained or refreshed according to recorded installation state, not simply “the binary that last booted” ([systemapply.go:985](/home/paulca/amadan.net/carlos/platform-ppv2/internal/host/systemapply.go:985)).
   
   **Failure:** the setup expressly required by `TestRecoveryProceedsWithError` activates an incompatible edge while PPv2 remains enabled. Recovery can also execute `.prev` before reaching the new Go guard ([recovery unit:51](/home/paulca/amadan.net/carlos/platform-ppv2/internal/host/units/carlos-system-recover.service:51)).  
   **Fix:** enforce the feature requirement on recovery and its executable-selection path; replace the permissive test with a refusal test preserving the current binary and recovery journal.  
   **Invariant / fault family:** the PPv2 activation floor applies to every activation path.

2. **P1 — Task 8: the proposed records cannot establish the required convergence gate.**  
   [Plan:246–250](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/plans/2026-11-12-edge-proxy-protocol.md:246) requires a previous record under the current port, but the specified sequence crosses ports: A80 → A443 → B80 → B443. Each probe writes a result for one address; no step combines both addresses, target counters and health observations into the authoritative record. The plan also omits the continuous target-health checks and zero-error counter requirements in [spec:198–205](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:198).
   
   The proposed live collector reads `journalctl -u carlos-agent`, while the agent actually runs in [carlos-edge.service:29](/home/paulca/amadan.net/carlos/platform-ppv2/internal/host/units/carlos-edge.service:29). Task 5 defines no `carlos system edge status` verb either.
   
   **Failure:** forward steps either cannot find their evidence or accept an incomplete record without proving the preceding step converged.  
   **Fix:** define the four-step predecessor mapping, the initial-step rule, and one record assembler bound to the NLB, port and apply. Require both address probes, fresh target counter baselines, all specified counter checks, and health polling every ten seconds. Collect from the actual service and start convergence after applying.  
   **Invariant / fault family:** each forward transition requires complete evidence from the immediately preceding transition.

3. **P1 — Task 7: the default-state assertion uses the wrong provider type.**  
   [Plan:230](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/plans/2026-11-12-edge-proxy-protocol.md:230) specifies `preserve_client_ip == true`. The resource exposes this attribute as a string; the existing assertion correctly uses `"true"` ([group_ingress.tftest.hcl:79](/home/paulca/amadan.net/carlos/platform-ppv2/infra/modules/region-host/ingress/tests/group_ingress.tftest.hcl:79)). The provider also identifies its attribute type as string: [https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/main/internal/service/elbv2/target_group.go](https://raw.githubusercontent.com/hashicorp/terraform-provider-aws/main/internal/service/elbv2/target_group.go).
   
   **Failure:** the prescribed new test fails on valid default infrastructure.  
   **Fix:** compare against `"true"` or explicitly convert with `tobool`; retain boolean comparisons for `proxy_protocol_v2`. The planned group precondition already handles these differing types correctly.  
   **Invariant / fault family:** assertions must match provider attribute types.

4. **P1 — Tasks 3–7: required census and command-projection updates are absent.**  
   The tasks change fingerprinted root-binary sources and infrastructure without scheduling a census proposal and approval. [TestPlan14RootReadCensus:700](/home/paulca/amadan.net/carlos/platform-ppv2/internal/provision/plan14_root_reads_test.go:700) rejects that drift. Tasks 5 and 6 also add commands without updating the CLI projection or parity rows: [TestCLIProjection:42](/home/paulca/amadan.net/carlos/platform-ppv2/cli_projection_test.go:42) and [TestParityCLIPaths:66](/home/paulca/amadan.net/carlos/platform-ppv2/internal/parity/repo_test.go:66) enforce those updates.
   
   **Failure:** implementing the listed files and tests leaves CI red.  
   **Fix:** include census claims, proposal and independent approval before landing; include command registration, parity rows, regenerated projection/documentation and applicable CLI documentation with the command changes.  
   **Invariant / fault family:** implementation tasks must include the repository’s enforced integration artifacts.

5. **P2 — Task 6: the rollback refusal is placed after disruptive work.**  
   [Plan:200](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/plans/2026-11-12-edge-proxy-protocol.md:200) checks the restore copy before rename. That copy is created only after ingress draining and quiescing ([systemapply.go:2157–2177](/home/paulca/amadan.net/carlos/platform-ppv2/internal/host/systemapply.go:2157)). Operator rollback also writes its journal before calling `restoreFiles` ([group_maintenance_prepare.go:333–341](/home/paulca/amadan.net/carlos/platform-ppv2/internal/host/group_maintenance_prepare.go:333)).
   
   **Failure:** refusing an unsupported rollback can already have withdrawn serving traffic and left a recovery transaction.  
   **Fix:** check the candidate before starting the rollback transaction or draining; retain any necessary final verification at activation. Test that refusal performs neither operation.  
   **Invariant / fault family:** an unsupported activation is refused before disrupting the running installation.

6. **P2 — Task 6: the feature-discovery interface differs from the approved spec.**  
   [Plan:198–199](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/plans/2026-11-12-edge-proxy-protocol.md:198) introduces `version features`, whereas [spec:239](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:239) requires `version --json` with a `features` list.
   
   **Failure:** the prescribed machine-readable feature query remains unsupported.  
   **Fix:** implement and consume the specified JSON interface, preserving bare `version` output.  
   **Invariant / fault family:** implementation follows the approved capability-discovery contract.

7. **P2 — Tasks 2 and 4: the mandatory race witnesses are incomplete.**  
   [Plan:101–102](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/plans/2026-11-12-edge-proxy-protocol.md:101) asserts parse states only. Test (a) does not require synchronization proving parsing began before the barrier rose; both tests omit the required health-only HTTP outcome. [Spec:296](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/specs/2026-11-12-edge-proxy-protocol-design.md:296) explicitly requires that outcome.
   
   **Failure:** test (a) can pass by starting resolution after the barrier, without exercising the pending-parser race.  
   **Fix:** synchronize on a parser blocked mid-header before raising the barrier, then complete it. For both schedules, verify health succeeds and application traffic is refused through the production handler stack.  
   **Invariant / fault family:** containment covers pending and later trusted connections through dispatch.

8. **P2 — Task 8: the executable input contract needs completing.**  
   [Plan:243–250](/home/paulca/amadan.net/carlos/platform-ppv2/docs/superpowers/plans/2026-11-12-edge-proxy-protocol.md:243) supplies a TG ARN but leaves the OpenTofu resource-address lookup and desired configuration preparation unspecified. The probe also has no explicit expected client address, although the spec requires the echo to equal the probe’s address.
   
   **Failure:** an implementer must invent root-specific configuration handling and may treat a consistently wrong echoed address as success.  
   **Fix:** specify resource discovery and verification against state, how the requested change reaches root configuration, and an expected-client-address input or verified discovery method.  
   **Invariant / fault family:** tooling inputs must identify both the intended mutation and its expected observable result.

NOT READY (P1s listed).