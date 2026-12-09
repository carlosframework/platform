# Review round 1 (Fable 5.2): logs follow bound and size cap (`b6e5b42ab..fe6fc0f61`)

Verdict: **READY AFTER FIXES**. No P1.

- P2-1: `TestAPILogsFollowAcrossTheHourTurn` failed in the first ten
  seconds of every hour (it stepped back an hour, past the one-hour
  floor). Fix: drive the clock.
- P3-1: the `followSpill` comment overstated chunk placement (a batch held
  across failed flushes spills further).
- P3-2: `gap` fired for cursors 58-60 minutes old; compute it from the
  cursor.
- P3-3: tests missed follow paging under the cap, the `max_bytes` clamp,
  and the idle cursor not moving backwards.
- P3-4: the idle cursor uses the console's clock, records the boxes'.
- P3-5: a follow that lost lines to the collect cap said only `truncated`;
  set `gap` as the browser endpoint does.

Held: the follow bound, the idle cursor (never backwards, old CLI loop
fine), the byte cap (a box's line is capped at about 8 KiB at the tee,
`execLogLineMax`), and no other tail change.
