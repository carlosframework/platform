# Post-quantum secrets envelope (CSB3), platform boxes

**Date:** 2026-12-06 · **Status:** **APPROVED in advance by Paul, 2026-12-06** ("Rev 5, approve, no review"), revision 5 (round 4's fixes applied with Astra's cut; no fifth review round, per Paul, §11.6) ·
**Branch:** `pq-secrets-envelope` from `origin/main` `7e3aa9f8f` ·
**Discussions:** [#1735](https://amadan.net/carlos/platform/-/discussion/1735) (inventory and order of work), [#1742](https://amadan.net/carlos/platform/-/discussion/1742) (stopping rule 2) ·
**Author:** Claude Opus 5.5, for Paul.

**Review history (stopping rules apply).**
- Round 1: Astra on revision 1 (`e0c3d22cb`), NOT READY: 12 P1s, 5 P2s (`CODEX-FINDINGS-pq-secrets-envelope-R1.md`). Revision 2 accepted all 17. It cut key retirement, `DBR2` and v1 conversion, and bounded the stale direct-mode CLI.
- Round 2: Astra on revision 2 (`681be55e4`), NOT READY: 11 P1s, 5 P2s (`CODEX-FINDINGS-pq-secrets-envelope-R2.md`). Six fault families had findings in both rounds. **Stopping rule 2 applied** (#1742). Their shared cause was activating per target across four box populations (platform boxes, owner fleets, managed fleets, group bootstraps), each with its own membership, key distribution and write authority.
- **Paul's ruling, 2026-12-06: cut to platform boxes.** Revision 3 writes no third fix in any recurring family. It takes rule 2's options:
  - **Cut** owner and managed fleets to a follow-up spec. This removes R2 P1-4, P1-5 and P1-6, and the fleet halves of P1-1 and P1-2.
  - **Enforce one invariant in one place:** a single bucket-readable activation record that every writer and every reader consults (R2 P1-7, P1-8, P1-2).
  - **Refuse up front:** activation is refused while membership, effective floor or bootstrap pins cannot be established (R2 P1-1, P1-10).
  - **Operator-run re-seal**, so no box gains config-write authority (R2 P1-6).
  Disposition of every round 2 finding: Appendix A; round 1's is in revision 2 (`681be55e4`).
- Round 3: Astra on revision 3 (`628f0ec91`), NOT READY: 8 P1s, 6 P2s (`CODEX-FINDINGS-pq-secrets-envelope-R3.md`), narrower and mostly mechanical. **Paul's go for revision 4 and a fourth round, 2026-12-06 (#1742)**, taking Astra's own cuts:
  - Activation becomes a **quiesced operator window**: storage-protected record, console capability floor, bounded write drain, launches drained, independent reader inventory.
  - Dormant escrow becomes **report-only**.
  - The existing precedents are reused rather than new mechanisms invented.
  Round 4 is final. If it finds a P1, the choice goes back to Paul with no fifth round. Disposition: Appendix B.
- Round 4 (final): Astra on revision 4 (`ee8af3ce0`), NOT READY: 7 P1s, 3 P2s (`CODEX-FINDINGS-pq-secrets-envelope-R4.md`).
  - All seven P1s were in the activation window. None touched the envelope, the readers, status or the re-seal, and none leaks a secret if missed: the failures are coverage, availability or a window that cannot complete.
  - **Paul's ruling, 2026-12-06 (#1742): revision 5 applies the fixes with Astra's recommended cut and is approved without a fifth round.** The cut: the operator does every privileged step (seed, secrets floor, launches, publishing), and the console only verifies. Per-task review of the security gates in the plan is the backstop (stopping rule 3).
  - Disposition: Appendix C.

## 1. The problem

The NSA advisory of 2026-12-01 asks for an "immediate transition to post-quantum cryptography" and warns that adversaries collect encrypted data now to decrypt later. Filippo Valsorda's reading (https://words.filippo.io/nsa-advisory/, 2026-12-02) is that P-256, X25519 and Ed25519 may be weaker than believed against classical attacks, and that key establishment should move first.

Every secret the platform stores sealed to a public key uses ephemeral-static ECDH P-256, HKDF-SHA256 and AES-256-GCM. The ciphertexts sit in a versioned bucket with no expiry, sealed to one long-lived key per deployment or fleet. If P-256 falls, a copy of a manifest gives up every secret in it, because the private key follows from the public one.

**Scope: the deployment's own platform boxes.** This covers apps placed on the shared platform and the keys that `CARLOS_SECRETS_KEY` protects there. Apps on owner or managed fleets keep `CSB2` sealed to their fleet key until the fleet follow-up (§8). TLS already negotiates hybrid post-quantum key exchange by default. Signatures, Keymail and symmetric seals are out of scope (§8).

### What is sealed to a public key today

| | Construction | Ciphertext lives | This spec |
|---|---|---|---|
| A | Config secrets, `CSB2` and legacy v1, `internal/appconfig/crypto.go` | config manifests, versioned, no expiry | **yes**, platform-placed apps |
| B | Box escrow (`<host>.env`, `instance.key`, `report.token`), `internal/hostfiles/sealed.go`, reuses `CSB2` | bucket, instance lifetime | **yes**, platform boxes |
| C | Move archives, data key wrapped in `CSB2` | bucket staging, length of a move | **yes**, new moves whose target is the platform |
| D | Forwarded DB reads, `DBR1` | `db-reads/`, 1 to 4 days | no: follow-up |
| E | Maintenance envelope, `CME1` | not wired | **yes**, before it is wired |
| F | Keymail, `keymail1` | third-party mailboxes | no: separate Keymail job |

## 2. The design in one paragraph

A third envelope version, `CSB3`, seals with HPKE (Go 1.26 `crypto/hpke`) using MLKEM1024-P384, from a small portable package that the box, CLI, console and browser all build. The deployment gets a second key, a KEM key, beside its P-256 key. Release R teaches platform boxes to open `CSB3`, to write their own escrow and move archives in `CSB3` once the deployment is active, and to report what they hold. The deployment is **activated** by the operator.
- **Preparation**, with operator authority: generate the KEM key, pause launches, verify exact boot artifacts, publish the secrets floor, the seed and the console floor.
- **Verification** by the console, read-only: fenced console builds, an inventory that includes the Auto Scaling groups' live members, and every box's readiness.
- **Switch**: platform secret writes pause until every console instance has accounted for the writes it already dispatched. The operator then publishes one storage-protected record, `control/secrets-activation.json`, which only a dedicated publisher role can create and nobody can delete.

Every writer and reader consults that record: console, CLI (directly or through the console), browser, box-local writers. After activation, every new seal for a platform-placed app is `CSB3`, and the console refuses `CSB2` for them. The operator re-seals existing v2 secrets with the private keys they already hold. Owned values are reissued by their reconcilers, which is also the rotation Paul asked for. The P-256 key stays on boxes as a decrypt-only key.

## 3. Approaches

1. **HPKE hybrid KEM, new envelope version, platform boxes first (chosen).**
2. **Every target at once (revisions 1 and 2).** Cut by Paul under stopping rule 2. Fleets need their own membership, key distribution and write-authority design (§8).
3. **Hand-built hybrid; pure ML-KEM; wait for Go 1.27; retire the P-256 key.** Rejected or cut in revision 2: a homemade combiner, no classical hedge, 1.27 adds no KEMs, and retirement protects nothing against a broken curve.

## 4. Decisions

### The envelope

1. **Suite: KEM MLKEM1024-P384 (`0x0051`), KDF HKDF-SHA384, AEAD AES-256-GCM, base mode.** This is Paul's ruling, on the concurring advice of Fable 5.2 and GPT-6.2 Astra (`SUITE-GUIDANCE-pq-secrets-envelope.md`). It is described as "CNSA-grade components", never "CNSA 2.0 compliant". Public key 1665 bytes, encapsulated key 1665 bytes, private key a 32-byte seed. An envelope is about 2.3 KB in base64.
2. **Wire and dispatch.** `CSB3 || enc(1665) || ciphertext`, base64. One suite per version, with no suite id on the wire.
   - `Open` dispatches on the exact prefix, and each version has a strict length rule.
   - A recognised prefix that fails its length check or AEAD is a terminal error, never retried as another version. Security rests on the distinct key schedule plus AEAD verification.
   - `CheckEnvelope` keeps refusing an empty secret.
3. **Binding.** Each envelope gets its own `hpke.NewSender`/`NewRecipient` and `Seal(aad, …)`/`Open(aad, …)` call; the one-shot `hpke.Seal` takes no AAD.
   - `info` is `carlos-secrets-v3` plus the KEM id.
   - The AAD is v2's length-prefixed binding (account, app) tagged `CSB3`, plus the recipient KEM fingerprint.
   - A failure reports a generic authentication error, because HPKE cannot say whether the key, the binding or the bytes were wrong. Where the caller independently knows the expected fingerprint (`sealed_to`, the activation record), a mismatch is reported separately, before opening **(R2 P2-5)**.
4. **One portable package.** The codec and sealer live in a leaf package, `internal/secretseal`, that imports only the standard library. `internal/appconfig`, `hostfiles`, `moves/archive`, the CLI, the console and the browser build all use it. `internal/appconfig` cannot be that package: it imports `internal/registry` and so `modernc.org/sqlite`, which does not build for `js/wasm`. A CI step builds `internal/secretseal` with `GOOS=js GOARCH=wasm` **(R2 P1-9)**. The console's seal-caller guard (`internal/console/sealkey_guard_test.go:59`, `:150`) is extended to `internal/secretseal`'s sealing functions, so a console caller that bypasses `sealKeyFor` is caught. The browser entry point is admitted by name, and both cases are tested **(R3 P2-5)**.
5. **Maintenance: `CME2` replaces `CME1` before anything calls it.** It uses the same suite and existing AAD. The CME2 overhead is computed in one place and used by both the envelope opener and `OpenResult`'s encoded ceiling (`internal/maintenance/result.go:74`). Exact-limit and over-limit results are tested through `SealResult` and `OpenResult` **(R2 P2-4)**.

### Keys on platform boxes

6. **A second key in its own variable, matched to each service's job** **(R2 P1-3)**. `CARLOS_SECRETS_KEM_KEY` (the seed, base64) goes on boxes and `CARLOS_SECRETS_KEM_PUBKEY` on the console. The fingerprint is sha256 over `carlos-secrets-kem-v3 || public key`.

   **Invariant: the KEM key reaches exactly the units the P-256 key reaches.** Twelve units load `/etc/carlos/host.env`. Today only `carlos-mailer` strips `CARLOS_SECRETS_KEY`, so it strips the KEM key too. The rest, including `carlos-config-sync` (`adopt --config-only`, which delivers secrets) and `carlos-adopt`, get both. Revision 2 wrongly listed `carlos-config-sync` and `carlos-restart` as stripping it.

   A guard test parses every unit file that loads `host.env` and fails if its `UnsetEnvironment` names one key and not the other. Narrowing either key further, for example `carlos-restart` which needs neither, is a separate change. A test delivers a `CSB3` secret through `adopt --config-only`.
7. **Bootstrap carries the key, and bootstraps are pinned before the parameter is published** **(R2 P1-10)**. `internal/hostenv` (allowlist and `group.go`'s unknown-variable refusal), the group boot template and the shared parameters admit `CARLOS_SECRETS_KEM_KEY`.
   - Each group boot runs a version-pinned, hash-checked bootstrap (`group-init.sh.tftpl:193`, `:332`). The shared KEM parameter is published only after every group's pinned bootstrap is at R or above.
   - Activation re-checks the pins (decision 9).
   - A replacement box is booted from the pinned artifact before and after the parameter is published.

### Activation: operator preparation, console verification

8. **One record, protected by storage, read by every writer and reader** **(R2 P1-7, P1-8; R3 P1-1, P1-6, P1-7; R4 P1-1)**.
   - **The record.** `control/secrets-activation.json` in the deployment bucket holds the KEM public key, its fingerprint, `min_release` and `activated_at`. A second object, `control/secrets-switching.json`, opens the switch (decision 9, step 4).
   - **Storage enforces who publishes them**, on the pattern of `ConsoleFloorsAreCreateOnly` and `ConsoleFloorsAreNeverDeleted` (`infra/modules/deployment-buckets/main.tf:249`, `:260`). The bucket policy:
     - denies `PutObject` on the record, the switching object and the secrets floor to every principal except a dedicated **activation publisher role**;
     - denies `PutObject` without `If-None-Match: *` on those keys to everyone;
     - denies `DeleteObject` **and** `DeleteObjectVersion` on them to everyone.
   - **The publisher role belongs to nothing else.** Only the operator's principal can assume it, through the same operator authority that writes SSM parameters (`internal/hostenv/awsssm.go:15`). No box credential carries it. That includes the console's host instance role, which some deployments share with a box (`region-host/managed_fleets.tf:3`). Tests confirm that an ordinary region host role and the console host's actual principal can neither create, replace nor delete any of these objects or their versions.
   - **Rollout.** The policy and the role ship, and are verified on each deployment, before any writer reads the record.
   - **Missing is not unreadable.** A missing record means inactive. An unreadable or invalid record makes every writer refuse to seal any secret, and the refusal names the record. A box keeps using the last valid record it read.
   - **Console write door: one write rule per placement.** Under the existing write lock:
     - **Fleet-placed app:** accepts exactly `CSB2`, with the fleet's fingerprint, as today. A `CSB3` envelope is refused whatever `sealed_to` it claims. The bound-envelope check names `CSB2` explicitly instead of widening `EnvelopeBound` **(R3 P1-7)**.
     - **Platform-placed app:** accepts exactly the format the record selects. Before activation that is `CSB2` to the P-256 fingerprint. While the switching object exists without a record, it accepts **no** secret writes (decision 9, step 4). After activation it is `CSB3`, with `sealed_to` equal to the record's fingerprint.
   - **CLI.** In **API mode** the CLI never touches the bucket. The authenticated config GET returns the app's write format, public key and fingerprint for its placement (`internal/console/apiconfig.go:259`), tested with only a console credential **(R3 P1-6)**. In **direct mode** the CLI reads the record from the bucket. It needs no registry file, and a workstation with only bucket credentials is tested. It keeps its fleet-owner and historical-key refusals.
   - **Box-local writers** (escrow, and move archives whose target is the platform) read the record and seal `CSB3` once it exists and they hold the key. A platform box that finds a record whose key it cannot open refuses to render config and says why.
   - **A stale direct-mode CLI** is bounded, not blocked, as in revision 2. Its `CSB2` write still opens, and status flags it (decision 14).
9. **Switching on: the operator prepares and publishes; the console only verifies** **(R2 P1-1, P1-2, P1-8, P1-10; R3 P1-2 to P1-5; R4 P1-2 to P1-7)**. This is Astra's round 4 cut, approved by Paul. Every privileged step runs with operator authority, and the console holds neither the KEM seed nor publishing rights. Any failed check stops the sequence, reports what failed, and leaves the deployment inactive. Every step is retryable.

   **A. Operator preparation: `carlos secrets prepare`, operator authority.**
   1. **Key.** `carlos secrets genkey -kem` runs on the operator's machine. The console receives only the public key **(R4 P1-7)**.
   2. **Pause launches.** Launches are suspended on every configured Auto Scaling group of the deployment.
   3. **Exact boot artifacts** **(R3 P1-3, R4 P1-3)**.
      - For each group and each of its architectures, the bootstrap pin must be at R or above. The launch template's expected release (`group.tf:50`) must also match the signed channel's release tag or the selected artifact's SHA-256 **exactly**, the comparison first install makes (`internal/host/installchannel.go:338`).
      - Every launch begun before the last repin must have finished or been terminated; prepare waits, bounded.
      - `install-channel` also refuses a runtime below the published secrets floor, so a mismatch that slips through fails closed at first install.
   4. **Publish the secrets floor** **(R4 P1-6)**. `control/secrets-protocol.json` is published with the publisher role, bound to the deployment and signed as root requires. This follows the seeds floor publication (`internal/host/rootseedsfloor_publication.go:19`, `rootseedsfloor.go:38`), so root arms it on each box.
   5. **Publish the KEM seed** to the shared parameters through the existing create-only operator writer (`internal/hostenv/awsssm.go:117`). Boxes load it with their next refresh.
   6. **Console capability floor** **(R3 P1-5)**. The floor for `carlos-console-capability:secrets-csb3.v1` goes under `control/console-floors/`, beside `ConsoleStoreWritersCapability` (`internal/release/consolefloor.go:34`).

   **B. Console verification: `carlos secrets activate --check`, read-only, repeatable.**
   1. **Console builds, fenced** **(R4 P1-5)**. On a console-serving box, `PointLive` holds a floor lock across the floor check and the live-link swap (`internal/release/versions.go:301`, `:371`), so a repoint cannot pass admission before the floor and swap after it. Each such box reports that it has seen the capability floor only after taking that lock once since the floor appeared, which fences any earlier repoint. The check requires that report from every console-serving box and the capability in every running console build. A repoint paused between admission and swap is tested.
   2. **Inventory** **(R2 P1-1, R3 P1-2, R4 P1-2)**. Membership is the union of:
      - the **current members of every configured Auto Scaling group**, enumerated while launches are suspended and joined by instance identity;
      - the deployment preflight's `KnownReaders` (`internal/hostenv/group.go:52`);
      - every configured named box;
      - capacity's edges-driven snapshot;
      - retained identities verified as `activeStatusRows` does.

      Any instance that cannot be accounted for blocks activation: a group member with retained status and no edges object, or a configured reader with neither object. If coverage cannot be established, the check refuses. A completed launch with retained status and missing edges is tested.
   3. **Readiness.** Every member has a heartbeat younger than 15 minutes reporting `secrets_protocol: 1`, the KEM fingerprint, and an **effective** local floor: armed by root at `min_release` or above, with its recovery verdict refusing `carlos.prev` below it. Protocol 1 is complete at R: reading, local `CSB3` writing keyed to the record, the render refusal, the floor, the install-channel check and the `PointLive` fence all ship in slice 1.

   **C. Switch: the operator publishes, every writer acknowledges.**
   4. **Close old-format writes and account for dispatched ones** **(R3 P1-4, R4 P1-4)**.
      - With a passing check no older than 15 minutes, the operator publishes `control/secrets-switching.json` with the publisher role.
      - Each console instance that sees it stops accepting platform secret writes, in both formats, from a `PUT`, the form or a reconciler.
      - Each instance then waits until every secret write it already dispatched to storage has a **known** outcome. A cancelled or timed-out put is uncertain, as `apiruns.go:587` already treats it, and the instance resolves it by reading the manifest back. An outcome still unresolved at the deadline (5 minutes) withholds that instance's acknowledgement.
      - The instance then reports its acknowledgement.
      - The switch proceeds only when every serving console instance (the set from B1) has acknowledged. Otherwise the operator retries, or abandons by publishing a record-less "cancelled" marker. Platform secret writes are paused for the length of this step.
      - Tested: a store that delays a commit after accepting the request; two accounts; two console instances.
   5. **Publish the record** with the publisher role.
   6. **Confirm and resume.** Every console instance and every member box reports the record's fingerprint. Consoles resume platform secret writes in `CSB3`, and the operator resumes group launches. A box launched afterwards boots an exact, verified artifact with the KEM seed from parameters; the render refusal covers any that does not.

### Moving existing secrets

10. **The operator re-seals v2 config; reconcilers reissue what they own** **(R2 P1-6, P2-3)**.
    - **`carlos secrets reseal`** runs with the operator's config-write authority and both private keys in its environment (the operator minted both with `genkey`). It opens each v2 var of a platform-placed app and seals `CSB3` to the same binding. It writes with a conditional put on the manifest version; a lost race is retried from a fresh read. No box gains write authority, and the console never sees plaintext. Owner and managed fleets are excluded.
    - **v1 vars are listed, never converted.** They leave through the v1 sunset note's route.
    - **Console-owned values** (relay, scan callback keys, team credentials, plan storage, mail) are skipped by `reseal`. Their reconcilers **reissue** them: a new value, sealed `CSB3`. Each reconciler's completion check includes the active format and recipient, so an otherwise-current `CSB2` value is not treated as done (`internal/console/scankeysync.go:90` returns early today). Reissue means a **new credential**, not fresh ciphertext for the old one. The scan callback key derives from its generation (`scansign.go:63`), so its reissue goes through the existing rotation transition (`apiscan.go:772`), which advances `WebhookGen` **(R3 P2-3)**. This reissue is the operational rotation Paul ruled for (§11). Each reconciler is tested with an otherwise-current `CSB2` credential, and the test checks that the previous credential stops authenticating, including after a retry.
    - **Placement compares readable keys, not one fingerprint** **(R3 P2-4)**. `staleForTarget` (`fleetsecretskey.go:490`) and `apps place` (`fleets.go:1024`) separate the target's active **write** recipient from the set of `(format, fingerprint)` pairs it can **read**. During migration a platform box reads both deployment fingerprints. A mixed `CSB2`/`CSB3` placement, and the existing fleet refusal, are tested.
    - **No restart, truthful receipts.** A box that renders a re-sealed var to the same plaintext issues a fresh acknowledgement for the new storage version, without rewriting files or restarting. A concurrent real edit is applied as usual. Both are tested.
11. **Escrow converts what a box can reach; status reports the rest** **(R2 P1-11, R3 P1-8)**.
    - **Conversion.** After activation, an awake platform box's escrow loop treats every current entry it publishes that is not `CSB3` as changed, including entries referenced from earlier generations (`internal/hostfiles/manifest.go:26`). It re-stages them, bypassing the unchanged-stamp and plaintext-MAC shortcuts (`internal/activator/escrow.go:1582`, `internal/hostfiles/sealed.go:141`) for that pass.
    - **Report-only for the rest.** Entries the box cannot convert are left alone and listed by `status`: an item missing locally (`escrow.go:809`), a dormant HA owner (`hafiles.go:147`), or a route the sweep skips (`escrow.go:1615`). They convert when their publisher next stages them. They stay restorable, because the P-256 key stays.
    - **Completion.** Escrow is complete when every listed entry is converted or accepted by the operator.
    - **Tests.** Restore with the local source absent, and with a dormant HA owner.
12. **Forks and migration follow the binding and the active write rule** **(R2 P2-2, R3 P2-2)**.
    - **Same-account, same-app forks** copy `CSB3` as they copy `CSB2` today, because the binding still holds.
    - **Forks follow the destination's placement and the vars actually copied** **(R4 P2-2)**. The check runs on the vars the destination will retain, after the fork strips platform-managed keys (`internal/appconfig/owned.go:280`), and applies the destination placement's write rule (decision 8).
      - A fork onto a platform-placed app of an active deployment that would retain a v1 or `CSB2` var is refused **before the destination is created**, and the refusal names the vars.
      - A fleet-placed fork keeps copying `CSB2`.
      - A legacy var that the fork strips does not cause a refusal.
    - **Cross-account `accounts migrate`** refuses bound `CSB2` and `CSB3` vars.
    - **Tests.** A mixed-format platform fork; a platform fork whose only legacy var is stripped; a fleet `CSB2` fork; a `CSB3`-only fork; a migration.
13. **The P-256 key stays, decrypt-only.** Removing it protects nothing against a broken curve. Keeping it keeps escrow MACs, move report MACs, retained manifest versions and backups working. After activation nothing seals to it for platform-placed apps.

### Status and size

14. **`carlos secrets status`** reports, for the platform:
    - counts of v1, `CSB2` and `CSB3` in current manifests and current escrow;
    - claimed recipient (`sealed_to`) separately from the recipient verified by a key-holding box;
    - stale-writer evidence: a `CSB2` envelope that is new or changed relative to its predecessor manifest version, with that version written after the window ended. An untouched `CSB2` var carried along by a whole-manifest write is not flagged. Where version history is unavailable (`internal/release/objectversions.go:16`), status says "unknown" rather than "clean" **(R3 P2-1)**. `ObjectVersion` drops the modification time (`objectversions.go:32`, `:185`), so slice 1 adds a read-only history read that returns each version's storage timestamp and exact body, across page boundaries. Status reports "unknown" when either version cannot be read or ordered. A `CSB2` var introduced after the switch and overwritten with `CSB3` before status runs is tested **(R4 P2-1)**;
    - unconverted v1;
    - escrow entries left for report (decision 11).

    It also states what it does not measure: retained versions, fleets, `DBR1`, Keymail.
15. **Config write caps rise to 1 MiB.** The PUT (`apiconfig.go:52`) and the form (`envform.go:695`) both rise, which allows about 450 `CSB3` secrets per atomic write. Writes at and over the cap are tested through both.
16. **The browser seals from `internal/secretseal` compiled to WebAssembly.** The module loads only on the secret form of an activated, platform-placed app, so plaintext never posts. A real form submission is tested through to decryption on a box, and a 300-secret bulk seal is timed on the slowest supported browser.

## 5. Order of work

1. **Slice 1, release R: status and the complete box protocol.**
   - **Visible:** `carlos secrets status` on today's data.
   - **Shared code:** `internal/secretseal` with its wasm build check, and `CME2`.
   - **Boxes:**
     - `CSB3` readers everywhere, including the two outer checks that today accept only `CSB2`: the move archive's literal-prefix gate (`internal/moves/archive/seal.go:107`) and escrow's `Sealed` marker check beside its envelope check (`internal/hostfiles/sealed.go:236`) **(R4 P2-3)**;
     - box-local writers keyed to the activation record, and the render refusal;
     - the protocol and fingerprint report;
     - root-armed floor machinery, the install-channel floor check and the `PointLive` fence.
   - **Keys:** unit environments per decision 6; the hostenv and bootstrap changes.
   - **Console:** the per-placement write rule (decision 8), which refuses `CSB3` everywhere until a record exists; the cap rise.
   - **Storage:** the bucket policy for the record, the switching object and the secrets floor, and the activation publisher role (decision 8). Both applied and verified on each deployment.
   - **History:** the read-only version-history read for status.
   - Nothing writes `CSB3` until a record exists. Roll dev, then flagship.
2. **Slice 2: keys, activation, writers.**
   - Consoles carrying the secrets capability; the config GET advert; the switching pause and dispatched-write accounting.
   - `genkey -kem`, `carlos secrets prepare` (operator), `carlos secrets activate --check` (console, read-only), and the switch (decision 9).
   - Console, CLI and browser writers.
   - **Switch-on:** dev activates the day slice 2 rolls. Flagship follows one week later on Paul's go, once dev's status shows new seals landing as `CSB3` and escrow converting.
3. **Slice 3: re-seal and reissue.** `carlos secrets reseal`, format-aware reconcilers, receipts. Run on dev, check status, then flagship. Then rotate the operator-held operational secrets (§11).

## 6. What this protects, and what it does not

**Protects:** after activation and the slice 3 pass, every v2-origin secret of a platform-placed app in current manifests, current escrow on platform boxes, and new platform-targeted move archives resists a P-256 break and a quantum attacker, unless ML-KEM-1024 also falls. Reissued console-owned values are new values, so they are protected outright.

**Does not protect:**
- **Copies already taken and retained manifest versions.** Only rotating values protects those.
- **Apps on owner or managed fleets** until the fleet follow-up.
- **v1 vars** until re-entered.
- **Escrow entries left for report** (decision 11) until their publisher stages them again.
- **Metadata stored beside the ciphertext** **(R3 P2-6)**. Several keys derive from the P-256 private key. After a break that recovers it, a reader with only a copy can:
  - forge the escrow `PlainMAC` and move report MACs, if they can also write the bucket;
  - check guesses against the keyed digests stored beside the ciphertext, with no bucket write needed. Those digests are the per-variable digests in move reports (`internal/moves/envreport.go:89`, `:131`) and the escrow MAC over each whole plaintext item (`sealed.go:87`).

  Archive manifests also carry plain SHA-256 digests of individual files (`internal/moves/archive/archive.go:398`). Guessable values (short tokens, known files) are exposed this way; random credentials are not.
- **`DBR1`, Keymail, signatures, TLS, symmetric seals, private keys at rest.**

## 7. Testing

- **Vectors:** golden vectors for `CSB3` and `CME2` (`testing/cryptotest.SetGlobalRandom`, `DeriveKeyPair`), cross-checked against the draft-ietf-hpke-pq vectors for MLKEM1024-P384. The `js/wasm` build of `internal/secretseal`.
- **Dispatch:** stripped, relabelled and rebound envelopes fail terminally in every direction; empty secrets are refused; a fingerprint mismatch is reported before opening when the expected fingerprint is known.
- **Units:** the per-unit guard test (decision 6); a `CSB3` delivery through `adopt --config-only`.
- **Storage:** neither an ordinary region host role nor the console host's actual principal can create, replace, delete or version-delete the record, the switching object or the secrets floor. The publisher role can create each once. Writers refuse on an unreadable record and treat a missing one as inactive.
- **Bootstrap:**
  - A replacement group box boots from the verified artifact, before and after the seed is published.
  - A launch holding an old bootstrap across publication is waited out, or prepare refuses.
  - A stale template with an old channel is refused by `install-channel` at first install.
  - A template at R with a channel at R+1 is refused by prepare's exact check.
  - A fresh deployment works end to end: from an empty bucket through a root-accepted secrets floor and recovery verdict.
- **Activation:** refused for each of:
  - a missing console capability on any serving console;
  - a group pin or template release below R;
  - an undrained old launch;
  - a configured reader with neither edges nor status object;
  - a live Auto Scaling group member not accounted for (retained status, no edges object);
  - a console-serving box that has not acknowledged the capability floor under the `PointLive` fence;
  - a member with a stale or missing heartbeat;
  - a wrong fingerprint;
  - a floor published but not armed locally;
  - membership that cannot be established.

  Each refusal names the box, group or console. After activation, a below-floor box rollback, `carlos.prev`, and a console rollback to a build without the capability are all refused.
- **Writers:**
  - A `CSB3` PUT before activation is refused.
  - A `CSB3` PUT to a fleet-placed app carrying the fleet's fingerprint is refused.
  - While the switching object exists, every platform secret write is refused.
  - A store that delays a commit after accepting the request withholds that instance's acknowledgement until the manifest read-back resolves it. Tested with two accounts and two console instances.
  - A console with neither the seed nor parameter-write authority completes the check.
  - After activation, every console sealer, the CLI in API mode with only a console credential, the CLI in direct mode with no registry file, escrow, platform-targeted archives and the browser form all write `CSB3`.
  - Stale-writer evidence: a whole-manifest write that carries an untouched `CSB2` var is not flagged; a `CSB2` var that was new or changed is flagged.
- **Re-seal, production-wired:** a running app's v2 var is re-sealed with no restart and a current acknowledgement; a concurrent edit is applied; v1 vars are untouched and listed; fleet-placed apps are skipped.
- **Reconcilers:** each reissues an otherwise-current `CSB2` value.
- **Escrow:** an unchanged item is converted and then restored; items with no local source and with a dormant HA owner are listed and still restore.
- **Copies:** the five fork and migration cases of decision 12.
- **Readers:** a real `CSB3` archive lands through `moveslandinstall.go:423`; escrow's marker and envelope agree for `CSB3`; old `CSB2` objects still open; v1 is still refused where it is today.
- **Placement:** a mixed `CSB2`/`CSB3` manifest places on a platform box; the fleet refusal holds.
- **Guards:** the seal-caller guard catches a console call into `internal/secretseal` that bypasses `sealKeyFor`, and admits the browser entry point.
- **Caps and browser:** bodies at and over 1 MiB; the 300-secret timing.

## 8. Out of scope (follow-ups, listed on #1735)

- **Owner and managed fleets**, a spec of their own. Round 2's findings carry over: fleet membership and heartbeat provenance (R2 P1-1); managed policy migration from the exact predecessor, the permissions boundary, and registration for ready fleets (R2 P1-4); one election for seed and public half (R2 P1-5); a re-seal that keeps the fleet write boundary, or owner re-entry (R2 P1-6).
- **`DBR2`** for forwarded DB reads (R1 P1-8, P1-9).
- **Retiring the P-256 key**, with MACs moved to the KEM seed.
- Keymail (separate job); signatures and certificates; a TLS `CurvePreferences` guard; private keys off `host.env`.

## 9. Facts the plan confirms

- The exact membership sources behind decision 9, and that they cover every platform box type (named boxes, group members, region HA members). Where the configured named-box list lives.
- How the console enumerates serving console routes and their build capability for the capability check.
- How prepare lists launches begun before a repin, and the bound on waiting for them. How it suspends and resumes launches on each Auto Scaling group.
- That every console secret-write path, reconcilers included, can register its dispatched puts for the switching acknowledgement.
- The activation publisher role's trust policy: which operator principals may assume it.
- Where each box's effective floor and recovery verdict come from in its heartbeat, following the moves and seeds floors (`internal/console/seedfloor.go:89`).
- Heartbeat size with the fingerprint added.
- The full list of console-owned values and their reconcilers.
- The wasm module size, gzipped.

## 10. Decisions recorded for reversal

- The platform-only cut (Paul, under stopping rule 2).
- Decision 6's separate variable.
- Decision 8: a stale direct-mode CLI is bounded, not blocked.
- Decision 10: operator-run re-seal; v1 never converted.
- Decision 13 and §8: no retirement, no `DBR2`.
- Decision 9: a short pause in platform secret writes during the switch, with acknowledged accounting of dispatched writes, over a deployment-wide lock shared by every console write.
- Decision 11: dormant escrow is reported, not converted.

## 11. Paul's rulings (2026-12-06)

1. **Suite:** take Fable 5.2's and Astra's guidance. Both recommended MLKEM1024-P384 + HKDF-SHA384 + AES-256-GCM independently (decision 1).
2. **Secret values:** yes to both. After the pass, rotate our own operational secrets: console-owned values are reissued (decision 10), and operator-held ones are rotated by hand from a list in slice 3's plan. The docs tell tenants that re-sealing does not protect copies already taken and rotating does; tenant rotation stays their call.
3. **Keymail:** a separate job on the Keymail project.
4. **Stopping rule 2 cut (#1742):** platform boxes only; fleets in a follow-up spec.
5. **After round 3 (#1742):** revision 4 and a fourth, final round. Activation is a quiesced operator window, dormant escrow is report-only, and the existing precedents are reused.
6. **After round 4 (#1742):** revision 5 applies round 4's fixes with Astra's cut (the operator does the privileged preparation; the console only verifies). **Approved without a fifth round.** The plan's per-task review of the security gates is the backstop.

## Appendix A: round 2 disposition

| Finding | Disposition |
|---|---|
| R1 carry-overs marked partly | Resolved below or by the cut |
| P1-1 membership and fleet heartbeat provenance | Platform half: decision 9, authoritative membership and fresh evidence, refused otherwise. Fleet half: cut (§8) |
| P1-2 floor not armed; protocol ahead of slice | Decision 9: effective local floor and recovery verdict; protocol 1 complete at R |
| P1-3 config-sync needs the KEM key | Accepted: decision 6, KEM key follows the P-256 key unit by unit; `adopt --config-only` test |
| P1-4 managed policy update path | Cut (§8) |
| P1-5 two create-only objects | Cut (§8) |
| P1-6 fleet box write authority | Cut for fleets; platform re-seal is operator-run (decision 10) |
| P1-7 direct CLI cannot read the registry | Accepted: decision 8, bucket-readable record |
| P1-8 write door before activation | Accepted: decision 8 |
| P1-9 appconfig cannot build for wasm | Accepted: decision 4, `internal/secretseal` |
| P1-10 old pinned bootstraps | Accepted: decision 7 ordering, decision 9 check |
| P1-11 unchanged escrow stays CSB2 | Accepted: decision 11 |
| P2-1 stale write and rotation | Accepted: decision 8 guidance, status flag |
| P2-2 forks vs migration | Accepted: decision 12 |
| P2-3 reconciler completion | Accepted: decision 10 |
| P2-4 CME2 result limit | Accepted: decision 5 |
| P2-5 AAD diagnostics | Accepted: decision 3 |

## Appendix B: round 3 disposition

| Finding | Disposition |
|---|---|
| R2 carry-overs marked partly | Resolved below |
| P1-1 anyone with bucket write can publish or replace the record | Accepted: decision 8, a bucket policy restricting the publisher, create-only, no delete, for the record and the secrets floor; missing versus unreadable |
| P1-2 inventory misses a box with neither object | Accepted: decision 9 step 3, an independent inventory (`KnownReaders`, configured named boxes, capacity, retained identities); a reader with neither object blocks |
| P1-3 launch interleavings and stale template | Accepted: decision 9 step 2, template release and pin check, launch drain before parameter publication, install-channel floor check |
| P1-4 write lock cannot order activation | Accepted by Astra's cut: decision 9 step 6, a bounded write drain; stragglers stay openable and are re-sealed |
| P1-5 console rollback | Accepted: decision 9 step 1, console capability floor (`consolefloor.go` precedent) |
| P1-6 API-mode CLI cannot read the bucket | Accepted: decision 8, the config GET returns the write format and key |
| P1-7 fleet write door | Accepted: decision 8, exactly `CSB2` for fleet placement |
| P1-8 dormant escrow | Accepted by Astra's cut: decision 11, report-only |
| P2-1 stale-writer evidence | Accepted: decision 14 |
| P2-2 forks into an active deployment | Accepted: decision 12 |
| P2-3 scan callback generation | Accepted: decision 10 |
| P2-4 placement with two readable keys | Accepted: decision 10 |
| P2-5 guard covers `secretseal` | Accepted: decision 4 |
| P2-6 offline guessing via digests | Accepted: §6 |

## Appendix C: round 4 disposition

| Finding | Disposition |
|---|---|
| R3 carry-overs marked partly | Resolved below |
| P1-1 version deletion; console shares a host role | Accepted: decision 8, deny `DeleteObjectVersion` too, a dedicated activation publisher role that no box credential carries, tested against the console host's actual principal |
| P1-2 group member missing from every source | Accepted: decision 9 B2, live Auto Scaling group members enumerated while launches are suspended, joined by instance identity |
| P1-3 template at R, channel at R+1 | Accepted: decision 9 A3, exact tag or digest per architecture |
| P1-4 dispatched write commits after the drain | Accepted: decision 9 C4, writes paused and every dispatched put resolved (read-back for uncertain ones) before acknowledgement; unresolved withholds the switch |
| P1-5 repoint between floor check and swap | Accepted: decision 9 B1, `PointLive` fence and per-box acknowledgement |
| P1-6 secrets floor never published | Accepted: decision 9 A4, signed, deployment-bound publication root arms |
| P1-7 console cannot publish the seed | Accepted by Astra's cut: decision 9 A1 and A5, the operator generates and publishes; the console holds only the public key |
| P2-1 history lacks timestamps | Accepted: decision 14, a read-only history read |
| P2-2 fork rule ignores placement and stripped vars | Accepted: decision 12 |
| P2-3 archive and escrow outer checks | Accepted: §5 slice 1 readers, §7 tests |
