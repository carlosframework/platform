# #1716 fleet instance metrics: round 2 findings, stopping rule 2

Round 2 of 3, at 1fb11f78b. Reviews: `REVIEW-1716-fleet-instance-metrics-R2-astra.md`
and `...-R2-fable.md`. Both NOT READY on the same P1; both approve the
census (statusUsage, envelope `.`).

Round 1: Astra P1 and Fable P2-1 (non-finite readings) resolved; Fable
P2-3 (unit names to the terminal) resolved; Fable P2-2 (sweep cost)
partly resolved.

**P1 (both):** a registered fleet box can still exhaust the console's
memory. The only bound on a fleet chunk is 4 MiB of bytes; nothing bounds
samples per chunk, units per sample, or that a sample's time is in its
chunk's hour, and `buildBoxView` allocates units x samples series (about
12 bytes each) with no context. 48 capped chunks hold about 6.7 million
minimal samples; with 1,000 units in the latest sample that is about
80 GB, so one operator call can OOM the shared console. Also, every
invented app name under the fleet's account costs two uncached usage-day
GETs.

Fault family: untrusted fleet-box input must not affect availability or
cost outside its own fleet. Second round running in this family:
**stopping rule 2. No third fix is written; Paul chooses.**

Options:
1. Refuse up front (both reviewers recommend): a strict decoder for fleet
   chunks only, before any view is built. A chunk is read as empty, and
   its box reported, unless it has at most 120 samples, every sample's
   time is inside the chunk's hour, and every sample has at most 512
   units. Worst case per box then about 48 x 120 x 512 x 12 B = 35 MB,
   times the registry's active boxes. Request-rate reads capped to the
   apps the fleet's account has records for. Guard test with a dense
   chunk and a wide sample.
2. Cut: drop the 48h mean/peak for fleet boxes; read only each box's
   newest chunk, with the same per-sample unit cap. Fleet rows show
   current CPU/memory and requests per hour only.
3. Cut further: list fleet boxes' current readings only, no 48h window
   and no request rates for fleet rows.

P3 follow-ups (no round): the tagged app name is not checked on the
console (CLI quotes it); the fleet cache mutex wait is not
context-aware.
