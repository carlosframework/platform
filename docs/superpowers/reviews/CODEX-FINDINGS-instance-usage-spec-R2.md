Reviewed `6af091c2beb809b5538cee1741c467a041da2270`, round 2 of 3. **Three P1 findings and four P2 findings.**

Round-1 dispositions:

| Finding | Status |
|---|---|
| R1-1 P1 — cross-account memo | **Resolved:** canonical account sqid is included; authorization precedes hits. |
| R1-2 P1 — attribution before activation | **Partly:** whole-month refusal works, but the partial exception cannot exclude pre-activation counts. |
| R1-3 P1 — watermark over pending writes | **Resolved within one writer:** `committed` follows the fully written prefix. |
| R1-4 P1 — inconsistent count/watermark snapshot | **Resolved:** seals precede count reads, subject to the stated settled-object immutability requirement. |
| R1-5 P1 — historical completeness | **Partly:** gaps are retained for known boxes, but discovery can omit a serving box. |
| R1-6 P2 — unverified hostname history | **Resolved:** `hostsActive()` is required before memo hits. |
| R1-7 P2 — two host identities | **Resolved:** the explicit instance argument preserves legacy attribution independently. |
| R1-8 P2 — object sizes | **Not resolved:** 16 hash buckets still combine unrelated apps. |
| R1-9 P2 — economics discovery | **Resolved:** the new prefix is outside `usage/edge/`. |

1. **P1 — §§4, 6, 8: partial answers cannot exclude counts before `from`.**

   **Problem and evidence:** [§4:153](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:153) promises `[from, month end)` at an hourly boundary. But [§6:273](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:273) explicitly discards hourly figures and stores only daily totals. Boxes count before the console switch enables attribution.

   **Failure scenario:** `from` is December 14 at 15:00. December 14’s object already combines traffic before and after 15:00, potentially including reused identities before activation. Including that date returns invalid earlier counts; excluding it loses valid later counts. `partial: true` does not restore the missing distinction.

   **Fix:** Remove the exception, align its boundary to a whole UTC date, or retain sufficient time or activation-epoch information to filter exactly.

   **Fault family:** Identity validity at count time; carries R1-2 forward.

2. **P1 — §7: absence from usage storage does not prove a box served nothing.**

   **Problem and evidence:** [§7:368](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:368) excludes boxes with neither new-family objects nor old day objects for D/D+1. Existing flush failures lose their window ([usage_loop.go:51](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/host/usage_loop.go:51)). Economics discovery establishes only that a box has *ever written* usage; it does not establish exhaustive serving coverage ([economicspass.go:410](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/economicspass.go:410)).

   **Failure scenario:** A new box serves traffic, cannot write either usage family, and terminates. Other boxes seal the hour. The missing box is not a candidate, so the route declares the hour complete without its traffic. No registration-before-serving requirement prevents this.

   The opposite problem also exists: every directory in the new family is a candidate for every date. Adding a box later can retroactively make previously complete months incomplete.

   **Fix:** Establish durable serving-membership intervals independently of successful usage writes. Unknown membership must prevent completeness; boxes outside an interval must not affect it.

   **Fault family:** The answer’s completeness claim; carries R1-5 forward.

3. **P1 — §§5, 7: one writer can seal an hour while another writer still owes counts.**

   **Problem and evidence:** [§5:224](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:224) explicitly accommodates overlapping agent processes. However, [§7:335](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:335) permits a process to seal using only its own `start`, committed batches and dropped buckets. The seal is shared by the whole box.

   **Failure scenario:** Writers A and B both cover 13:00–14:00. A commits its batches through 14:05; B still owes a batch containing 13:00 traffic. A satisfies every stated condition and seals hour 13. The route returns that seal with totals missing B’s batch. Conditional writes and per-writer deduplication do not prevent this.

   **Fix:** Either enforce exclusive serving-writer ownership, or require a seal to prove complete coverage and durable counts for every writer that served the hour.

   **Fault family:** The answer’s completeness claim.

4. **P2 — §§6, 13: hash sharding does not provide the claimed app isolation.**

   **Problem and evidence:** [§6:253](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:253) puts all apps into 16 shared buckets. [§6:311](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:311) nevertheless sizes an object for one app and says other apps cannot enlarge it. The existing read cap applies to the entire object ([usagedays.go:60](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/usagedays.go:60)).

   **Failure scenario:** Eight apps hashing to the same shard each contribute 10,000 rows. At the spec’s estimated 110 bytes per row, the object exceeds 8 MiB. A small ninth app sharing that shard receives permanent 503s despite remaining below its response cap.

   **Fix:** Partition by the full account/app identity, or define and enforce aggregate shard bounds. Recalculate cache capacity and request costs accordingly.

   **Fault family:** Storage size and reader bounds; carries R1-8 forward.

5. **P2 — §7: a clean restart still permanently loses the restart hour’s seal.**

   **Problem and evidence:** [§7:337](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:337) sets the successor’s coverage start to its predecessor’s exit time. [§7:347](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:347) requires `start <= h0`.

   **Failure scenario:** A fully flushed process exits cleanly at 14:02. Its successor starts at 14:02:13 and commits through 15:05. The predecessor could not seal hour 14 before it ended; the successor cannot seal it because 14:02 is after 14:00. All counts are durable, yet that month remains incomplete forever.

   **Fix:** Preserve and validate coverage across the process handover, including the predecessor’s covered portion of the open hour, or explicitly classify every restart hour as incomplete.

   **Fault family:** The answer’s completeness claim.

6. **P2 — §§4, 8: temporary startup verification failure advances `from` unnecessarily.**

   **Problem and evidence:** [§4:146](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:146) advances `from` after *anything* other than verified-active history. Existing startup verification can remain pending after a transient failure and then succeed in the background ([hostsused.go:144](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/hostsused.go:144)).

   **Failure scenario:** A console restarts on January 10. The history remains active, but its first verification attempt fails temporarily. On recovery, the stated rule moves `from` to January 10’s next hour. January’s previously valid whole-month query now returns 409.

   **Fix:** Distinguish pending verification from an actual history break using durable activation identity or equivalent evidence. Pending verification should suspend answers without discarding the accepted range. Also correct the claim that activation records no time: activation writes `HostsState.At` ([hostsused_activate.go:467](/home/paulca/amadan.net/carlos/platform-design-instance-usage/internal/console/hostsused_activate.go:467)).

   **Fault family:** Identity validity at count time.

7. **P2 — §12: the census statement omits new root reads.**

   **Problem and evidence:** [§12:620](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:620) says “root reads nothing new.” The proposed flush reads count objects and `applied` state ([§5:216](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:216)); startup reads seal objects and trusts `clean_exit` to extend coverage ([§7:337](/home/paulca/amadan.net/carlos/platform-design-instance-usage/docs/superpowers/specs/2026-11-29-instance-usage-design.md:337)).

   **Failure scenario:** Implementation follows this census description and presents the change as write-only, omitting the new inputs and the decisions they control from the reviewer’s claims.

   **Fix:** Inventory those reads explicitly, including their writers, validation and effects on deduplication and completeness. Carry them into the census card and independent review.

   **Fault family:** Census accuracy and root-input review.

No P3 findings.

**Stopping rule 2 applies:** the completeness family has findings in two consecutive rounds. Identity validity and storage bounds also recur. Before another fix cycle, Paul must choose refusal of unsupported cases, removal of the feature causing them, or enforcement of the invariant with a guard simulation. I recommend refusing completeness claims where serving membership or writer coverage cannot be proved. One review round remains; this revision does not reset the budget.

**NOT READY.**