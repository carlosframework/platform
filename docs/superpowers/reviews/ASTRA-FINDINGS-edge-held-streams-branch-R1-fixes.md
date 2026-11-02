Reviewed `e8e38fa6..40de9638711b5a727df229b42bd424aa00814e4f`, within round 1. No P1 findings. One P2 remains open.

1. **P2-3 — NOT ADDRESSED completely: the startup-gate witness does not establish that admission waited.**  
   At [heldlegs_test.go:233](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/activator/heldlegs_test.go:233), the test starts a goroutine, checks its result channel without blocking, then immediately opens the gate at line 249. The goroutine can first run after the gate opens. Its successful return therefore cannot prove it waited. Line 266 then derives “waited” from the test case’s `c.waits` flag rather than observed behavior.

   **Failure scenario:** removing the startup wait can pass this case whenever the admission goroutine starts after `close(gate)`. The test’s claim that it proves waiting is unsupported.

   **Fix:** synchronize on the admission call actually reaching the startup wait before opening the gate, using a deterministic blocking witness. Verify that removing the wait fails the test. **Fault family:** reliable admission witnesses under CI load.

   The other parts are addressed: the generous commit interval is at [heldstream_test.go:32](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream_test.go:32), and deadline assertions now inspect the failed write’s armed deadline at [heldstream_test.go:617](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream_test.go:617).

2. **P2-1 — ADDRESSED.**  
   The reload-close branch commits an event-stream response before returning when no response exists: [heldstream.go:470](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream.go:470). The controlled after-map-check witness verifies status, content type, cache policy, EOF and close reason: [heldstream_test.go:831](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream_test.go:831).

3. **P2-2 — ADDRESSED.**  
   Each leg receives a fresh outcome at [heldstream.go:624](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream.go:624). Attribution is copied into channel messages on the proxy goroutine, then applied by the stream task. Retired and cancelled heads are excluded. The overlapping-leg witness checks distinct outcomes at [heldstream_test.go:856](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream_test.go:856).

4. **P2-4 — ADDRESSED.**  
   The new tunnel witness returns an explicitly cacheable finite response, waits for hub serving to finish, checks the exact cache key and empty cache, and confirms both requests reached the box: [tunnel_e2e_test.go:332](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/tunnel_e2e_test.go:332), [403](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/tunnel_e2e_test.go:403).

5. **P3, Activator interface comments — ADDRESSED.**  
   The comments now distinguish immediate admissibility, notification of an independently completed wake, and non-waking admission: [edge.go:96](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/edge.go:96).

**CI stop-race item — ADDRESSED; unused connections are a P3 follow-up.**

The diagnosis is supported by the reported reproductions and the installed Go source. [`Server.closeIdleConns`:3227](/home/paulca/.local/go-dist/src/net/http/server.go:3227) retains requestless `StateNew` connections for over five seconds. [`Transport.dialConnFor`:1648](/home/paulca/.local/go-dist/src/net/http/transport.go:1648) can pool a successful connection whose waiting request no longer receives it. The precise cancelled-dial origin remains an inference; the child instrumentation directly supports the requestless-connection explanation.

The revised admission assertions observe registration under the activator lock, which is stronger evidence than child handler-start timestamps: [heldstream_e2e_test.go:832](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/activator/heldstream_e2e_test.go:832). The revised drain assertions still reject slow `/live` completion and shutdown errors: [904](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/activator/heldstream_e2e_test.go:904). The separate open-stream cancellation witness retains its total-drain bound: [574](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/activator/heldstream_e2e_test.go:574).

Together these retain G5/Review Focus 3 coverage. The relaxed total duration accommodates ordinary HTTP shutdown behavior; it does not permit an uncancelled held handler. Closing unused connections during generation retirement is a worthwhile P3 transport follow-up, not a demonstrated breach of G5’s cancellation-before-signal invariant.

No additional P1/P2 production breakage was found in the fix diff.

The census changes preserve existing read authority:

| Changed unit or envelope | Verdict | Evidence |
|---|---|---|
| `Edge.serveHeld` | APPROVE | [heldstream.go:309](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream.go:309): existing map check retained; added hook is nil in production. |
| `readHeldLeg` | APPROVE | [heldstream.go:959](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream.go:959): attribution travels in memory; existing pipe read remains unchanged. |
| `internal/edge` envelope | APPROVE | [heldstream.go:470](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream.go:470), [624](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream.go:624), [734](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream.go:734), [917](/home/paulca/.paseo/worktrees/03ai90xp/edge-held-streams-432/internal/edge/heldstream.go:917), and interface comments: response handling and isolated in-memory attribution; no new root input or weakened authority check. |

`git diff --check` passed. Targeted tests could not start because the sandbox refused Go’s work-directory creation with `read-only file system`. No files were edited, subagents spawned, or full suites run.

OPEN (P2-3: deterministic startup-wait witness)  
CENSUS APPROVED