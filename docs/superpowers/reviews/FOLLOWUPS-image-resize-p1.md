# Edge image resize plan 1: P3 follow-up list

P3 findings from task reviews, kept here so they never start a round (AGENTS.md stopping rules). Each line says where it came from.

## Task 6 (round 1)

- `shipConvergesImageKeys` compares only `copiesHeld.app`, not the account as `fixFirstRootfsKindLocked` does (`apiship_assets.go`). The ship holds no other app's copies lock, so it cannot misfire today. (Fable P3-6)
- One `instanceStoreTimeout` (15 s) covers a whole key door: state, config, two listings and a read and write per record. A large app answers `complete:false` and the ensure retry reads every record again. (Fable P3-9)
- Declined: a ship does not clear records a partial delete left holding keys (Astra P2-10, second half). With no key state it stops after one read; clearing would make every ship of every app read every record. The delete door reports `complete:false` and a retry finishes it. The first half (ships with no asset folders) is fixed.
- `witnessImageKeys` covers only fixtures whose bucket is a `*deletableStore`; a test that builds its own store, or replaces `putWitness` without chaining (`inference_budget_test.go` stores nil on purpose, as it counts requests), is not witnessed. (Astra P2-8, partly)
- A deployment secrets key change after a mint makes ensure refuse with a bare 409 (logged: "rotate it"); a rotation re-seals. It needs a copy row if it is ever more than an operator's case.

## Task 7 (round 1)

- A route row whose `image_keys` column does not decode is refused with no log line, so a later release that adds a field to the entry would show on an older box only as 403s. Log it once per column, without the column. (Fable P3-6)

## Branch review (round 1)

- A record update keeps only the fields its `carlos` knows (`updateRecordSeeding` round-trips the `Record` struct), so an older console drops a newer field. True of every field; keeping unknown ones would end it for releases after that. (Astra P1-1, Fable P3)
- For plan 2 Task 6: the engine's name is read once, at arming, and variant keys carry it. A helper upgraded under a running agent would store new output under the old name, so the roll restarts the agent with the helper, or a job compares its reply's engine. (Fable P3)
- A draining box runs `systemctl` every 500 ms for as long as the count fails or is not zero. Back off after the first minute. (Fable P3)
- `carlos ship --kind static --image-sizes 48` with no `--assets` is told to add `--assets`, which a static release then refuses. Needs a copy row. (Fable P3)
- A fleet placement that finds `CARLOS_IMAGE_KEY` sealed to another key says to unset it and set it again; the step that works is `carlos images key --delete`. It fails closed. Needs a copy row. (Fable P3)
- `unknown` in the `SIZES` and `KEYS` columns is the folders column's approved word (EAC-26), with no row of its own in the image copy record. (Fable P3)
- `TestImageE2EOneAppCannotSlowAnother` has two wide wall-clock bounds (1 s a request, 30 s for the flood). (Fable P3)
