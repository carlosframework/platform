Reviewed `09365a4a8656d1d5a6274c9aa6c9343dafa38864` against `7635c7d885f00c06c1def60362b6f3bf54f31bbc`, following the brief at `d4db9368657ead3f5f29c03fc9f90acb28fcda61`. Round 1 of 3. References below are to the reviewed source.

| Changed unit | Verdict | Lines read and basis |
|---|---|---|
| `infra/modules/deployment-buckets/main.tf:external` | APPROVE | 32–36, 130–163: lifecycle changes confined to `inference/`; no IAM change or expiry of current replica objects. |
| `infra/modules/deployment-buckets/tests/media_results.tftest.hcl:external` | APPROVE | 45–57: updates the expected rule count and names; mock-provider test. |
| `internal/host/bootstrap.go:bootstrapWithGroup` | APPROVE | 491–804, especially 588–601, 692–748, 777–786: constant directories and configuration; existing guarded creation and startup sequence retained. |
| `internal/host/bootstrap.go:const tmpfilesConf` | APPROVE | 79–148, especially 127–138: two fixed directory entries; no recursive operation or child-file input. |
| `internal/host/bootstrap.go:privilegedPlan` | APPROVE | 837–852; dispatch at 860–893: fixed `useradd` arguments; existing ownership walks do not reach inference storage. |
| `internal/host/claimunit_template.go:const claimBoundTemplate` | APPROVE | 3–66, especially 35: adds three optional hides; removes no restriction. |
| `internal/host/demo_units/demo.conf:external` | APPROVE | 1–11: reset retains existing entries and adds the inference hides. |
| `internal/host/systemapply.go:systemApplier.install` | APPROVE | 708–865; helper 1899–1909: adds guarded restarts of constant unit names; no new input controls installation acceptance. |
| `internal/host/units/carlos-dbread@.service:external` | APPROVE | 28: optional hides only. |
| `internal/host/units/carlos-demo-build-gvisor@.service:external` | APPROVE | 44–45: optional key-directory hide; `/run` and `/var` remain emptied. |
| `internal/host/units/carlos-demo-build@.service:external` | APPROVE | 36–38: optional hides only. |
| `internal/host/units/carlos-instance-cmd@.service:external` | APPROVE | 86–92: optional hides only. |
| `internal/host/units/carlos-instance-gen@.service:external` | APPROVE | 78–84: optional hides only. |
| `internal/host/units/carlos-instance-gvisor-probe.service:external` | APPROVE | 43–44: matches the gVisor hardening value; empty `/run` and `/var` retained. |
| `internal/host/units/carlos-instance-gvisor@.service:external` | APPROVE | 42–43: matches the gVisor hardening value; empty `/run` and `/var` retained. |
| `internal/host/units/carlos-instance-probe.service:external` | APPROVE | 70–76: optional hides only. |
| `internal/host/units/carlos-instance-seed@.service:external` | APPROVE | 96–102: optional hides only. |
| `internal/host/units/carlos-instance-sidecar@.service:external` | APPROVE | 105–111: optional hides only. |
| `internal/host/units/carlos-instance-tty@.service:external` | APPROVE | 90–96: optional hides only. |
| `internal/host/units/carlos-instance@.service:external` | APPROVE | 105–111: optional hides only. |
| `internal/ops/ops.go:runLitestream` | APPROVE | 123–231, especially 181–182 and 216–223: renderer arguments and version-check behavior preserved. |

For the new units below, **APPROVE includes approval of the proposed `legacy / accepted-legacy`, frozen disposition**. Gateway I/O is reached only after the production entry point rejects uid 0. Scanner matches that are declarations, fields, or pure functions are identified separately.

