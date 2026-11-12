Round 1 P1 — **Resolved:** root execution stops before monitor reads or store access; root-run agents skip verification-record reads and writes.

Round 1 P2 — **Resolved:** `readStrict` requires a second decode to return `io.EOF`, rejecting trailing delimiters and malformed suffixes.

Reviewed `01d6ca78..132dc89a94d71a248780c46569fa0b48d4ec50c9`, census round 2 of 3. **No outstanding P1, P2 or P3 findings.**

| Unit | Verdict | Evidence and basis |
|---|---|---|
| `host.armPhase1` | Approve | [movespass.go:576](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/movespass.go:576): removal uses `cfg.Box`; existing authority retained. |
| Hibernate-verify service `external` | Approve | [service:39](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/units/carlos-hibernate-verify.service:39): executable, environment, `User=carlos` and sandbox directives unchanged. |
| `EmptyInstallationCensus.checkLocal` | Approve | [empty_census.go:224](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/hostbox/empty_census.go:224): exact stage classification; surrounding refusals retained. |
| `censusRule.check` | Approve | [empty_census.go:335](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/hostbox/empty_census.go:335): stage parent must be a real directory. |
| `CheckMigrationRoots` | Approve | [migration_census_linux.go:96](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/hostbox/migration_census_linux.go:96): same bounded stage check, with refusal reporting preserved. |
| `host.runAgent` | Approve | [agent.go:1270](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/agent.go:1270): shared duty view preserves existing registry authority; assignment writer has a root guard. |
| `boxself.Read` | Approve | [boxself.go:171](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxself/boxself.go:171): bounded, validated identity read; its production caller refuses root first. |
| `boxself.ReadFile` | Approve | [boxself.go:273](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxself/boxself.go:273): delegates bounded, no-follow I/O. |
| `boxself.ReadFresh` | Approve | [boxself.go:189](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxself/boxself.go:189): age and future-skew checks; production use is behind the root refusal. |
| `boxself.readStrict` | Approve | [boxself.go:289](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxself/boxself.go:289): unknown fields rejected; second decode requires EOF. |
| `boxself.readFile` | Approve | [io_linux.go:21](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxself/io_linux.go:21): pinned regular-file read, single-link check and size cap. |
| `boxself.writeFile` | Approve | [io_linux.go:49](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxself/io_linux.go:49): no-follow directory access and staged replacement; no target traversal. |
| `host.dataDirFrom` | Approve | [agent.go:220](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/agent.go:220): existing environment/default selection moved unchanged. |
| `computeAssignment` | Approve | [verifyassign.go:61](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/verifyassign.go:61): assignment derives from existing registry and serving-view inputs. |
| `dutyView` | Approve | [verifyassign.go:32](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/verifyassign.go:32): existing sidecar refusal and projections preserved. |
| `runVerifyAssign` | Approve | [verifyassign.go:99](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/verifyassign.go:99): registry-derived assignment; production loop refuses root before listing or writing. |
| `censusStageCheck` | Approve | [empty_census.go:369](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/hostbox/empty_census.go:369): no-follow, bounded directory listing; accepts only empty stages or one regular `data` entry; never reads contents. |
| `metrics.ReadVerify` | Approve | [verify.go:58](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/metrics/verify.go:58): bounded parsing into alert readings; production caller is guarded by `newVerifyWatch`. |
| `hibernateRun.run` | Approve | [ops.go:410](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/ops/ops.go:410): root refusal precedes monitor, deployment-store and registry operations. |
| `parseHibernateVerifyFlagsTo` | Approve | [ops.go:303](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/ops/ops.go:303): flag parsing; no new external read. |
| `safefile.ReapStages` | Approve | [reap_linux.go:40](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/safefile/reap_linux.go:40): bounded direct-child listing; existing ownership, age, type and anchored-removal checks retained. |
| `host.dataDir` — quiet | Approve retirement | [agent.go:217](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/agent.go:217): literals moved to the separately inventoried helper. |
| `runHibernateVerify` — quiet | Approve retirement | [ops.go:331](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/ops/ops.go:331): direct registry read moved to `hibernateRun.run`; effective UID supplies its root guard. |
| `HibernatingHosts` | Approve | [hibernate_verify.go:59](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/ops/hibernate_verify.go:59): existing selection retained; account/app copied for identity checks. |

