## Round 3 findings

| Finding | Status | Verification |
|---|---|---|
| P1 #1 — Covered handshake enters autocert when an import disappears | **Resolved** | Coverage is decisive before import lookup. The covered path never delegates (`wildcard.go:1227–1249`). |
| P2 #2 — Additional unguarded release build | **Partly resolved** | Both reported examples are refused. A continued build command escapes detection. |
| P2 #3 — `UnsetEnvironment` exception outside systemd units | **Partly resolved** | The reported shell-script example is refused. Two gaps remain in the exception. |

## P1

None.

## P2

### 1. §2b, Task 6 — A continued release build escapes the guard

**Fault family** — Every release build must use the workspace configuration that the guard checks.

**Evidence** — `internal/edge/tlskex_guard_test.go:1128–1131,1189–1219,1574–1597`.

**Failure scenario** — The scanner counts occurrences independently on each physical line. This recipe satisfies its prefix requirement and escapes its additional-build check.

```makefile
build:
	CGO_ENABLED=0 GOWORK=off go build -o helper .
	go \
		build -o carlos .
```

I verified with GNU Make's dry run and shell argument expansion that the second command executes as `go build -o carlos .`. Neither physical line matches the new regular expression. The shipped binary can therefore inherit an enclosing workspace.

**Fix** — Check for additional build occurrences across backslash-newline continuations, retaining the exact physical-line prefix requirement. A conservative textual check suffices under the no-shell-parsing ruling. Add the example above as a negative fixture.

### 2. §2b, Task 6 — An intervening comment defeats the systemd continuation check

**Fault family** — Repository-controlled GODEBUG assignments must be refused up front.

**Evidence** — `internal/edge/tlskex_guard_test.go:1161–1172,1273–1279,1517–1519`.

**Failure scenario** — The exception checks only the immediately preceding physical line. Consider a service file containing this sequence.

```ini
[Service]
Environment=A=1 \
# Additional environment settings
UnsetEnvironment= GODEBUG=tlsmlkem=0
```

Systemd skips comment lines when joining a continued directive. The resulting `Environment=` directive sets GODEBUG. The guard accepts the last line because the preceding comment ends without a backslash.

