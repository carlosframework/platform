Verdict: changes required before approval.

| Key | New text or approved | Why |
|---|---|---|
| `BackhaulShedWhatToDo` plain-text adjustment | Approved | The alert string uses quotes/plain text and no backticks. |
| `BackhaulShedWhen` | Approved | Clearly identifies refusals caused by a reached destination limit. |
| `BackhaulShedThreshold` | “Fixed at more than 10 forwarded requests refused because a limit was reached in one minute. Clears after three minutes with none. Not configurable.” | “Refused at the limit” is awkward and less direct. |
| README defaults | Approved | 128 ordinary requests and 512 sockets are clear. |
| README socket explanation | “Once the destination box accepts the upgrade, the socket keeps its place until it closes, using the socket pool rather than ordinary-request capacity. The request to open it counts against ordinary-request capacity until acceptance. If the socket pool is full when the destination accepts it, the request gets `503` with `Retry-After: 2`.” | Makes the request-slot-to-socket-slot handoff unambiguous. |
| README fair-share sentence | “While `CARLOS_RATE_LIMIT` is `enforce`, once the relevant backhaul pool is at least half full, one visitor address may hold at most 8 ordinary requests in the request pool or 64 sockets in the stream pool. If one quarter of that pool's limit is lower, the lower value applies. Requests over the share get `429`.” | The current “that limit” and “that is fewer” are ambiguous about which pool they describe. |
| README exclusion sentence | “Requests refused because a visitor exceeded its share do not count toward it.” | A visitor is not itself refused; its requests are. |

Substance flags:

- The current fair-share wording could make an operator apply the request share to sockets or vice versa.
- The socket wording should state explicitly that the request occupies ordinary-request capacity until the destination accepts the upgrade.
- No files were edited.