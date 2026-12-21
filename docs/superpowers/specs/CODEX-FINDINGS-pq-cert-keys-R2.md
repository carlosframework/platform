## Round 1 findings

| Finding | Status | Assessment |
|---|---|---|
| P1-1 | Resolved | §1 extends the fake CA to both curves and requires account-key compatibility tests. |
| P1-2 | Partly resolved | `DefaultGODEBUG` catches compatibility defaults, but the specified build coverage still misses target-specific overrides. |
| P1-3 | Resolved | §4 requires accounting at actual order creation, including retries, renewals and takeover. |
| P1-4 | Resolved | §4 requires scheduled reconsideration of every entry and an explicit response to excess urgent demand. |
| P1-5 | Resolved | §4 requires uninterrupted serving on every edge type and migration outside visitor handshakes. |
| P2-6 | Resolved | §2a covers local replacement modules and refuses all direct uses of the curve slice. |
| P2-7 | Partly resolved | The blanket field prohibition preserves default preferences. The reason given for omitting a preference test is incorrect. |
| P2-8 | Resolved | §3 includes the final callback assignment, deployment store, mirror, import fixture and P-384 root. |
| P2-9 | Partly resolved | The new agreement oracle is sound. Existing cache-hit fixtures still need an explicit migration requirement at the bump. |
| P2-10 | Resolved | §4 distinguishes deployment and CA limits and requires an inventory of individual certificate entries. |

## P1

### 1. §2b — Effective GODEBUG coverage remains incomplete

**Fault family — Effective TLS configuration of production binaries.** Carried forward from R1 P1-2.

**Evidence.** Design lines 177–190 and 198–223 specify Linux package loads and a `DefaultGODEBUG` check per main package. Go `cmd/go/internal/modindex/read.go:503–529,626–645` collects directives only from files selected for that build. `cmd/go/internal/load/godebug.go:83–109,143–149` applies those directives. `.amadan/checks/cross:43–48,75` builds Darwin and Windows too.

Go also discovers enclosing workspaces and accepts an explicit `GOWORK` path (`cmd/go/internal/modload/init.go:360–375,1709–1733`). Workspace directives replace module directives (`init.go:272–289`).

**Failure.** A main-package file selected only for Darwin can contain `//go:debug default=go1.23`. Both Linux loads pass. The excluded-file walk described in §2a looks for field uses, and the directive is a comment. The Darwin CLI ships with all three hybrids disabled.

An enclosing workspace can also conceal a module-level override during the guard run.

**Fix.** Run the effective-default check with `GOWORK=off`, `CGO_ENABLED=0` and every shipping GOOS/GOARCH combination. Require a negative fixture with a target-specific compatibility directive. Reject or explicitly account for release builds that select another workspace.

### 2. §1, §3 — The shared DNS-01 change breaks compatible exact-host handshakes

**Fault family — Certificate compatibility during key migration.**

**Evidence.** Design lines 142–149 change both wildcard and exact-name issuance, while lines 267–270 describe per-host certificates as remaining P-256.

- `internal/edge/precert.go:222–229,444–462` places the DNS-01 certificate under the ordinary bare hostname.
- `internal/edge/certimport_test.go:119–129` already models a TLS 1.3 client supporting P-256 ECDSA and RSA-PSS, without the P-384 signature scheme.
- `internal/edge/certsync.go:1900–1942` and autocert `autocert.go:327–371` select ECDSA for that hello.
- Autocert `autocert.go:1129–1152` accepts a matching P-384 key in that entry.
- Go `crypto/tls/auth.go:203–209,264–271` and `handshake_server_tls13.go:491–505` require the P-384 signature scheme for a P-384 leaf and fail the handshake when it is absent.

**Failure.** An exact hostname previously pre-issued with P-256 renews through DNS-01. The client above previously connected successfully. Both the mirror and autocert now choose the P-384 certificate, even with a usable RSA entry available. TLS rejects it. Agreement between the selectors does not establish that the selected certificate works.

The unconditional wildcard path has the same compatibility limitation for names without an import (`wildcard.go:1191–1205`).

**Fix.** Under A, separate wildcard leaf generation from exact-name pre-issuance. Keep exact-name issuance on its current curve until compatible selection ships, or provide compatible certificate selection in this change. Add the existing `modernHello` shape as a regression case against genuine P-384 and RSA entries. Explicitly document and test the compatibility boundary for wildcard-only names.

## P2

### 3. §2 — The source guard misses configuration supplied as data

**Fault family — Completeness of the source guard.**

**Evidence.** Design lines 177–190 and 225–227 identify fields through Go object identity. Go `crypto/tls/common.go:793–820` exports both guarded fields. `encoding/json/decode.go:46–48,65–68,698–725` populates exported fields by name through reflection.

**Failure.** A future client that decodes configuration directly into `tls.Config` can receive a classical-only curve list or a TLS 1.2 maximum without a field identifier appearing in production source. The edge handshake test does not exercise that client.

**Fix.** Refuse direct decoding into TLS configurations and require reviewed constructors for configurations obtained from external settings. Add negative fixtures for both guarded fields.

### 4. §2b — A current runtime configuration path falls outside the scan

