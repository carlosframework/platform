Reviewed spec rev 2 at `93ac6cdecefea3c74d060f0949b3f3bfb3230b04` against code base `5394c7f9`. This is round 1.

1. **P1 — §5.3 exposes a plaintext-derived secret hash; §4.6 makes the same confidentiality mistake for audit versions.**

   The proposed `rendered` field contains `renderedIdentity`, which is an unkeyed SHA-256 of the decrypted environment file. `RenderEnv` decrypts secrets and produces deterministic, sorted `KEY=value` lines. An observer who knows the other values can enumerate guesses for one secret without its private key. I confirmed this with a synthetic four-digit PIN.

   Evidence: [spec:481](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:481), [claimsync.go:26](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/appconfig/claimsync.go:26), [materialize.go:54](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/appconfig/materialize.go:54).

   Separately, [spec:323](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:323) says an audited version necessarily includes envelopes. Plain-only manifests contain none: their versions permit guessing unknown plain values from audit rows, despite §4.3 restricting their digests to readers allowed those values.

   **Fix:** keep plaintext-derived render hashes out of public delivery responses and ordinary receipts, including nested history and move fields. Use an opaque delivery identifier or an appropriately keyed construction where an externally visible identity is needed. Omit content hashes from audit rows unless their confidentiality is explicitly protected.
   
   **Fault family:** secret confidentiality across telemetry and audit boundaries.

2. **P1 — §§4.4/5.5/5.6 can report delivery when the process receives an overriding value.**

   The three bucket layers are not the complete process environment. Exec launches merge `<host>.env` **over** `<host>.config.env`, then apply agent-owned variables. For example, stored `AGENT_TEAM=new` can be rendered correctly and followed by a successful restart, while `<host>.env` supplies `AGENT_TEAM=old`. Every proposed delivery check passes, but the process receives `old`.

   Evidence: [spec:560](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:560), [backend_exec.go:2995](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/backend_exec.go:2995), [backend_exec.go:3039](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/activator/backend_exec.go:3039).

   **Fix:** describe Plan 1’s effective view as the stored-layer merge. For Plan 2, capture launch-time shadowing through the actual environment-composition path; report overridden keys and withhold the claim that the process has those stored values. `LaunchLayers` already identifies relevant shadowing.
   
   **Fault family:** delivered-file evidence versus actual process configuration.

3. **P1 — §4.5’s `applyAt` change does not protect team-owned writes.**

   Team PUTs call `teamApplyEnvironment` → `ApplyEnvironmentOwned`, which performs its own read and CAS without calling `applyAt`. A door-level comparison can see version A, a concurrent writer can produce B, and the owned writer can then read B and successfully write against B’s etag. Adding the expected version only to `applyAt` leaves that request succeeding despite its A precondition.

   Evidence: [spec:286](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:286), [apiconfig.go:875](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/console/apiconfig.go:875), [owned.go:123](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/appconfig/owned.go:123).

   **Fix:** carry the expected version through both write paths. Ownership, version comparison, mutation and receipt construction must use the same read whose etag guards the write. Preserve ownership refusals before exposing a version. Explicitly account for the additional credential-minting writes on owned-environment creation.
   
   **Fault family:** conditional-write atomicity and scoped ownership.

4. **P1 — §§5.2–5.5 do not define how blocked acknowledgements escape the rollout delivery gate safely.**

   Today every scheduler-managed acknowledgement passes through `DeferAck`. When revision B has been rendered but A is still active, that function holds the acknowledgement until B activates. If a later pass reports `blocked`, sending that record through the existing callback also holds it—potentially indefinitely if activation fails. Writing it directly instead bypasses the ordered writer and permits an older queued success to overwrite it.

   Evidence: [spec:461](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:461), [host/rollout.go:476](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/host/rollout.go:476), [rollout/config.go:44](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/rollout/config.go:44), [rollout/manager.go:1264](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/rollout/manager.go:1264).

   **Fix:** specify state-aware acknowledgement sequencing. Publish refusals immediately through the same ordered writer, supersede obsolete deferred records, and gate only delivery-success records on activation. Test a pending activation followed by a refusal and delayed acknowledgement completion.
   
   **Fault family:** acknowledgement ordering and truthful refusal visibility.

