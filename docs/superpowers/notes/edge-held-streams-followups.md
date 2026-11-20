# Edge-held streams (#432): follow-up list

P3s and parked items from the build's reviews (stopping rule 1: none starts a round).

- Region HA: a held stream on a region-HA route with a cold holder cache gets `retry: 30000` on every reconnect; the marked path never refreshes the cache because that is an S3 read. Fix before region HA ships (background holder refresh, or a longer negative TTL). Ruling T6-b.
- Close the edge's idle connections to a child when its generation retires or it stops: Go's `http.Server.Shutdown` waits about 5 s on a requestless connection a cancelled leg's dial can leave in the pool.
- `putEntryLocked`: enforce the empty-slot precondition centrally (no live caller overwrites an entry carrying legs today).
- A multi-chunk, slow terminal-body witness for first-leg pass-through (401/5xx); no total-body cap is required by the spec.
- A stream closed right after it registers can race its first leg admission (the task ends and cancels the leg; no activity effect).
- swapsim mutant M5 panics (close of closed channel) on main as well; pre-existing.

From `edge-held-cap` (rev 4 caps, 2026-11-20):

- Hops cap held streams at 64 per destination box (Astra R1 P2-1). A held stream that reaches its holder through another box's edge rides the hop for its life and takes one of `backhaulMaxInflight`'s 64 slots toward that box, counted on the sending edge and shared by every app on the destination. That covers the in-region HA forward as well as the cross-region backhaul: `forwardHAFollow` calls `hopTo` (`forwardha.go`), which takes the slot in `backhaulAdmit` and keeps it for the response's life (`edge.go` `hopTo`), and the busy-client share (`backhaulClientShare`, once the box is half full) applies too. Past it the hop answers 503, which a native `EventSource` treats as fatal, and ordinary hopped requests to that box get 503 as well. So in a region HA pool, viewers whose connection lands on a box that is not the holder are limited to 64 per sending box across all apps, well under the holder's 1,000. Held streams on a hop want their own share of the slots, and the over-cap retry answer rather than a 503; that touches the egress containment ruling (2026-08-24), so it is Paul's call. Unchanged by rev 4, which raises only what the holding edge accepts.
- The unlanded docs page `docs/site/live-streams.md` (plan Task 9, copy approved 2026-11-02, never merged) says "Each instance can have 64 held streams open at once." It needs the rev 4 numbers, and a fresh copy review of that line, before it lands.
- The fleet tunnel's 250 streams per channel are shared by held streams, other long responses and plain requests. Rev 4 caps held streams per channel at 64; ordinary long responses (an unmarked event stream, a slow download) still have no channel-level cap, and a plain request finding the channel full waits.