This continuation behavior is documented in [https://man7.org/linux/man-pages/man7/systemd.syntax.7.html](https://man7.org/linux/man-pages/man7/systemd.syntax.7.html).

**Fix** — Determine whether the line begins a new logical directive, accounting for intervening systemd comments. Add negative fixtures with both `#` and `;` comment lines.

### 3. §2b, Task 6 — Arbitrary `.d` directories qualify as systemd drop-ins

**Fault family** — Only genuine systemd unset directives qualify for the GODEBUG exception.

**Evidence** — `internal/edge/tlskex_guard_test.go:1166–1172,1464–1465,1513–1516`.

**Failure scenario** — A file named `internal/host/units/scripts.d/build.conf` containing the shell assignment from R3 passes the exception. The directory suffix alone qualifies it. The negative fixture checks `notdropin/env.conf`, which misses this case.

**Fix** — Restrict drop-ins to recognized systemd unit or unit-type drop-in directories. Alternatively, explicitly allow the existing legitimate unset directive, as contemplated in R3. Add a negative fixture for `scripts.d/build.conf`.

## P3

### 4. Tasks 3 and 4 — The corrected ACME-client comment overstates its scope

**Fault family** — Test documentation accuracy.

**Evidence** — `internal/edge/edgetls.go:24–27`, `edgetls_test.go:21–33`, `edgetls_e2e_test.go:208–216,235–259`.

The new comment says each test passes a refusing, counting transport and asserts zero requests. The wiring test still passes a client pointing at `deadDirectory(t)` and checks its configuration. It performs no handshake.

**Fix** — Qualify the comment to describe the end-to-end handshake tests specifically.

### 5. Task 2 — The fix report misstates the whole-chain test's exact lookup

**Fault family** — Review evidence accuracy.

**Evidence** — `docs/superpowers/reviews/pq-cert-keys-fix-wave-R3-report.md:37`, `internal/edge/certimport_test.go:1300–1302`, `certimport.go:169–172`.

The report describes a wildcard wrapper with a nil exact lookup and a non-nil import lookup. The test actually passes `exactFor(m, nil)` to that wrapper. The nil argument belongs to the underlying import wrapper, which constructs its own snapshot lookup.

**Fix** — Correct the report's description. The test wiring itself is sound.

## Remaining checks

- **Covered-name selection** — `wildcard.go:362–381,1227–1249` establishes coverage under the manager lock and retains the selected certificate pointer. Renewal replaces the map entry under the same lock (`wildcard.go:417–419,773–775`). Once coverage is observed, subsequent renewal, import withdrawal, expiry or snapshot replacement cannot transfer control to the inner chain.
- **Import eligibility** — Both layers use `certSnapshot.eligibleImport` (`certimport.go:85–113,177–192`). The wildcard layer makes one import observation. The separate exact lookup may see a newer snapshot, but cannot initiate issuance (`wildcardfit.go:34–72,94–107`).
- **Uncovered names and devbox** — Uncovered names delegate as before. The nil-import, nil-exact wrapper returns the original wildcard directly (`wildcard.go:1193–1195,1232–1238`, `devbox.go:315–322`).
- **Changed tests** — `TestWildcardFitLeavesOnlyALPN` checks the sentinel, selected leaves, wildcard and lookup count (`wildcardfit_test.go:292–342`). `TestWildcardFitNeverOrders` checks per-hello delegation and unchanged CA counters across three cache states (`wildcardfit_test.go:359–417`). The new withdrawal and expiry test deterministically mutates the mirror after the import observation (`coveredimport_test.go:40–103`). Together these establish the revised contract.
- **Real-tree guard results** — The only Makefile build occurrences are the three compliant recipes (`Makefile:35,39,61`). The sole GODEBUG occurrence in the scanned configuration directories is the legitimate unset directive (`internal/host/units/carlos-demo-build@.service:29`). I found no current-tree false positive or active configuration override. Findings 1–3 concern configurations the replacement guards would accept.

## Census re-verdict

Reviewed tip `92b85ddf6b72e20c4df9192afedda2652d2a8fb2`, scoped to `3b1019720..HEAD` and the census card's named units.

| Unit or envelope | Verdict | Reason and evidence |
|---|---|---|
| `RunWithActivatorReady` | Approve | `edge.go:5941–5959,6104–6137,6159–6179`. Independently verified the unchanged declaration digest, five read sites and legacy disposition. |
| `edgeServerTLSConfig` | Approve | `edgetls.go:28–76,86–106,121–154`. Shared import lookup uses existing deployment membership and mirror memory. Issuance gates and raw cache handle remain intact. |
| `certSnapshot.eligibleImport` | Approve | `certimport.go:68–94`, `internal/domains/certimport.go:112–117`. Preserves binding, validity, hostname and deployment checks. |
| `importLookup`, `certMirror.importFor` | Approve | `certimport.go:96–113`, `certsync.go:1187–1191`. One in-memory import snapshot. No new storage access. |
| `certMirror.wrapImported` | Approve | `certimport.go:169–200`. Uses shared eligibility and existing selection logic. No expanded authority. |
| `wrapGetCertificate`, `wrapGetCertificateImports` | Approve | `wildcard.go:1193–1249`. Covered handshakes terminate in the wildcard layer, except ALPN-01. |
| `exactFit`, `exactFor` | Approve | `wildcardfit.go:12–72`, `certsync.go:1222–1226,1717–1721`, `internal/domains/claims.go:966–994`. Canonical hostname and reserved-key checks precede at most two local reads. |
| `coveredCert` | Approve | `wildcardfit.go:94–107`. Selects existing certificates without independent writes or issuance. |
| `wildcardManager.obtain` | Approve | `wildcard.go:757–777`. Coverage validation and existing wildcard PEM write retained. |
| `wildcardKeyCurve`, `preIssueKeyCurve` | Approve | `wildcard.go:779–786`. No external reads or writes. |
| `dns01Order`, `dns01OrderFunc` | Approve | `wildcard.go:797–850`, `precert.go:222–230`. Existing issuance path and exact-name curve preserved. |
| `dns01AccountKey` | Approve | `wildcard.go:970–1005`. Fixed cache key, serialized access and genuine-miss requirement preserved. |
| `internal/edge` envelope | Approve | Independently recomputed the 155-file Linux envelope digest `3974f2b7…`, legacy fingerprint `84e397a3…` and every chain seal through line 435. All match. |
| 9B8 `wildcardManager.obtain` | Approve | `plan9_b8_census_test.go:785–786`, `pq_cert_keys_census_test.go:19–26`. Recomputed digest `23a78ccc…` matches. Remains `nonrecord`, `sel:Put`. |
| 9B8 `dns01AccountKey` | Approve | `plan9_b8_census_test.go:787–788`, `pq_cert_keys_census_test.go:19–26`. Recomputed digest `2bcc3093…` matches. Same classification and write site. |
| 9B8 inventory layer | Approve | `pq_cert_keys_census_test.go:17–33`, `plan9_b8_census_test.go:360–372`. Only the two reviewed digests are changed. This fix wave adds no record writer. |

**Verified seal** — `00f5f41f3421d1bcab9aabe0343ecf327a75fa13280a7aba392643acbbfd6bf1`

CENSUS APPROVED

**Verification limitations** — `git diff --check` and Go 1.26.12 formatting checks passed. The read-only sandbox prevented targeted Go tests from creating their build directory. Automatic approval review rejected the execution request with `approval request failed`, without further explanation. I independently verified the census digests and seals, but could not execute the targeted Go tests. No files were edited, no agents were spawned, and no full suites were run.

**READY AFTER FIXES**