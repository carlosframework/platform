# Code review brief: never saved, round 2 of at most 3 (#1969)

Read the round 1 brief first
(`CODE-REVIEW-BRIEF-never-saved-1969-R1.md`): its scope, rulings, invariant,
severities and answer format all stand. Then the findings and what was done
about each (`CODE-FINDINGS-never-saved-1969-R1.md`).

Review the fixes: `git diff 2619fd6f5..HEAD`. They include what CI's first run
found: inventories and end to end tests, and `channelManifest` split out of
`replicaSelected`. The two censuses have not been resealed yet. Look at
the rest of `git diff origin/main...HEAD` only where a fix touches it.

1. Does each fix close its finding, and does its test fail without it?
2. Does a fix break something? Look hardest at:
   - `savedCopyKnown`: each box counts by its last report, however old, and a
     box that never reported is not counted. Is there a healthy fleet this
     names on every request?
   - `detachSavedCopyGate` now reads the records for every active box, so a
     detach answers 503 when they cannot be read whole.
   - `heartbeatTiers`: four bodies, the last one byte for byte a heartbeat
     without the reports.
   - the first pass of `savedCopyLoop` has no pause between batches. Can it
     fail to end, or hold up anything else at start?
   - `refusedStartRescue`: the record's pin and the carried declaration. Can
     the retry now start a build it should not?
3. The two declined findings (A2, A5) and the reduced one (F4): say so if the
   reason given is false.

Do not raise round 1 points again without new evidence.
