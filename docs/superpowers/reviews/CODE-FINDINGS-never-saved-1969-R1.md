# Code review findings: never saved, round 1 (#1969)

Reviewed: `origin/main...2619fd6f5`. First reader Astra 6.3 (high): NOT READY,
11 findings. Second reader Fable, on the start rule: READY, 5 findings. Neither
found a way to break INV.

## What was done

| # | Finding | Answer |
|---|---|---|
| A1 | The rescue ignores a pin the record has and the row does not yet | **Fixed.** The live build must be the record's pin, and a held wake's target, when there is one. Not added to the final record check: a pin that lands while a build starts is the same on main, and the build is a verified stateless one either way. |
| A2 | A pin set between the gate and the write | **Declined.** The same pin set one second after the move has the same result and no door judges it. Nothing is lost and nothing starts empty: the instance is refused, and its owner sees why. |
| A3 | A reactivated label skips the detach question | **Fixed.** The gate reads the records for every box and no longer looks at `LabelledAt`. `detachHeld`, which asks for `--terminated`, has the same blind spot on main and is unchanged. |
| A4 | A heartbeat that could not be read is left out of the store comparison | **Fixed.** Any unreadable report makes an undecided move unknown. |
| A5 | An old replica is credited to an instance made again under the name | **Declined.** The start restores from that same prefix, so "there is a copy it can start from" is true. Whose data it is, is the hostname history's question, and is as on main. |
| A6 | The reports can make a heartbeat too large to read | **Fixed.** Two steps: without the saved copies, then without any of the reports, which is byte for byte the heartbeat of a box without them. |
| A7 | The flag accepts a second list | **Fixed.** With the flag, a second 409 stops the command. |
| A8, F3 | The rescue drops the declaration it verified | **Fixed.** The retry carries it. |
| A9 | Two managed boxes added to a fleet with none | **Fixed.** Two or more boxes afterwards is the only test. |
| A10 | The advice promises a start that still needs a step; a definite heading for an uncertain case | **Fixed.** Two new strings, in Paul's copy review. |
| A11, F5 | One storage spelled two ways gets two ids | **Fixed.** The prefix is cleaned like the keys are, and the endpoint's scheme, host and default port are normalised. |
| F1 | After an agent restart the first report knows no copies | **Fixed.** The sweep starts at once, and its first pass asks about every instance. No "not finished yet" report was added: what is left is one heartbeat of a box with more instances than it can ask about in its first minute. |
| F2 | A box one heartbeat late is left out of the store comparison | **Fixed.** Each box counts by its last report, however old. A box that has never reported is still left out, or adding two boxes in a row would name every instance of a healthy fleet. |
| F4 | A refused wake waits up to 10 seconds for a listing | **Reduced to 3.** Not moved to the background: it could then record a refusal after the instance had started, and say so for a day. |

## Astra 6.3

#### P1 — Blocking

1. **A rescue can start a build other than the record’s pin.** `internal/activator/activator.go:3123`, `internal/activator/stateless.go:334,383`

   A record is pinned to stateful v1 while its box still has the previous automatic update settings and a live stateless v2. The wake reads the new record under the lease, but rescue checks only the registry-derived held target. The retry’s final record check ignores `rec.Pin`. It can start v2 despite the pin.

   **Fix** — Check the record’s pin against the captured build before rescue and again at the final record check. Refuse when the record’s update settings have not converged. Test with a current record and stale registry settings.

2. **A concurrent pin can invalidate the saved-copy exemption before a move.** `internal/console/instancelabel.go:191,245,275`, `internal/console/nosavedcopy.go:208–241`, `internal/console/fleetrelabel.go:315–316`

   The gate exempts an automatically updated instance whose serving and channel builds are stateless. A concurrent settings request pins it to a stateful release. The assignment writer rereads the record but compares only region, label and creation time, so it applies the move with the new pin. Managed removal can subsequently destroy the original box without ever warning about that instance.

   **Fix** — Make the assignment write conditional on the record revision or all selection fields that justified the exemption. Rejudge a changed record before proceeding. Cover both first ties and relabels.

3. **A reactivated label can bypass the detach warning.** `internal/console/nosavedcopy.go:254–257`, `internal/registry/fleets.go:494–500`

   Detach a labelled box while no destination is available. Its records retain the label. Reactivating that label clears `LabelledAt`. The replacement can now hold those records, but a second detach skips the saved-copy gate because `LabelledAt == 0`. Its records can move without warning or confirmation of termination.

   **Fix** — Preserve or reconstruct the labelled mark when reactivating a label still named by records. Do not use a cleared mark as proof that no records exist.

#### P2 — Should fix

4. **An incomplete heartbeat listing can establish a known copy.** `internal/console/nosavedcopy.go:149–162,183–200`

   During detach, the source reports a copy in storage A. Reading a surviving box’s heartbeat fails. The code logs the incomplete listing, drops the survivor and accepts the source’s copy because no remaining report contradicts it. The survivor may actually read storage B.

   **Fix** — Treat incomplete heartbeat evidence as unknown for undecided destinations. Add a test with a readable source and an unreadable survivor.