| New unit | Verdict | Lines read and basis |
|---|---|---|
| `inference_box.go:runInferenceReplicate` | APPROVE | 49–97: supplies real euid; both branches reach the root refusal before their I/O. |
| `inference_box_unix.go:execInferenceReplicator` | APPROVE | 9–11; caller `replicate.go:64–117`: exec receives the constant litestream executable after the refusal. |
| `infra/modules/deployment-buckets/tests/inference_replica.tftest.hcl:external` | APPROVE | 1–39: mock-provider plan assertions only. |
| `internal/host/units/carlos-inference-litestream.service:external` | APPROVE | 35–97: fixed executable and configuration paths; unprivileged start and stop; no privileged prefix. |
| `internal/host/units/carlos-inference.service:external` | APPROVE | 43–97: fixed executable and configuration paths; dedicated uid; protected runtime directory. |
| `internal/inference/admit.go:newRequestID` | APPROVE | 227–231: `crypto/rand.Read`; no application-controlled file read. |
| `internal/inference/admit.go:readBody` | APPROVE | 139–151: bounded HTTP request-body read in the gateway. |
| `internal/inference/authority/heartbeat.go:Reader.heartbeat` | APPROVE | 93–120: `ReadAt` is a field assignment; heartbeat publication remains non-root. |
| `internal/inference/authority/heartbeat.go:type Heartbeat` | APPROVE | 32–51: `ReadAt` is a JSON-bearing struct field, not I/O. |
| `internal/inference/authority/sign.go:Open` | APPROVE | 62–91: bounded signature verification, decoding and validation; no file open. |
| `internal/inference/authority/sign.go:Verify` | APPROVE | 96–108: calls that signature verifier and checks expiry and clock skew. |
| `internal/inference/creds/creds.go:randomHex16` | APPROVE | 121–127: cryptographic random bytes only. |
| `internal/inference/creds/creds.go:randomSecret` | APPROVE | 129–135: cryptographic random bytes only. |
| `internal/inference/grants.go:Server.readBody` | APPROVE | 250–260: bounded HTTP request-body read in the gateway. |
| `internal/inference/relay.go:Server.readResponse` | APPROVE | 498–529: bounded retained vendor response; oversized response discarded under the pump’s lifetime. |
| `internal/inference/relay.go:idleReader.Read` | APPROVE | 313–325: vendor-body read with an idle timer; no root caller. |
| `internal/inference/store/accounts.go:Store.ApplyCredit` | APPROVE | 135–197: parameterized queries and transaction against the gateway database. |
| `internal/inference/store/accounts.go:Store.Available` | APPROVE | 236–252: gateway database query. |
| `internal/inference/store/accounts.go:Store.Currency` | APPROVE | 221–231: gateway database query. |
| `internal/inference/store/accounts.go:Store.RecordRevision` | APPROVE | 269–289: gateway database query and guarded revision update. |
| `internal/inference/store/accounts.go:Store.RestoreFacts` | APPROVE | 398–418: gateway database reads used to assemble evidence. |
| `internal/inference/store/accounts.go:Store.SeenRevision` | APPROVE | 255–264: gateway database query with negative-value refusal. |
| `internal/inference/store/accounts.go:Store.eachRow` | APPROVE | 459–471: context-bearing query helper; rows closed and errors returned. |
| `internal/inference/store/accounts.go:accountCurrency` | APPROVE | 88–94: parameterized transaction query. |
| `internal/inference/store/grants.go:Store.AddToken` | APPROVE | 241–290: gateway database transaction; no filesystem or root authority. |
| `internal/inference/store/grants.go:Store.CreateGrant` | APPROVE | 191–230: gateway database transaction. |
| `internal/inference/store/grants.go:Store.Grant` | APPROVE | 392–430: parameterized gateway database query. |
| `internal/inference/store/grants.go:Store.LiveGrants` | APPROVE | 435–470: gateway database query. |
| `internal/inference/store/grants.go:Store.RevokeGrant` | APPROVE | 296–324: gateway database transaction. |
| `internal/inference/store/grants.go:Store.Usage` | APPROVE | 487–524: validated grouping and parameterized gateway database query. |
| `internal/inference/store/holds.go:Store.MarkFirstByte` | APPROVE | 267–289: gateway database transaction. |
| `internal/inference/store/holds.go:Store.OpenHold` | APPROVE | 167–253: gateway database transaction; no root caller. |
| `internal/inference/store/holds.go:Store.RequestState` | APPROVE | 555–563: parameterized gateway database query. |
| `internal/inference/store/holds.go:Store.holdRows` | APPROVE | 576–596: context-bearing gateway query helper. |
| `internal/inference/store/holds.go:debit` | APPROVE | 496–527: parameterized transaction queries and arithmetic checks. |
| `internal/inference/store/holds.go:readHold` | APPROVE | 354–380: gateway database query. |
| `internal/inference/store/holds.go:readSettlement` | APPROVE | 325–349: gateway database query. |
| `internal/inference/store/store.go:Check` | APPROVE | 715–762: database and sidecar checks, reached by non-root service paths. |
| `internal/inference/store/store.go:Open` | APPROVE | 167–271: database creation/open and sidecar handling occur after the root refusal. |
| `internal/inference/store/store.go:Store.RestorePending` | APPROVE | 659–665: gateway database query. |
| `internal/inference/store/store.go:newMarker` | APPROVE | 491–497: cryptographic random bytes only. |
| `internal/inference/store/store.go:readHome` | APPROVE | 423–435: gateway database query. |
| `internal/inference/store/store.go:readSidecar` | APPROVE | 462–469: 1 KiB-bounded read beside the gateway database; no root caller. |
| `internal/inference/store/store.go:type queryer` | APPROVE | 417–419: interface declaration, not an executed query. |
| `internal/inference/usage.go:usageQuery` | APPROVE | 90–117: `r.URL.Query()` parses a request URL; no database or filesystem read. |
| `internal/inference/vendor/http.go:refusal` | APPROVE | 214–223: bounded vendor error-body read and drain; non-root. |
| `internal/inferencebox/control.go:Control.check` | APPROVE | 215–234: gateway checks its socket directory and listener placement. |
| `internal/inferencebox/ensure.go:EnsureDatabase` | APPROVE | 47–80: gateway-owned database lookup, stale-file cleanup and replica listing; non-root. |
| `internal/inferencebox/ensure.go:restoreInto` | APPROVE | 84–135: private temporary config, constant litestream command and restored-file installation; non-root. |
| `internal/inferencebox/ensure.go:syncFile` | APPROVE | 137–147: opens the service’s file for fsync; no root caller. |
| `internal/inferencebox/evidence.go:Evidence.readObject` | APPROVE | 143–176: bounded bucket request followed by `authority.Verify/Open`; `Open` is signature verification. |
| `internal/inferencebox/gate.go:Confirmed` | APPROVE | 25–37: service-side database lookup and check; root uses the socket instead. |
| `internal/inferencebox/keyfile.go:KeyFile.recheck` | APPROVE | 216–234: non-root key-file polling and checked reload. |
| `internal/inferencebox/keyfile.go:readKeyFile` | APPROVE | 293–343: exact regular-file mode, same-file check, root/group ownership check and bounded read. |
| `internal/inferencebox/replica.go:ReadWriteSeq` | APPROVE | 83–106: non-root read-only database connection and transaction. |
| `internal/inferencebox/replica.go:tempDBName` | APPROVE | 111–117: cryptographic random suffix, not a file read. |
| `internal/inferencebox/replica.go:writeConfig` | APPROVE | 136–149: exclusive 0600 creation in the service’s runtime directory; non-root. |
| `internal/inferencebox/replicate.go:Replicate` | APPROVE | 64–117: root refusal precedes version execution, database checks, config writing and exec. |
| `internal/inferencebox/replicate.go:type ReplicateDeps` | APPROVE | 18–27: `Exec` is a function field declaration. |
| `internal/inferencebox/serve.go:DefaultServeDeps` | APPROVE | 121–190: constructs callbacks; `store.Open` is a function value. Constructing these dependencies as root does not invoke their I/O. |
| `internal/inferencebox/serve.go:RunCommand` | APPROVE | 194–196; callers `ensure.go:107`, `replicate.go:238`: constant litestream command, reached only after root refusal. |
| `internal/inferencebox/serve.go:deployBucket.Get` | APPROVE | 525–539: bounded deployment-object read; non-root. |
| `internal/ops/litestream.go:LitestreamVersionOutput` | APPROVE | 101–107: unchanged command body under its exported name; existing root caller retains its previous arguments and check. |