| Envelope | Verdict | Evidence and basis |
|---|---|---|
| `internal/activator` | Approve | [haduties.go:401](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/activator/haduties.go:401): hashing extracted without changing selection. |
| `internal/alerting` | Approve | [ruletext.go:73](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/alerting/ruletext.go:73): rule text and numeric reason mapping; no new authority. |
| `internal/boxchoice` | Approve | [hrw.go:15](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxchoice/hrw.go:15): existing hash algorithm preserved. |
| `internal/boxself` | Approve | [boxself.go:289](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxself/boxself.go:289), [io_linux.go:21](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/boxself/io_linux.go:21): strict framing and bounded no-follow I/O; root consumers excluded. |
| `internal/dbreads` | Approve | [identity.go:29](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/dbreads/identity.go:29): shared identity bracket preserves incarnation, placement, class and move refusals. |
| `internal/dbverify` | Approve | [dbverify.go:297](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/dbverify/dbverify.go:297): validated per-box keys; existing CAS behavior retained. |
| `internal/host` | Approve | [agententry.go:61](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/agententry.go:61), [metrics_loop.go:634](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/metrics_loop.go:634), [bootstrap.go:184](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/bootstrap.go:184): root monitor access disabled; timer runs the existing unprivileged service; move hook uses the box’s configured identity. |
| `internal/host/units` | Approve | [service:49](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/host/units/carlos-hibernate-verify.service:49): `User=carlos` and existing restrictions retained. |
| `internal/hostbox` | Approve | [empty_census.go:369](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/hostbox/empty_census.go:369): narrow stage-metadata classification; no content consumption. |
| `internal/hostops` | Approve | [mutation_classifier.go:64](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/hostops/mutation_classifier.go:64): verification family remains non-app; delete permission not added. |
| `internal/lease` | Approve | [check.go:149](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/lease/check.go:149): pinned scratch restore, cancellation-aware check and cleanup; zero-target restore behavior preserved. |
| `internal/metrics` | Approve | [verify.go:58](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/metrics/verify.go:58): bounded record parsing and alert evaluation; root caller disabled. |
| `internal/moves` | Approve | [offline.go:72](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/moves/offline.go:72): manifest description only. |
| `internal/ops` | Approve | [ops.go:416](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/ops/ops.go:416), [hibernate_verify.go:330](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/ops/hibernate_verify.go:330): root refusal closes the monitor trust boundary; drill retains identity checks and private scratch handling. |
| `internal/release` | Approve | [changeindex.go:92](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/release/changeindex.go:92): per-box generation scope restricted to the intended key depth. |
| `internal/safefile` | Approve | [reap_linux.go:40](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/safefile/reap_linux.go:40): exact stage names and existing constrained cleanup. |

The three record-write inventory reasons match their diffs:

| Unit | Verdict | Evidence |
|---|---|---|
| `dbverify.Publish` | Approve `nonrecord / sel:Put` | [dbverify.go:334](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/dbverify/dbverify.go:334): validated control key; same three-attempt Get/CAS Put. |
| `dbverify.RemoveHost` | Approve `nonrecord / sel:Put` | [dbverify.go:297](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/dbverify/dbverify.go:297): read/delete/write remains inside each CAS attempt and confined to the supplied box key. |
| `moves.OfflineManifest` | Approve `reference / lit:instances` | [offline.go:72](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/member-backups-2a/internal/moves/offline.go:72): only the verification-key description changes. |

Verified 3,936 inventory fingerprints and 171 cumulative seals, ending at `3c417644d5e0f91936a79d2a62259f6de38a3324743cd88c2e246a68b0bf9224`.

Targeted census and regression tests **could not start**: the read-only sandbox blocked Go’s build-directory creation. This is a source-review approval, not a test-pass claim. `GOCACHE` remained unset. No files were edited, no subagents spawned, and no full suites run.

READY