5. **P1 — §5.5’s blanket asleep rule conflicts with named-unit restart recovery.**

   The spec says both unit shapes need no restart when inactive and may report `delivered (asleep)`. The stamped-unit path deliberately uses `systemctl restart`, including for inactive units: a previous failed restart can leave the unit inactive while its pending marker still requires recovery. Applying the proposed rule can turn that failure into a settled delivery without starting the service.

   Evidence: [spec:572](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:572), [unitsync.go:61](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/appconfig/unitsync.go:61), [unitops.go:198](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/host/unitops.go:198).

   **Fix:** distinguish intentional sleep from an inactive unit with an outstanding restart obligation. Preserve the stamped path’s pending-marker and restart semantics; inactivity alone must not establish successful delivery.
   
   **Fault family:** restart obligations surviving failed delivery.

6. **P2 — §§5.3/5.6 describe `last_delivered` as current process state without current evidence.**

   A historical success does not establish what is running after a failure. A restart can stop A and fail to start B, leaving nothing running. Alternatively, a later automatic start can consume B while the stored history still names A. Nevertheless, the spec promises to describe “what the process is still running.”

   Evidence: [spec:483](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:483), [spec:621](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:621), [unitsync.go:459](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/appconfig/unitsync.go:459).

   **Fix:** label this as the last *confirmed* delivery, with its original process and time. Claim current configuration only with current process evidence. Relay fallback must preserve that distinction.
   
   **Fault family:** historical evidence versus current state.

7. **P2 — §5.6 has no source for the latest stored write’s age.**

   The pending/stale distinction requires a timestamp belonging to the exact stored version. `Store.Get` returns only bytes and etag; S3’s implementation discards object metadata. The generation timestamp is app-wide, covers all environments, and can change on a sync request without a config write. Using it would let unrelated activity continually refresh an old mismatch.

   Evidence: [spec:619](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:619), [release/store.go:50](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/release/store.go:50), [generation.go:28](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/appconfig/generation.go:28).

   **Fix:** define version-associated modification metadata for both stores, including deletion, or explicitly define the grace period from a durable first observation of that mismatch.
   
   **Fault family:** freshness measurement.

8. **P2 — §4.7 leaves conflicting or partially present new keys unhandled.**

   Suppose the preserved keys remain unchanged, but another writer sets one requested new key to a different value. None of step 4’s branches applies: the new keys neither all match nor are all absent, and no preserved key differs.

   Evidence: [spec:337](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:337).

   **Fix:** add an explicit conflict branch covering partial presence, differing digests and differing kinds. Stop without rebasing or overwriting those keys.
   
   **Fault family:** complete retry decision procedure.

9. **P2 — §5.8 incorrectly treats the prior acknowledgement as exclusively root-authored.**

   Fleet credentials can write anywhere under their fleet prefix, including another box’s proposed acknowledgement key. A fixed JSON struct does not establish provenance. Also, the prior record is used for `last_delivered`, not solely for deduplication as the census paragraph claims.

   Evidence: [spec:670](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/docs/superpowers/specs/2026-11-02-config-receipts-design.md:670), [storedoor.go:644](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-config-receipts-522/internal/edge/storedoor.go:644).

   **Fix:** document the acknowledgement as agent-writable telemetry, validate its scope and fields, and prohibit using it to select privileged targets or bypass delivery checks. Do not promote carried history into independently verified process evidence.
   
   **Fault family:** provenance of root-consumed telemetry.

I accept the existing **Operate/Admin** gate rather than requiring Admin-only, provided the new doors exclude team credentials and enforce the specified account/app/host checks. The raw-byte version scheme and stored-layer merge rules are sound in principle. Plan 1’s census characterization is reasonable; Plan 2’s provenance rationale needs the correction above. Reading systemd properties for an already-authorized unit does not itself justify expanding unit authority.

No files were changed or repository test suites run. Amadan access was blocked by the sandbox, so I could not independently verify completeness against discussions #522 and oficina/home #103.

**NOT READY**