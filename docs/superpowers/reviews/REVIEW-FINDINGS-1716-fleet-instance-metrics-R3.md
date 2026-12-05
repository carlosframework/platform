# #1716 fleet instance metrics: round 3 findings, fourth round needs Paul

Round 3 of 3, at b569592aa, after Paul's ruling (option 1, refuse up
front). Reviews: `REVIEW-1716-fleet-instance-metrics-R3-astra.md` (READY
AFTER FIXES, two P2s) and `...-R3-fable.md` (NOT READY, one P1). Both
approve the census.

Round 2's P1 (memory through sample and unit counts): resolved for
well-formed chunks (Astra; Fable: partly, see P1 below). Invented app
names no longer cost usage-day reads: resolved.

**P1 (Fable):** the token walk fails open. When `samples` is not an
array or `units` not an object it loses step and returns admit; and an
Unmarshal error is read as admit, though encoding/json skips a mistyped
field and still builds the rest. Verified: 4 MiB bodies
`{"samples":{"x":1},"samples":[{},…]}` and a sample whose `units` is an
array both admit about 1.4 million samples (731 MB a decode). Single
cause, a hole in option 1, not a reason to change it.
Fix: the walk refuses any shape it does not expect (`samples` and
`units` must be their type or null; every early exit after the first
`{` refuses), an Unmarshal error refuses, both bodies in the guard test.

**P2 (Fable):** an admitted box retains about 410–460 MB (parsed samples
stay in the chunk cache), not the 35 MB the ruling assumed. Fix: a
per-chunk budget on samples × units, e.g. 8,192 (still over 100 units a
minute), bringing a box to about 50 MB. The number is Paul's.

**P2 (Astra):** listing a registered box's `raw/` prefix has no page or
entry budget; a box can fill it with irrelevant keys. Fix: list only the
48 window keys' prefix pages, or cap entries and refuse past it.

**P2 (Astra; Fable P3):** usage days are read whole before the 8 MiB
cap. Fix: stream with a limit, as fleet chunks are.

P3 follow-ups: request-rate reads are uncached; the registry's fleet
boxes are listed before the cache is consulted; the tagged app name is
not checked on the console; the cache mutex wait is not context-aware.

Round 4 would check only this diff: the fail-closed walk, the
samples × units budget, the listing budget and the streamed usage read.
