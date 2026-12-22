P2-1 — **Resolved.** Cleanup now runs on every pass, with a regression test covering an initially young stage (`internal/host/apptls.go:67–74`, `apptls_test.go:240–269`).

P2-2 — **Resolved.** The spec and consumer example now require one read for a matching pair (`2026-12-22-app-tls-cert-design.md:24–28`, `apptls_test.go:114–119`).

P2-3 — **Resolved.** Both unreadable-grant cases now check distinct certificate contents and inode preservation (`internal/host/apptls_test.go:205–237`).

Reviewed commit `3cc96041ab4b0c500bbb969b361dfd45d27ea593` against merge base `4885615f384d0d484648241683a74fc183f12fb3` with `origin/main`.

The verdicts below cover functional correctness and census classification. I cannot independently certify the security boundaries, so entries requiring that determination remain unapproved.

## Census verdicts

| Unit | Verdict | Lines read | Reason |
|---|---|---|---|
| `portGrantConflict` | APPROVE | `cli.go:1707–1716` | Adds the non-exclusive certificate token. |
| `runRoute` | APPROVE | `cli.go:779–826` | Help and usage changes only. |
| `Set.UnmarshalJSON` | APPROVE | `caps/caps.go:116–129,259–262` | Exact-key boolean decoding follows the existing convention. |
| `type Set` | APPROVE | `caps/caps.go:143–145` | Schema-only addition. |
| `Converge` | REJECT | `caps/converge.go:195–215,224–318,1043–1051` | The directory operation's required precondition is insufficiently established. See P1-1. |
| `type Ops` | APPROVE | `caps/converge.go:48–58` | Adds a test seam with a production default. |
| `RenderService` | Withheld | `caps/render.go:148–155,251–292` | Both conditions and constant output confirmed. Independent bind-boundary approval remains outstanding. |
| `runAgent` | APPROVE | `host/agent.go:1191–1193`, `host/savedcopy.go:13–22` | Passes the cache location into the agent loop. |
| `bootstrapWithGroup` | APPROVE | `host/bootstrap.go:634–640` | Stages a constant directory with mode `0750`. |
| `const tmpfilesConf` | APPROVE | `host/bootstrap.go:47,159–166` | Constant directory declaration matches the design. |
| `carlos-edge.service` | Withheld | `host/units/carlos-edge.service:70–84` | Identity and added writable path confirmed. Independent permissions approval remains outstanding. |
| `undeclaredGrantAdvice` | APPROVE | `host/caps_pass.go:287–291` | Two additional diagnostic host references. |
| `ungrantedAdvice` | APPROVE | `host/caps_pass.go:238–242` | Two additional diagnostic host references. |
| `makeTLSDir` | REJECT | `caps/tlsdir.go:36–84`, `caps/tlsdir_unix.go:11–14` | The operation does not establish that its target is a distinct child directory. See P1-1. |
| `readPerHostCert` | APPROVE | `domains/certusable.go:54–86` | Extracts the existing bounded certificate read and key-pair parsing. |
| `appTLSGrantOf` | APPROVE | `host/apptls.go:110–122`, `release/adopt.go:1362–1365,1402–1404` | Distinguishes eligible routes, unreadable grants and absent grants. |
| `appTLSPublisher.pass` | APPROVE | `host/apptls.go:41–100` | Agent-side enumeration, periodic cleanup and preservation on registry failure. |
| `appTLSPublisher.publish` | Withheld | `host/apptls.go:127–146`, `domains/certusable.go:38–52` | Exact-name checks and unchanged-content handling confirmed. Independent private-key disclosure approval remains outstanding. |
| `UsablePerHostCert` | APPROVE | `domains/certusable.go:27–30,50–52` | Direct reads moved into the extracted helper. Quiet disposition fits. |

Paths beginning `caps/`, `domains/`, `host/` and `release/` are relative to `internal/`.

### Re-pinned envelopes

| Envelope | Verdict | Lines read | Reason |
|---|---|---|---|
| `.` | APPROVE | `cli.go:779–826,1707–1716` | Changes limited to help and grant classification. |
| `internal/caps` | REJECT | `caps.go:116–145,259–262`, `grants.go:49–273`, `converge.go:195–318,1043–1051`, `render.go:275–288`, `tlsdir.go:13–84` | Contains P1-1. |
| `internal/domains` | Withheld | `certusable.go:13–86`, `claims.go:971–981` | Functional extraction and exact-name predicate confirmed. Independent disclosure review remains outstanding. |
| `internal/host` | Withheld | `agent.go:1191–1193`, `savedcopy.go:13–22`, `apptls.go:20–177`, `bootstrap.go:159–166,634–640`, `caps_pass.go:238–242,287–291` | Agent publication and bootstrap wiring confirmed. Dependent security approvals remain outstanding. |
| `internal/host/units` | Withheld | `carlos-edge.service:70–84`, `carlos-app@.service:51–59`, `carlos-instance@.service:40–41,100–111`, `carlos-inference.service:62–72`, `carlos-inference-litestream.service:64–75` | Unit identities and namespace declarations inspected. Independent reader-isolation approval remains outstanding. |

### Record-write census

**APPROVE** — `internal/provision/app_tls_cert_census_test.go:12–33` and `plan9_b8_census_test.go:368–370`. Exactly three existing entries are re-pinned. Class and kinds are checked for equality, missing entries cause failure, and no record writer is added.

## Findings

### P1-1 — Certificate directory target must be a distinct child

**Fault family — Directory ownership and path confinement.**

`internal/caps/tlsdir.go:57–83` relies on the hostname precondition supplied by `internal/caps/converge.go:1046–1051`. The current predicate does not establish the distinct-child property required by the directory operation.

**Fix:** Enforce a validated hostname and a distinct immediate-child target before performing any directory mutation. Add regression coverage proving that invalid inputs leave the parent’s ownership and permissions unchanged.

### P2

No additional functional findings.

### P3

None identified.

Round 2 contains a P1. The affected entries require correction, and the withheld security decisions require an independent reviewer before merge.

No files were edited, no agents were spawned, no tests were run, and no verdict was posted externally.

**CENSUS REJECTED**