| Removed unit | Verdict | Lines read and basis |
|---|---|---|
| `internal/ops/litestream.go:litestreamVersionOutput` | APPROVE | Base 101–107 and tip 101–107; caller `ops.go:216`: the old declaration is absent, and its complete replacement is explicitly accounted for by the approved new unit. No check was deleted. |

| Envelope | Verdict | Changed source examined and basis |
|---|---|---|
| `.` | APPROVE | `commands.go:159`; `inference_cli.go:17–58`; `inference_box.go:34–137`; `inference_box_unix.go:9–11`: command registration, refusal paths and fixed-socket confirmation client. |
| `infra/modules/deployment-buckets` | APPROVE | `main.tf:32–36,130–163`: prefix-scoped lifecycle additions; existing policies unchanged. |
| `infra/modules/deployment-buckets/tests` | APPROVE | `inference_replica.tftest.hcl:1–39`; `media_results.tftest.hcl:45–57`: mock-provider assertions. |
| `internal/execsandbox` | APPROVE | `hardening.go:191–202`: adds the optional inference key-directory hide; existing empty-tree protections retained. |
| `internal/host` | APPROVE | `bootstrap.go:60–158,208–308,491–804,837–893`; `claimunit_template.go:35`; `systemapply.go:841–845,1899–1909,2185–2187`: fixed provisioning inputs, guarded restarts and additive isolation. |
| `internal/host/demo_units` | APPROVE | `demo.conf:1–11`: additive optional hides after the existing reset. |
| `internal/host/units` | APPROVE | Both new service files in full and every changed template line listed above: no tenant-writable execution/configuration source introduced. |
| `internal/inference` | APPROVE | New server, admission, grant, lifecycle, relay, settlement, gate, flight, downstream, readiness, static-authority and usage functions: service-side HTTP and database operations; no alternate root entry point or initialization I/O. Relevant entry and dispatch: `server.go:174–218,363–412`; reads: `admit.go:139–151`, `grants.go:250–260`, `relay.go:320–325,498–529`. |
| `internal/inference/authority` | APPROVE | `object.go:139–605`; `sign.go:29–108`; `reader.go:233–691`; `fold.go:49–318`; `heartbeat.go:25–297`; `view.go:43–239`: verified authority handling and gateway-state operations; heartbeat writes remain confined to their validated prefix. |
| `internal/inference/creds` | APPROVE | `creds.go:55–135`: credential parsing, hashing, comparison and randomness; no filesystem or root authority. |
| `internal/inference/store` | APPROVE | `store.go:152–766`, `accounts.go:42–471`, `grants.go:103–567`, `holds.go:71–596`, `money.go:41–202`: database operations belong to the service; root’s evidence rendering reaches only pure amount formatting. |
| `internal/inference/vendor` | APPROVE | `http.go:68–293`; `vendor.go:24–66`: configured vendor HTTP requests, bounded error reads and refusal of redirects; no root caller. |
| `internal/inference/wire` | APPROVE | `parse.go:66–666`, `message.go:51–247`, `upstream.go:95–240`, `sse.go:40–231`, `errors.go:46–135`: parsing, encoding and HTTP-body handling; no filesystem or process execution. |
| `internal/inferencebox` | APPROVE | Service wiring, restore, replication, key handling, evidence and control functions examined. Root reach is confined to confirmation transport/rendering: `confirm.go:45–178`, `printout.go:27–333`; service I/O is behind `env.go:54–57`. |
| `internal/managedboot` | APPROVE | `units.go:29–58,176–195`: new services remain default-gated workloads; maintenance allowlist is unchanged. |
| `internal/ops` | APPROVE | `litestream.go:101–256`; `ops.go:181–223`: helper rename preserves execution behavior; renderer preserves box-wide output and replica-key construction. |

