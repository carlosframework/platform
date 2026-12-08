| Unit | Verdict | Lines read and basis |
|---|---|---|
| `internal/host/units/carlos-inference-litestream.service:external` | **APPROVE** | Lines 1–104. Only `PartOf=carlos-inference.service` and comments were added. Execution identity, commands, environment, paths and hardening remain unchanged. |
| `internal/host/units/carlos-inference.service:external` | **APPROVE** | Lines 1–102. Only `Wants=carlos-inference-litestream.service` and comments were added. No new root process or tenant-writable input. |
| `internal/appconfig/renderheld.go:renderHeld` | **APPROVE** | Lines 109–153, with `sync.go:611–613` and `configack.go:419–458`. Uses the manifest and route already held; the result changes only the acknowledgement’s identity field. |
| `internal/appconfig/sync.go:finishHost` | **APPROVE** | Lines 807–860. The added decode leaves the existing guarded restart and acknowledgement checks intact. Errors omit the decoded value. |
| `internal/appconfig/syncexec.go:syncExecHostClaimed` | **APPROVE** | Lines 1317–1417. Hostname validation, guarded writes, restart handling and acknowledgement checks remain intact. The added identity supplies no path or execution argument. |
| `apimode_limit.go:apiSession.doLimit` — new | **APPROVE** | Lines 58–78; transport at `auth.go:409–420`. The body is byte-identical to the extracted GET implementation. `file:ReadAll` is a bounded HTTP-body read. Approve frozen `legacy / accepted-legacy`. |
| `internal/appconfig/configack.go:inferenceIdentityFromVar` — new | **APPROVE** | Lines 419–458; decryptor at `crypto.go:269–306`. `Open` decrypts bytes already held. The helper decodes, validates the four identity parts, compares account/app and returns the identity. It neither follows the URL nor retains the JSON `key` field. Approve frozen `legacy / accepted-legacy`. |
| `apimode_limit.go:apiSession.getJSONHeaderLimit` — quiet | **APPROVE** | Lines 48–54. Builds the request and delegates to `doLimit`; no direct scanner read remains. Retirement as quiet correctly accounts for the moved read through the new unit. |

| Envelope | Verdict | Lines read and basis |
|---|---|---|
| `.` | **APPROVE** | `accounts.go:863–878`; `fleets.go:639–658`; `inference_cli.go:21–94`; `inference_console_cmd.go:205–752`; `inference_console_ops.go:26–599`; `apimode_limit.go:24–78`. Console commands use the existing session and bounded HTTP transport. Response data is decoded and printed, not executed or used as local file paths. Previously approved box entry points are unchanged. |
| `internal/appconfig` | **APPROVE** | `configack.go:48–65,114–150,419–458`, plus the three writers above. Schema 2 adds an identity statement; the instance-overlay schema threshold remains 1. No added file/store read or weakened root check. |
| `internal/host` | **APPROVE** | `systemapply.go:835–850,1880–1912,2177–2190`. Apply and rollback retain the maintenance guard, reset both fixed unit names and restart the gateway once. The additional adoption/staging files visible against `09365a4a8` are byte-identical to merged main. |
| `internal/host/units` | **APPROVE** | Both inference service files, in full. Directive comparison confirms exactly the two dependency additions described above; existing isolation is preserved. |
| `internal/inference` | **APPROVE** | `server.go:174–218`; `settle.go:54–151,228–340`; drain interaction at `lifecycle.go:323–415`. Queue changes preserve committed settlements against failed concurrent retries. They add no root input path and remain behind the service’s root refusal. |
| `internal/inferencebox` | **APPROVE** | `env.go:43–88`; `replica.go:35–55`; `replicate.go:64–117,174–264`; `serve.go:25–70,148–195,279–325`. Directory-store support is refused; flush additionally checks the restored copy. Root refusal still precedes database, key, bucket and subprocess operations. |

| Additional census item | Verdict | Lines read and basis |
|---|---|---|
| 9B8: `Server.inferencePublishAttempt` | **APPROVE** | `internal/console/inference_publish.go:584–655`. The sole Put targets constant `authority.Key`, carrying signed bytes and the observed ETag under `policyAttempt`. Correctly `nonrecord / sel:Put`; it writes no instance or sidecar record. |
| 9B8: `var routeDecls` | **APPROVE** | `internal/console/routedecls.go:1233–1259`. Ten route declarations add no record write. Retains `key-site / lit:instances,lit:sidecars`. |
| 9B8: `var linkedPolicies` | **APPROVE** | `internal/console/linkedpolicy.go:292–300`. Three added inference entries refuse linked tokens. Retains `key-site / lit:instances,lit:sidecars`. |
| Claim-authority fixture: `authority.Open` | **APPROVE** | `internal/inference/authority/sign.go:62–91`; publisher at `inference_publish.go:590–608`; recovery at `inference_recover.go:167–196`; fixture explanation at `claim_authority_census_test.go:41–48`. These are signature verification and decoding of already-read bytes, not store constructors. The callers’ host-claim refusal remains enforced. |
| Claim-authority fixture: `claimVersionedReader` | **APPROVE** | `cmd/console/main.go:555–558,2341–2359`, compared with the base’s `serve` block. Extraction preserves the host-claim condition, bucket selection, region precedence, constructor and error handling. |
| Overlay ordering and seals | **APPROVE** | `internal/provision/testdata/plan14-root-reads-chain.tsv:327–331`. Main’s three overlays are unchanged, as is the previously approved inference-box overlay. Recomputed seals confirm the mechanical reseal to `06f304ab…`, followed by inference-console at `4bed4690…`. |

Reviewed commit `972afab4369465e2b242ecf7d8be997d12864eb2` against base `583fac44fb7ef7674d6fd27270c7a3b9c430e1b4`, using `09365a4a8` for the previously approved envelope baseline. This is inference-console census round 1 of 3; inference-box’s prior READY ruling remains the baseline.

Root reach remains bounded:

- The config pass reads the existing manifest using its existing route binding. The new helper performs in-memory decryption, decoding and comparison. Its result changes acknowledgement content, never the acknowledgement key, filesystem path, executable, arguments or environment.
- The JSON `key` field is discarded. Decode errors do not quote the value; decryption errors do not disclose plaintext.
- Apply and rollback invoke fixed systemd unit names after the existing maintenance check. PID 1 retains the same root-controlled unit, environment and credential sources. Both services execute as `carlos-inference`.
- `serve`, `replicate` and `replicate -flush` still reject uid 0 before service I/O.

Independent read-only checks matched all seven current unit source digests, all six envelope hashes, all three 9B8 source digests and all 329 chain seals. The 9B8 layer preserves classifications and inherits the merged-main inventory through inference-box.

The targeted appconfig test did not start: Go attempted to update `go.mod`, which the read-only sandbox refused. No test result is claimed. No full suites ran, `GOCACHE` remained unset, no files were edited and no subagents were used.

P1 findings: none.  
P2 findings: none.  
P3 findings: none.

**READY**