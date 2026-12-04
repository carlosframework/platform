Verdict: changes required before approval.

| Key | New text (or approved) | Why |
|---|---|---|
| `BackhaulShedTitle` | Approved: “Forwarded requests refused” | Clear and sentence case. |
| `BackhaulShedHowLong` | “Forwarded requests are being refused while the limit is reached. This is a warning in the console's alert engine. The box does not page for it.” | Adds the required delivery distinction and removes vague “visitors.” |
| `BackhaulShedWhatToDo` | “Read the box's journal for `backhaul to` lines. They show which destination box was limiting traffic and why. If traffic needs more room, raise the relevant limit in `host.env`, or set it as a `/carlos/<deployment>/<region>/` or `/shared/` parameter on a box launched by its region's group.” | “Full” is inaccurate for fair-share refusals. Includes both supported configuration paths. |
| `BackhaulShedWhat`, `BackhaulShedWhatNone` | “`%s refused forwarded requests.” / “A box refused forwarded requests.” | Shorter and more direct. |
| `BackhaulShedWhen` | “A box refuses more than 10 forwarded requests in a minute.” | Removes the awkward relative clause. |
| `BackhaulShedThreshold` | “Fixed at more than 10 forwarded requests in a minute. Clears after a minute with none. Not configurable.” | Makes the measured thing explicit. |
| `BackhaulShedValue` | “`%d forwarded requests refused in a minute`” | Clearer standalone value. |
| Console `alertCopy` | Approved as wiring. It already uses the `alerting.BackhaulShed*` strings. | The revised constants will flow through automatically. |
| Console `alertPageCopy` | Approved as wiring. It already uses `BackhaulShedWhen` and `BackhaulShedThreshold`. | No separate copy is needed. |
| Console `alertValueText` | Use the revised `BackhaulShedValue`. | Keeps the displayed measurement clear. |
| README configuration paragraph | See full text below. | Current text omits parameter-based configuration. |
| README alert paragraph | See full text below. | Current text omits that this is console-only and not a box page. |
| Fleet alerts row | Change severity to `warning (console only)`. | Makes delivery unambiguous in the table. |
| Edge journal lines containing `backhaul to` | Replace the em dash with a semicolon: `... holds %d of them; %s the request ...`; and `... cap (...); answering 503 with Retry-After: 2`. | Matches the house voice while preserving technical facts. |
| Environment fallback log | `edge: %s=%q is not a positive integer; using the default of %d %s` | Removes the em dash and keeps the diagnostic precise. |

Full changed README paragraphs:

> Set either one in the sending box's `/etc/carlos/host.env`, or as a `/carlos/<deployment>/<region>/` or `/shared/` parameter on a box launched by its region's group. Restart `carlos-edge` after changing `host.env`. A value that is not a positive whole number is logged and the default is used. Neither limit can be turned off.

> When either limit is reached, the sending box returns `503` with `Retry-After: 2`, and its journal has a line that starts `backhaul to <box>` and names the destination box. While `CARLOS_RATE_LIMIT` is `enforce`, one visitor address may also hold at most 8 ordinary requests, or 64 sockets, once that limit is half used. More than that gets `429`. The `backhaul_shed` rule is a warning in the console's alert engine. The box does not page for it. It fires when a box refuses more than 10 forwarded requests in a minute and clears after a minute with none (see [Fleet alerts](#fleet-alerts)).

Substance flags:

- The current copy does not say that `backhaul_shed` is console-only and does not page from the box.
- The current copy documents only `host.env`, omitting the `/carlos/<deployment>/<region>/` and `/shared/` parameter sources.
- “Which box was full” overstates fair-share refusals, which occur when a box is at least half full and a client exceeds its share.
- The current operator-facing log lines use em dashes, contrary to the brief’s voice requirement.