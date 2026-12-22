# Census check: `app-tls-cert`, `a35c18b0..f47383cb`

Every changed unit and re-pinned envelope is approved, with one spec sentence to correct. The checkout is at `f47383cbdc9df231f539a5d6b89fa6b5a2a84c8a` and clean.

**Correction to my round 3 review.** At `a35c18b0`, `TestSameUIDAuditIsCoveredByTheTemplates` should have failed, and I did not run it. My `-run` pattern (`Isolation|…`) did not match its name. The audit would have read the edge's new `ReadWritePaths=-/etc/carlos/tls` entry as the path `-/etc/carlos/tls`, which no template hides. I did not check out the old commit to confirm this. By the brief's definition a failing test is a P1, so my READY verdict at that commit was wrong on that point. The one-line test change in this diff fixes it.

## Units and envelopes

| Item | Verdict | Lines read | Reason |
|---|---|---|---|
| `internal/domains/certusable.go` `ExactHostCert` (not a pinned unit; covered by the envelope) | APPROVE | `certusable.go:1-12, 31-47` | `strings.EqualFold` became `!=`, so the certificate's one name must equal the host byte for byte. Strictly tighter. The host is already lower-case by `validHostShape`. No read changed; `readPerHostCert`'s row is untouched. |
| `internal/host/apptls.go` `appTLSPublisher.publish` | APPROVE | `apptls.go:124-146` | One log string reworded. Same arguments and same branch; the read site only moved offset (`file:ReadFile@454` to `@451`). Disposition and basis unchanged. |
| Envelope `internal/domains` | APPROVE | `certusable.go:1-86` | Only the comparison above and the dropped `strings` import. |
| Envelope `internal/host` | APPROVE | `apptls.go:124-146` | Only the log line. `units_isolation_test.go` is a test file. |
| Overlay, chain line, card | APPROVE | overlay diff (the `publish` row twice, two `@coverage` lines), chain line 440, the card's seal line | Exactly those rows changed. The seal moved from `2fabbe8a…` to `4fbfa657…`, and the chain and card agree. No other unit, disposition or envelope changed. |

Tests run at `f47383cb`, all passing:
- `TestPlan14RootReadCensus`, `TestPlan9B8RecordWriteCensus`, `TestCensusScopeIsTheRootBinary`
- `internal/domains`, whole package
- `TestAppTLS*`, `TestSameUIDAuditIsCoveredByTheTemplates`, `TestNoCarlosUnitReachesInferencePaths`

## The test change

It does not weaken the audit. I read `units_isolation_test.go:367-433`.

- The new line strips the `-` from a written path before comparing it with what the tenant template hides. A `-` in systemd means "skip if missing", not a different path.
- The audit's own `hidden` helper already strips it on the template side (line 379).
- Without the line, an optional path can never match and the audit fails for the wrong reason. With it, the real path `/etc/carlos/tls` is checked and found hidden by `InaccessiblePaths=/etc/carlos` (`carlos-instance@.service:111`).
- No path is exempted and no template is dropped from the check.
- As before, the audit covers only `carlos-instance@.service`. The other templates are held to it by the separate equality tests.

## README and spec against the code

**README (`README.md:1479-1623`): no untrue statement.** I checked each claim against the code:
- nine capability names;
- `tls_cert` needs an operator's grant on the box;
- `CARLOS_TLS_FILE` names one file, key then chain;
- a renewal is swapped in by rename, with no restart;
- the file may be missing at first;
- only a certificate naming exactly the host is handed over, never a wildcard, an alias or an import.

**Spec additions: one sentence is inexact, the rest match.**
- **Inexact (lines 53-55):** "exec-backed instances and their sidecars" run as the agent in its namespace. That is true only of flat ones. A nested exec-backed instance runs in a `carlos-instance@` unit, which hides `/etc/carlos`. The sentence overstates who can read the folders, so it errs on the cautious side; it should say "flat".
- **Loose (lines 72-74):** "loses the bind at once" means when root converges the release that stops declaring it, not at the instant of the ship.
- **Matches:** the agent going by the grant alone (`apptls.go:110-122`), and the rollout and rollback section (`caps.go:116-129`, `caps_pass.go:186-190`).

CENSUS APPROVED for commit f47383cbdc9df231f539a5d6b89fa6b5a2a84c8a
