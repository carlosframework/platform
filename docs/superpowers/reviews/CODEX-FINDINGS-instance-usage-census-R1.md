Reviewed `c5cdec97c5c405f03bc975d7c4367d53f3f8b62b` against its merge base with `origin/main`. All census units and envelopes are approved.

| Unit | Verdict | Evidence |
|---|---|---|
| `Edge.serveAssetFar` | APPROVE | [assetcatch.go:1157](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/edge/assetcatch.go:1157): attribution uses the existing asset block’s primary host; serving checks remain unchanged. |
| `runAgent` | APPROVE | [agent.go:1407](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/agent.go:1407): wires the switch and flusher. The existing authority disposition remains appropriate. The new read is addressed below. |
| `statusLoop` | APPROVE | [agent.go:5173](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/agent.go:5173): adds an atomic dropped-bytes count; no new external read. |
| `CollectBox` | APPROVE | [snapshot.go:1349](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/status/snapshot.go:1349): copies that count into the snapshot; no additional authority. |
| `Edge.ServeHTTP` | APPROVE | [edge.go:2772](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/edge/edge.go:2772): passes the already-selected route’s host to metering; routing and admission remain unchanged. |
| `apiSession.getJSONHeaderLimit` | APPROVE | [apimode_limit.go:28](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/apimode_limit.go:28): reads a bounded HTTP response, preserves authentication and moved-console handling, and refuses oversized answers. |
| `countExpiredCanaries`, new location | APPROVE | [canary_count.go:42](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/canary_count.go:42): byte-identical function declaration and body to the original. Forward exclusions, signature verification and unknown-result refusals remain intact. |
| `isCanaryRoute`, new location | APPROVE | [canary_count.go:18](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/canary_count.go:18): byte-identical declaration and body; reads the existing route’s channel. |
| `printUsage` | APPROVE | [usage_cmd.go:177](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/usage_cmd.go:177): parses answer fields and writes formatted output. `ReadAt` is a timestamp field, **not a file read**. |
| `type usageAnswer` | APPROVE | [usage_cmd.go:49](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/usage_cmd.go:49): data declaration only. Its `ReadAt` field performs **no file read**. |
| `apiSession.getJSONHeader`, quiet | APPROVE | [apimode.go:801](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/apimode.go:801): delegates to the reviewed bounded reader with the existing 1 MiB limit. Retirement of its direct read sites is appropriate. |
| `Edge.serveDemoTraffic` | APPROVE | [demo_traffic.go:218](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/edge/demo_traffic.go:218): adds the selected route’s host as a metering argument; no new lookup. |
| `UsageMeter.Record` | APPROVE | [usagemeter.go:88](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/edge/usagemeter.go:88): adds counters in memory using the supplied route’s kind, owner and app; no I/O. |
| `agent.go:countExpiredCanaries`, removed location | APPROVE | The original declaration is removed and explicitly replaced by the independently approved, identical declaration at `canary_count.go:42`. |
| `agent.go:isCanaryRoute`, removed location | APPROVE | The original declaration is removed and explicitly replaced by the independently approved, identical declaration at `canary_count.go:18`. |

The new store read matches the substantive §12 claim. [instance_usage.go:80](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/instance_usage.go:80) constructs usage keys through the segment validator; [instance_usage.go:163](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/instance_usage.go:163) reads and conditionally updates only that key. [instances.go:104](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/usage/instances.go:104) checks version and key identity before merging. Decoded values affect counts and deduplication only; they never supply another path or operation. The loop retains the existing status-store selection and fleet prefix at [usage_loop.go:84](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/usage_loop.go:84). It runs in the agent, whose service uses `User=carlos`.

| Re-pinned envelope | Verdict | Evidence |
|---|---|---|
| `.` | APPROVE | Reviewed the command registration, services-help changes, bounded GET helper and complete usage command. No new privileged execution or weakened response validation. |
| `internal/edge` | APPROVE | Reviewed all four changed production files. Changes add attribution and in-memory counters; existing serving and admission checks remain. |
| `internal/host` | APPROVE | Reviewed agent wiring, the complete flusher, usage-loop changes and both moved functions. New reads and writes remain confined to the usage family. |
| `internal/status` | APPROVE | [snapshot.go:1093](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/status/snapshot.go:1093): adds an optional numeric status field and its assignment. |
| `internal/svcrole` | APPROVE | [svcrole.go:100](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/svcrole/svcrole.go:100), lines 142–214: recognizes Usage, refuses it through `Allow`, and requires explicit admission through `Exactly`. Existing role exclusions remain intact. |
| `internal/usage` | APPROVE | [instances.go:62](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/usage/instances.go:62), lines 62–138: validates usage keys and performs data-only decoding and merging. The new `EdgeFlush.Instances` field is excluded from JSON. |

The record-write inventory is also approved:

| Inventory entry | Verdict | Evidence |
|---|---|---|
| `routeDecls` | APPROVE | [routedecls.go:740](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/routedecls.go:740): adds a gated GET route with explicit roles; no record write. |
| `linkedPolicies` | APPROVE | [linkedpolicy.go:72](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/linkedpolicy.go:72): permits the same usage read. |
| `Edge.serveDemoTraffic` | APPROVE | Only the metering argument changes; its existing `Put` remains unchanged. |
| `Server.putUsageFrom` | APPROVE | [usagefrom.go:195](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/console/usagefrom.go:195): conditional write to the fixed usage attribution key. |
| `instanceFlusher.writePart` | APPROVE | [instance_usage.go:174](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/host/instance_usage.go:174): conditional write to the validated usage-day key. |
| `InstanceFromKey` | APPROVE | [instances.go:17](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/usage/instances.go:17): usage namespace, outside instance records. |
| `InstancesPrefix` | APPROVE | [instances.go:13](/home/paulca/.paseo/worktrees/03ai90xp/instance-usage/internal/usage/instances.go:13): usage namespace, outside instance records. |
| `printUsage` | APPROVE | “instances” is output text; no record key or writer. |

Independently verified the base and all 314 overlay seals, including the card’s final seal, and every changed unit’s source digest. Both canary moves match byte for byte. No files were edited and no test suites were run.

Findings: **P1: none. P2: none. P3: none.**

**READY**