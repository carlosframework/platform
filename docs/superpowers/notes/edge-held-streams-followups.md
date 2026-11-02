# Edge-held streams (#432): follow-up list

P3s and parked items from the build's reviews (stopping rule 1: none starts a round).

- Region HA: a held stream on a region-HA route with a cold holder cache gets `retry: 30000` on every reconnect; the marked path never refreshes the cache because that is an S3 read. Fix before region HA ships (background holder refresh, or a longer negative TTL). Ruling T6-b.
- Close the edge's idle connections to a child when its generation retires or it stops: Go's `http.Server.Shutdown` waits about 5 s on a requestless connection a cancelled leg's dial can leave in the pool.
- `putEntryLocked`: enforce the empty-slot precondition centrally (no live caller overwrites an entry carrying legs today).
- A multi-chunk, slow terminal-body witness for first-leg pass-through (401/5xx); no total-body cap is required by the spec.
- A stream closed right after it registers can race its first leg admission (the task ends and cancels the leg; no activity effect).
- swapsim mutant M5 panics (close of closed channel) on main as well; pre-existing.
