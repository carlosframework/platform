Verdict: changes required before approval.

| Key | New text or approved | Why |
|---|---|---|
| `CARLOS_BACKHAUL_MAX_INFLIGHT` | Approved | Correctly states 64 ordinary requests per destination by default. |
| `CARLOS_BACKHAUL_MAX_STREAMS` | Approved | Correctly states 128 sockets per destination by default and explains the pool handoff. |
| Backhaul capacity paragraph | Approved | Accurately explains the split, per-sending-box tuning, ~100 KB per socket on both boxes, aggregate destination exposure, and planned destination-side limit. |
| Fair-share sentence | “While `CARLOS_RATE_LIMIT` is `enforce`, once the relevant backhaul pool is at least half full, one visitor address may hold at most 8 ordinary requests in the request pool or 64 sockets in the stream pool. If one quarter of that pool's limit is lower, the lower value applies. At the default stream limit of 128, the effective socket share is 32. Requests over the share get `429`.” | The current wording presents 64 as the apparent socket allowance but does not state that the quarter-limit rule reduces it to 32 at the default. |

Substance flags:

- The only remaining issue is the fair-share sentence’s effective default socket share.
- No other substance issues found in the marked strings.