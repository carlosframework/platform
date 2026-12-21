## Round 2 findings

| Finding | Status | Assessment |
|---|---|---|
| P1-1 | Resolved | §2b specifies all six targets, `GOWORK=off`, `CGO_ENABLED=0` and a Darwin-only negative fixture. |
| P1-2 | Partly resolved | Exact issuance stays P-256, but a subsequently obtained wildcard can supersede a usable exact certificate. |
| P2-3 | Resolved | Paul's ruling explicitly excludes TLS configuration decoded from data. |
| P2-4 | Resolved | The devbox environment loader is explicitly outside the guard. |
| P2-5 | Resolved | Paul leaves classical preference to Go, and the incorrect explanation for omitting the test is gone. |
| P2-6 | Resolved | §4 item 7 requires migration of positive cache fixtures and an audit of synthetic hellos. |
| P2-7 | Partly resolved | Separating the processes fixes server policy enforcement. The strict client's signature advertisement can still prevent certificate transmission. |

## P1

### 1. §1 — A wildcard can still break a pre-issued exact hostname

**Fault family — Certificate compatibility during key migration.** Carried forward from R2 P1-2.

**Evidence.** Design lines 148–165 promise compatibility for pre-issued names and describe failure on wildcard-only names.

- `internal/edge/precert.go:337–340,357–367` excludes a name from pre-issuance only while a usable wildcard covers it.
- `internal/edge/wildcard.go:362–379,515–520,757–775` permits a wildcard to become available later, alongside existing exact entries.
- `internal/edge/edge.go:6173–6198,6207–6212` installs the wildcard wrapper above the per-host chain.
- `internal/edge/wildcard.go:1191–1205` returns the wildcard unconditionally for an ordinary handshake without a usable import.
- `internal/edge/certimport_test.go:119–129` omits the P-384 signature scheme. Go `crypto/tls/auth.go:203–209,264–271` and `handshake_server_tls13.go:491–505` consequently reject the selected P-384 leaf.

**Failure.** An exact hostname receives a P-256 certificate while its parent's wildcard is unavailable. `modernHello` works. The wildcard manager subsequently obtains a P-384 wildcard. The same client now fails, although the exact P-256 entry remains valid and available. Neither of §1's two proposed regression cases exercises this transition.

**Fix.** When a wildcard is incompatible with the hello, allow selection of an existing compatible exact certificate without initiating an order. Preserve the existing import and ACME validation rules. Test the transition from exact-only to overlapping coverage through the complete production chain, checking the selected leaf and `SupportsCertificate` before and after the wildcard arrives. Retain the wildcard-only negative case.

## P2

### 2. §3 — The strict negative control still fails before chain verification

**Fault family — Fidelity of the end-to-end handshake test.** Carried forward from R2 P2-7.

**Evidence.** Design lines 286–294 require the strict child to reject a presented P-256 chain. Go `crypto/tls/handshake_client.go:125–134` removes prohibited signature schemes from a mixed-version ClientHello. `policy.go:101–115` prohibits the P-256 scheme in TLS 1.3. `policy_test.go:165–170` confirms the resulting advertisement. The ordinary server then fails signature selection at `handshake_server_tls13.go:491–505`.

**Failure.** With the ordinary TLS 1.3 negotiation, the server cannot sign using the control leaf. The client receives a handshake alert before `handshake_client.go:1212–1222` can check the chain.

**Fix.** Use TLS 1.2 explicitly for both ordinary and strict P-256 control connections. Require a `*tls.CertificateVerificationError` containing the intended leaf. Keep the positive wildcard handshake on TLS 1.3. Alternatively, use the pinned toolchain's P-384-leaf-under-P-256-root control from `policy_test.go:361–382`.

### 3. §2a, §2c — Linux-only type checking leaves a target-dependent source gap

**Fault family — Completeness of the source guard.**

**Evidence.** Design lines 205–218 and 251–253 specify Linux type checking and an excluded-file walk. `internal/console/sealkey_guard_test.go:298–329` skips files already compiled on Linux. Go `go/types/call.go:809,895–904` resolves field identity from the receiver's type in the selected build.

**Failure.** A shared source file can assign `cfg.MaxVersion` where a platform-specific declaration makes `cfg` a local configuration type on Linux and a `tls.Config` on Windows. The Linux object-identity check sees an unrelated field. The excluded-file walk never revisits the shared assignment. Windows can therefore ship a TLS 1.2 maximum while every specified check passes.

**Fix.** Type-check the guarded package set under the same six target configurations as §2b. Retain the walk for files outside those builds. Add a fixture whose shared selector resolves to a guarded field only on a cross target.

### 4. §2b — The release recipes do not establish the stated workspace assumption

**Fault family — Effective TLS configuration of production binaries.**

**Evidence.** Design lines 225–234 say releases use `GOWORK=off`. `README.md:250` and `Makefile:25–30,46–47` establish the targets and disable cgo, but leave workspace selection implicit. Go `cmd/go/internal/modload/init.go:360–375,1709–1733` discovers enclosing workspaces by default.

**Failure.** A builder following the documented recipe inside an enclosing workspace can produce a different built-in default from the guard's workspace-free calculation.

**Fix.** Set `GOWORK=off` explicitly in the release build recipes, or document it as a required release-build input. The guard itself already uses the configuration Paul specified.

### 5. §1 — The universal client compatibility claim is incorrect

**Fault family — Accurate statement of certificate compatibility.**

**Evidence.** Design lines 161–165 claim every client using the named implementations offers P-384. Go `crypto/tls/handshake_server_test.go:1342–1356` exercises TLS 1.3 OpenSSL clients configured with signature lists excluding P-384.

**Failure.** A supported implementation can be configured to omit that scheme and lose access to a wildcard-covered name. The universal claim obscures the actual compatibility cost.

**Fix.** State the required signature scheme and qualify implementation claims by default configuration. Specify that synthetic `modernHello` cases check both selection and `SupportsCertificate`, as `internal/edge/certimport_test.go:967–974` already does.

## P3

None.

## Confirmed without findings

- The two production `dns01Order` callers can independently select their leaf curves. Existing account-key handling and PEM readers support the proposed change.
- The six §2b targets match `.amadan/checks/cross:43–48` and `README.md:250`. Go `cmd/go/internal/load/godebug.go:75–109,143–149` confirms that the proposed target-only fixture exercises the effective compatibility defaults.
- §4's requirements continue to rule out the round-one pacing failures. The three approaches remain internally consistent within the brief's fixed scope. I found no dependency on unmerged work.

Reviewed `ada19f438` at brief commit `19a62decf` against main `08386e72d`, cached Go 1.26.12 source and x/crypto v0.62.0. No files were edited or tests run. The sandbox blocked the supplementary six-target `go list` check, and the cache-access approval request failed. The build assessment therefore rests on source inspection.

**Round 3 stopping rule.** The sole P1 has one cause, wildcard precedence over compatible exact entries. Refusing overlapping coverage up front or deferring P-384 wildcard issuance would remove that failure. My recommendation is to enforce certificate compatibility at selection and retain an overlap regression test. This is the second consecutive round in that fault family. Further fixes and a fourth review require Paul's decision under the repository stopping rules.

**NOT READY**