**Fault family — Effective TLS configuration of production binaries.**

**Evidence.** `devbox_cli.go:749–755,822` loads an environment file before starting the edge. `devbox_envfile.go:85–117` accepts arbitrary well-formed environment names and calls `os.Setenv`. `internal/edge/devbox.go:225–238` constructs its own TLS server. Go `internal/godebug/godebug.go:150–168,233–249` updates mutable settings when the environment changes. `internal/godebugs/table.go:68–74` marks `tlsauth` and `tlskex` immutable, leaving the three preference settings mutable.

**Failure.** A devbox environment file can disable hybrids after initialization. None of the directories or Go string literals named in §2b needs to contain the setting.

**Fix.** Include this loader in the stated runtime boundary and test its handling of TLS debug settings. Distinguish operator-supplied runtime overrides from settings the repository guard can establish.

### 5. §2a, §3 — Classical preference can be tested

**Fault family — Preservation of the classical fallback preference.** Carried forward from R1 P2-7.

**Evidence.** Design lines 192–196 say server preference matters only with several available classical shares. Go `crypto/tls/handshake_server_tls13.go:209–247` also uses its preference when **none** of the mutually supported groups has a share. `handshake_client.go:209–232` describes initial share construction.

**Failure.** The proposed P-384-only handshake still succeeds if classical preference changes. It exercises no competing classical choice.

**Fix.** Add a companion test with a default Go client and a test server restricted to multiple classical groups including P-384 and X25519. Assert P-384. For the server ordering itself, exercise the no-mutual-share case with a test-only restricted server configuration and assert the HelloRetryRequest selection.

### 6. §3, §4 — Existing cache-hit tests remain incompatible with the bump

**Fault family — Agreement between mirror selection and autocert selection.** Carried forward from R1 P2-9.

**Evidence.** Design lines 272–283 correctly specify genuine entries for the new oracle. Lines 324–329 describe updating the selector and expectation table. `internal/edge/certsync_e2e_test.go:1003–1024,1043–1064` still constructs a fresh P-256 entry and requires the offline manager to accept it.

**Failure.** Under the stated behavior of CL 870826, that existing test encounters a cache miss and attempts issuance against its deliberately dead directory. The new agreement test can pass while the existing suite fails.

**Fix.** Require the bump branch to migrate all positive cache-hit fixtures to accepted key sizes, retaining explicitly separate legacy fixtures for migration tests. Include existing synthetic hellos in that audit.

### 7. §3 — The strict-authentication control can fail on the server

**Fault family — Fidelity of the end-to-end handshake test.**

**Evidence.** Design lines 260–265 rerun the test under process-wide `tlsauth=no256ecc`. Go `crypto/tls/auth.go:232–239` rejects a disallowed server signing key before certificate transmission. `policy.go:163–186` separately checks the client's verified chains.

**Failure.** If the child runs both endpoints, the P-256 negative control can fail entirely on the server. That result cannot establish that the client rejected a presented P-256 chain.

**Fix.** Run the ordinary server in the parent and the strict client in the child. First establish that the control name succeeds normally and serves the intended P-256 leaf.

## P3

### 8. Non-goals — Qualify the validation-certificate audience

**Fault family — Accurate statement of certificate coverage.**

**Evidence.** Design lines 89–95 say only the CA sees the validation certificate. Autocert `autocert.go:277–288,317–325` selects it by SNI and ALPN.

**Failure.** The wording implies authenticated CA identity where the implementation checks the requested protocol.

**Fix.** Say validation certificates are served only for ACME validation handshakes and are outside the visitor-certificate migration.

## Confirmed without findings

- **Wildcard storage and rollback.** Both generations can read and serve each other's wildcard entries. The PEM layout, matching checks and mirror parser are curve-independent (`wildcard.go:482–491,525–569`, `certsync.go:1242–1256`). Stored account keys remain usable with either curve (`wildcard.go:958–990`, `acme/jws.go:228–240`). I found no P-256-only production reader in the domain, host, HA-drain or import paths.
- **Production wiring.** The revised extraction is constructible. `edge.go:6160–6271` contains the required chain and final assignment. Existing test infrastructure demonstrates the store, mirror, fake directory and imported-certificate setup (`certsync_e2e_test.go:430–472`, `certimport_e2e_test.go:34–71`).
- **Negotiated groups.** All five expectations match the pinned toolchain. I found no existing production use of the prohibited fields or named TLS debug settings that the proposed guard would falsely reject.
- **Mirror agreement.** The new oracle is sound for comparing selection on v0.62.0. Its result must remain distinct from certificate usability.
- **Pacing.** The revised requirements rule out the round-one pacing failures. Host policy does not govern every order, and a 30-day exception alone cannot ensure renewal. The mirror fallback works after refusal on both gated and ungated store-backed boxes (`certsync.go:1786–1825`).
- **Scope and approaches.** I found no dependency on unmerged work. The non-goal keys have the stated roles. The upstream choices remain Paul's decision.

Reviewed revision `097b7ab03` at brief commit `030c9b2c9` against main `08386e72d`, cached Go 1.26.12 source and x/crypto v0.62.0. No files were edited and no test suites were run.

**NOT READY**