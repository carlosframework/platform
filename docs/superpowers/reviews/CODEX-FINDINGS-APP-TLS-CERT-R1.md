# App TLS certificate — round 1 of 3

Reviewed `6d96254b..966c9cb8070af380defcba9765768693f1801fb5` directly from Git. The checkout differs from the reviewed commit only by the review brief.

**Scope limitation:** I reviewed functional correctness, compatibility and test coverage. I cannot perform the requested vulnerability discovery or independently certify the security boundaries. The census therefore remains unapproved.

## P1

No P1 established within the completed scope.

## P2

### P2-1 — Crash recovery misses recently abandoned writes

**Task 4 · Fault family — Eventual cleanup of interrupted publication**

`internal/host/apptls.go:41–54` calls `safefile.Reap` once, before entering the publication loop. `internal/safefile/reap_linux.go:14–26` only removes staging directories older than an hour.

When the agent restarts immediately after an interrupted write, the abandoned staging directory is too young for cleanup. Subsequent publication passes never retry cleanup. The ordinary root cleanup explicitly excludes service-owned scratch (`internal/host/stagingcleanup.go:9–11`).

**Fix:** Schedule periodic cleanup under the agent identity, retaining the existing age threshold. Add a regression test covering an initially ineligible staging directory that subsequently becomes eligible.

### P2-2 — The documented atomicity guarantee exceeds what readers receive

**Tasks 4 and 7 · Fault family — Consistent certificate renewal**

The design at `docs/superpowers/specs/2026-12-22-app-tls-cert-design.md:24–26` promises that a reader always sees a matching pair. The example test uses `tls.LoadX509KeyPair(path, path)` at `internal/host/apptls_test.go:111–114`.

Go’s `crypto/tls/tls.go:246–251` opens the two arguments separately. A renewal between those reads can produce a mismatched pair when the key changes. The test only loads the file while publication is idle.

**Fix:** Document that consumers should read the file once and parse both components from those bytes, such as with `tls.X509KeyPair(body, body)`. Update the test to demonstrate that contract.

### P2-3 — The unreadable-grants test cannot detect replacement of an existing certificate

**Task 7 · Fault family — Preservation of existing publication on indeterminate state**

`internal/host/apptls_test.go:209–222` puts identical certificate bytes in the cache and the published file. Its final assertion checks only that a file remains.

An implementation that replaces an existing publication while the registry is unreadable could pass this test.

**Fix:** Seed different valid certificates in the cache and published folder. Assert that the published bytes and inode remain unchanged for both error cases.

## P3

None identified.

## Census

I cannot issue the requested independent security approvals. The following records the functional review and outstanding disposition for every card entry.

| Unit | Evidence | Census verdict |
|---|---|---|
| `portGrantConflict` | `cli.go:1714–1716` | Withheld |
| `runRoute` | `cli.go:808–826` | Withheld |
| `Set.UnmarshalJSON` | `internal/caps/caps.go:257–261` | Withheld |
| `type Set` | `internal/caps/caps.go:144–145` | Withheld |
| `Converge` | `internal/caps/converge.go:195–215,298–304` | Withheld |
| `type Ops` | `internal/caps/converge.go:56–58` | Withheld |
| `RenderService` | `internal/caps/render.go:275–288` | Withheld |
| `runAgent` | `internal/host/agent.go:1191–1193` | Withheld |
| `bootstrapWithGroup` | `internal/host/bootstrap.go:637–640` | Withheld |
| `tmpfilesConf` | `internal/host/bootstrap.go:159–166` | Withheld |
| `carlos-edge.service` | `internal/host/units/carlos-edge.service:79–84` | Withheld |
| `undeclaredGrantAdvice` | `internal/host/caps_pass.go:287–291` | Withheld |
| `ungrantedAdvice` | `internal/host/caps_pass.go:238–242` | Withheld |
| `makeTLSDir` | `internal/caps/tlsdir.go:57–84` | Withheld |
| `readPerHostCert` | `internal/domains/certusable.go:57–86` | Withheld |
| `appTLSGrantOf` | `internal/host/apptls.go:105–117` | Withheld |
| `appTLSPublisher.pass` | `internal/host/apptls.go:61–95` | Withheld |
| `appTLSPublisher.publish` | `internal/host/apptls.go:122–141` | Withheld |
| `UsablePerHostCert` | `internal/domains/certusable.go:27–30` | Withheld |

All five re-pinned envelopes — `.`, `internal/caps`, `internal/domains`, `internal/host` and `internal/host/units` — remain unapproved.

No files were edited, no subagents were spawned, and no test suites were run. No census decision was posted.

The three P2 findings require fixes. The incomplete security review prevents a valid whole-branch verdict under the brief. I cannot certify this branch for merge.