| 9B8 site | Verdict | Basis |
|---|---|---|
| `bootstrap.go:bootstrapWithGroup` | APPROVE | Retains `key-site / lit:instances`; additions stage fixed directories and configuration, not records. |
| `bootstrap.go:const tmpfilesConf` | APPROVE | Retains `key-site / lit:instances`; two directory rules add no record write. |
| `claimunit_template.go:const claimBoundTemplate` | APPROVE | Retains `key-site / lit:instances`; only optional hides change. |
| `authority/heartbeat.go:Reader.writeHeartbeat` | APPROVE | 277–296: both Put calls use `HeartbeatKey(r.box)`; `reader.go:241–247` validates the box label. Correctly `nonrecord`. |
| `authority/reader.go:type Bucket` | APPROVE | 33–39: interface for the heartbeat writer; no additional production Put caller. Correctly `nonrecord`. |
| `inferencebox/serve.go:deployBucket.Put` | APPROVE | 541–546: forwards that heartbeat write and maps CAS conflicts; adds no record-key construction. Correctly `nonrecord`. |

Root-reach conclusions:

- `serve`, `replicate` and `replicate -flush` reject uid 0 before service I/O. Root can construct dependency callbacks and parse arguments, but does not invoke the database, key, bucket or litestream operations behind them.
- `restore confirm` connects to the fixed socket through `unixdial.Checked`. Its parent is a 0700 runtime directory owned by `carlos-inference`; ordinary tenants and the box agent cannot bind there. The gateway additionally checks client uid through `SO_PEERCRED`. Root bounds response headers, body decoding and request time. Reply fields affect printed output and exit status; they do not supply filesystem paths, executable arguments or an automatic confirmation. `renderEvidence` passes external strings through `shown`.
- PID 1 reads root-controlled unit files, `/etc/carlos/host.env`, the optional credentials bind source and the vendor-key condition. Both services run their commands as `carlos-inference`, without `+` or `!`. Neither introduces a bind or environment source under `/data` or `/run/carlos`.
- The new provisioning paths have root-controlled parents. Bootstrap uses descriptor-based, no-symlink directory traversal (`bootstrapfs_linux.go:16–62`). The tmpfiles entries are fixed, nonrecursive `d` rules with no cleanup age; owning the database directory does not let the gateway replace its entry in `/var/lib`, and root does not traverse its children through these additions.
- `restartInference` checks group maintenance before either unit operation. A refusal skips the restarts; reset-failed errors are ignored, and restart errors are logged and swallowed. Neither error becomes permission to bypass the guard.
- The box-wide litestream renderer remains byte-equivalent by source comparison: identical header, ordering, snapshot settings, replica URL construction and optional region. The exported version helper retains its original body and caller check.

P1 findings: none.  
P2 findings: none.  
P3 findings: none.

All 84 current unit source digests matched the reviewed commit. The envelope source changes were reviewed, but mechanical envelope recomputation was blocked because `go list` could not create its work directory in the read-only sandbox. No test suites were run, no files were edited, and no subagents were used.

**READY**