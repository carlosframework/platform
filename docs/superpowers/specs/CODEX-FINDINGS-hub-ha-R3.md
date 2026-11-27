Reviewed rev 3 at `e81d2798cc6fb75b015107395fa9f2aca488d79e` against the cited code. No files changed. **One P1 and one P2 remain; no additional new findings.**

| Round-2 finding | Disposition | Evidence |
|---|---|---|
| R1-1 — Fleet alternatives reject booting hubs | **CLOSED** | [§3.3:99](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/docs/superpowers/specs/2026-11-25-hub-ha-design.md:99) explicitly replaces tenant-holder eligibility with the fleet rule. §4.11 assigns booting-hub and flat-region tests. Handover is cut. |
| R1-2 — Final connection failure closes a stalled body | **PARTLY — P2** | [§3.5:130](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/docs/superpowers/specs/2026-11-25-hub-ha-design.md:130) prevents the transport from closing the inbound body and permits the 503 to flush. Its assertion that the server then closes the connection without waiting on the body is incorrect; bounded cleanup remains missing. See below. |
| R1-4 — Revocation freshness | **CLOSED under the narrowed H-1** | [§4.4:216](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/docs/superpowers/specs/2026-11-25-hub-ha-design.md:216) requires acknowledgements from every hub in the signed set, retries unacknowledged hubs, and keeps revocation pending. Removal explicitly changes that set. No lease or change-index freshness is relied upon. |
| R1-6 — Stale-hub reachability | **PARTLY — P1** | The floor gate and removal of handover close the pre-floor and encoding cases. However, [H-3:274](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/docs/superpowers/specs/2026-11-25-hub-ha-design.md:274) still promises service when the surviving hub’s claim has not reached the sender. The fallback cannot discover that hub within the stated budget. See below. |
| R2-new-1 — Switching destinations inside a pooled transport | **CLOSED** | [§3.5:127](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/docs/superpowers/specs/2026-11-25-hub-ha-design.md:127) fixes the dial destination. §4.5 switches through the attempt layer, which releases the first admission slot before starting the second ([backhaul_holder.go:329](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/internal/edge/backhaul_holder.go:329)). |
| R2-new-2 — Late requests cut at the W6 deadline | **CLOSED at design level** | [§3.2:89](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/docs/superpowers/specs/2026-11-25-hub-ha-design.md:89) explicitly limits the cut to requests admitted before the drain boundary and leaves later requests to SIGTERM’s drain. |

**R1-2 remainder — P2, §3.5. Invariant: a refused upload must release its connection within a bounded time.**

Go’s server flushes the response, then unconditionally calls `w.reqBody.Close()` ([server.go:1681](/home/paulca/.local/go-dist/src/net/http/server.go:1681)). That close can drain an unread chunked or small declared body ([transfer.go:984](/home/paulca/.local/go-dist/src/net/http/transfer.go:984)). Setting the **response** header `Connection: close` does not prevent this cleanup read.

Consequently, the client can receive its 503 while the server goroutine and socket remain stuck waiting for upload bytes. The repository already documents and handles this exact distinction in [finishEarlyAnswer, replay.go:167](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/internal/edge/replay.go:167).

**Concrete fix:** route the final acquisition failure through bounded response-and-body cleanup equivalent to `finishEarlyAnswer`. Extend the stalled-upload test to verify connection closure and handler/server cleanup, not only receipt of the 503.

**R1-6 remainder — P1, §§4.5 and 4.11. Invariant: H-3’s surviving path must be selectable before the hold expires.**

A counterexample satisfies the narrowed floor rule:

1. Every fleet box supports multiple hubs. Sender C has folded hub A’s claim.
2. Fleet box F connects to hub B, which publishes its claim just after C’s poll.
3. A dies. A new request at C gets connection refused; it never reached A.
4. C still knows only A. It holds for 20 seconds, then returns 503, although B can serve F throughout.

Alternative selection examines only the sender’s current snapshot ([backhaul_retry.go:58](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/internal/edge/backhaul_retry.go:58)). The map polls every 30 seconds ([homemap.go:124](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/internal/edge/homemap.go:124)); its change watch is consulted during that poll ([homemap.go:506](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/design-hub-ha/internal/edge/homemap.go:506)). Neither the fleet floor nor zero-body-read fallback closes this interval.

This is the existing stale-reachability fault family, not a request to restore handover or forwarding.

**Round 3 stops here.** Paul’s options are to narrow H-3 to require a surviving eligible claimant already known to the sender, with its required channel available within the hub hold; or defer Part 2 and proceed with Part 1 after the cleanup fix. I recommend the narrower guarantee and an explicit simulation case for the publication interval. No fourth review round is assumed.

NOT READY