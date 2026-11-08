| ID | surface/state | approved text | note |
|---|---|---|---|
| COUNTDOWN-01 | Ticket, at least 1 hour | `{h} h {m} m left` | Show hours and remaining minutes. |
| COUNTDOWN-02 | Banner, at least 1 hour | `Made by an AI. Temporary. Don’t enter real passwords. {h} h left` | Render once at page load. |
| COUNTDOWN-03 | Ticket, 1 to 59 minutes | `{m} min left` | Use `min` consistently below one hour. |
| COUNTDOWN-04 | Banner, 1 to 59 minutes | `Made by an AI. Temporary. Don’t enter real passwords. {m} min left` | Render once at page load. |
| COUNTDOWN-05 | Ticket, last 5 minutes | `{m} min {s} s left` | Include units to keep the countdown clear without a colon. |
| COUNTDOWN-06 | Banner, last 5 minutes | `Made by an AI. Temporary. Don’t enter real passwords. less than 5 min left` | No script, so use a safe range instead of a value that can go stale. |
| COUNTDOWN-07 | Ticket, under 1 minute | `{s} s left` | Seconds only. |
| COUNTDOWN-08 | Banner, under 1 minute | `Made by an AI. Temporary. Don’t enter real passwords. less than 1 min left` | No script; keep the message accurate after render. |
| COUNTDOWN-09 | Ticket, ended or expired | `Expired` | Zero remaining. |
| COUNTDOWN-10 | Banner, ended or expired | `Made by an AI. Temporary. Don’t enter real passwords. Expired` | Rendered after expiry. |
| COUNTDOWN-11 | Ticket, singular hours | `1 h {m} m left` | `h` is invariant. |
| COUNTDOWN-12 | Ticket, singular minutes | `1 min left` | `min` is invariant. |
| COUNTDOWN-13 | Ticket, singular seconds | `1 s left` | `s` is invariant. |
| COUNTDOWN-14 | Ticket, accessible text | `{h} hours {m} minutes left` | Recommend a separate screen reader label with units spoken as words. |
| COUNTDOWN-15 | Banner, accessible text | Same as visible banner text | Keep the decorative clock icon hidden from assistive technology; banner has no ticking script. |

### Choices

- Keep the approved mixed style: `{h} h {m} m` for hours and minutes, then `min` below an hour, matching Paul’s examples.
- Use `{m} min {s} s left` in the final five minutes because the explicit units are clear and avoid a clock-like format.
- Make the static banner conservative in its final five minutes and under one minute so its text does not overstate the time remaining.
Controller ruling (2026-11-07, applied in code): Paul asked for the same wording on the ticket and the banner, so the banner at 1 h or more shows "{h} h {m} m left", not COUNTDOWN-02's "{h} h left". Do not "correct" the code back to that row.