5. **The sweep can credit a previous instance’s replica to a recreated instance.** `internal/activator/savedcopy.go:273–284,306–309`

   On a deployment permitting hostname reuse, deleting a record can leave its host-keyed replica behind. A later sweep reads the replacement record, finds the old replica and publishes the replacement’s `CreatedAt` against it. Reading the record first establishes observation order, but establishes no relationship between the replica and that record.

   **Fix** — Require evidence binding the replica to the current lifetime, or report unknown where hostname reuse cannot be excluded. Extend `TestSavedCopySweep` with a readable replacement record and a surviving old replica.

6. **The new reports can make the entire heartbeat unreadable.** `internal/status/snapshot.go:1595–1598,1631–1636`

   `SavedCopies` grows with every saved instance. All three heartbeat size tiers retain it and the new refusal fields. A previously readable heartbeat can exceed the console’s 1 MiB cap, causing the console to discard the whole box report, including placement and maintenance evidence.

   **Fix** — Add a size fallback that drops the saved-copy map and, if necessary, caps the refusal list further while retaining its total. Test a heartbeat just below the existing cap.

7. **The CLI can accept a recreated instance automatically.** `nosavedcopy_cli.go:65–85,129–138`

   A script names host A with `--accept-no-saved-copy`. Between the first 409 and retry, A is recreated. The console correctly returns another 409 with a different creation time. The CLI matches the hostname again and automatically submits the replacement’s identity.

   **Fix** — Bind flag acceptance to the identities in the first response. Stop on a changed creation time and require a fresh invocation. Test two consecutive 409s with the same hostname and different timestamps.

8. **The rescue discards its verified storage selection.** `internal/activator/stateless.go:337–349`, `internal/activator/activator.go:2675–2678`

   The first attempt verifies a stateless manifest but returns only the staged identity. The planned retry can take `storageMode`’s retained-good-build shortcut at `stateless.go:135` and classify the same build as stateful when the route’s stateless projection is absent. It attempts restoration again and remains refused.

   **Fix** — Carry the verified `release.RuntimeSelection`, including its manifest digest, in `wakeModeChange`. Add a regression case where the captured build matches `GoodVersion` and `GoodDigest` on a stateful-projected row.

9. **A managed addition from zero active boxes skips existing untied instances.** `internal/console/nosavedcopy.go:317`

   A managed fleet with no active boxes and existing untied records can add two boxes in one request. `active == 0` returns success before inventory is read, although the resulting fleet has multiple boxes.

   **Fix** — Remove the `active == 0` exemption. Judge growth whenever `active + boxes >= 2`.

10. **The recovery advice can promise a start that is still refused.** `internal/startwords/words.go:83,104–107`, `internal/console/templates/app_instance.html:10`

    A stateless channel head produces an unconditional promise that the next request starts the instance, even when it remains pinned to a different build or held. A capped refusal report also produces the definite heading “This instance won't start” for an instance whose refusal is unknown.

    **Fix** — Make the promise conditional on completing any required update or pin change. Give `NotListed` its own uncertainty heading.

#### P3 — Minor

11. **Equivalent storage prefixes can produce different IDs.** `internal/lease/storeid.go:42`

    Prefixes `hib/data` and `hib//data` resolve to the same object paths through `activator.HibernatePrefix`, which uses `path.Join`. `StoreID` only trims surrounding slashes, so these boxes disagree and generate unnecessary warnings.

    **Fix** — Normalize the prefix using the same path semantics as the replica reader. Add equivalent-prefix cases to `TestStoreIDAgreesOnTheSameStorage`.

#### Checked and sound

- **1, partially** — The live execution gate checks the captured identity, failed lease release prevents retry, and the mode-change retry is bounded to one attempt.
- **3, partially** — Explicit and inherited regions, the standard AWS partition default, and custom endpoint region separation follow the lease client’s resolution rules.
- **4, partially** — A known destination is compared directly with the reporting storage.
- **6** — The managed-add cut leaves subsequent first ties subject to the warning.
- **7** — The accepted noise for trashed records does not introduce another blocking condition.
- **8, partially** — The own-box add uses fleet-before-hosts lock order. Maintenance end narrows the stored move list before advancing its phase.
- **9, partially** — The sweep is separate from successful wakes, with bounded batches and backoff.
- **10, partially** — Ordinary declines, empty input and cancellation at the prompt prevent the retry. Initial requests carry no acceptance.
- The private metrics remain outside the public fleet projection. The new dry-run fixtures exercise both private fields.

Read-only review of `origin/main...2619fd6f59af9a3358077bae99017bc79cde4e15`. Tests were inspected, not executed.

**NOT READY**
