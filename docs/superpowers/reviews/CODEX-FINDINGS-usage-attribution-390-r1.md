1. **P1 — §1: `created_at` does not establish which tenant ran the process.**  
   **Evidence:** [usageattrib.go:219](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/usageattrib.go:219) accepts an untagged reading solely because the current record predates it. [remotemetrics_test.go:219](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/remotemetrics_test.go:219) establishes that, without a lifetime judge, reconcile can retain the predecessor’s running row after the successor’s record exists.  
   **Failure scenario:** A deletes a hostname; B recreates it at 10:59. A’s process continues into 11:00. The 11:00 rollup is charged to B. An untagged live reading is likewise assigned to B immediately after creation. The new reuse test manually deletes the predecessor’s row before checking attribution.  
   **Fix:** Require evidence binding the sampled process to its tenant for the measured interval. With the available inputs, leave unproven untagged readings unattributed; a longer creation-time delay cannot prove ownership. Add the retained-predecessor case to the billing test.  
   **Fault family:** Tenant identity of usage—record creation is not process ownership.

2. **P1 — §2: Current reports and routes assign historical usage without any time bound.**  
   **Evidence:** [usageattrib.go:236](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/usageattrib.go:236) uses both fallbacks without consulting `at`; [remoteinstances.go:344](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/remoteinstances.go:344) checks only box and reported tenant.  
   **Failure scenario:** A used a hostname earlier this month. Its record is gone, and B now has a hand route on the same box. Today’s report assigns A’s earlier hours to B during the monthly re-sweep. The console-route fallback produces the same result.  
   **Fix:** Disable these fallbacks for historical attribution unless evidence establishes the tenant throughout the sampled interval. A report-generation timestamp or freshness threshold supplies no ownership start/end bound, so the existing reports cannot justify this retrospective join.  
   **Fault family:** Tenant identity of usage—present ownership cannot establish historical ownership.

3. **P1 — §§1,3: Stamped units bypass the sampling-box boundary.**  
   **Evidence:** [usageattrib.go:201](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/usageattrib.go:201) matches the console registry’s stamped unit before checking `box`, records, or the live tag.  
   **Failure scenario:** The console box stamps `carlos-bespoke.service` for account A. Another box runs that unit name for B or as platform overhead. Every reading from that second box is assigned to A.  
   **Fix:** Apply stamped-route attribution only when the sampling box equals a known console-box label. An unknown label must not authorize every box; remove that permissive case from the local-route fallback too. Test identical stamped names on two boxes.  
   **Fault family:** Tenant identity of usage—a box-local unit name is not a fleet-wide identity.

4. **P2 — §4: The create-only census discards malformed-record information.**  
   **Evidence:** [economicspass.go:123](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/economicspass.go:123) discards `unreadable`. The strict reader explicitly returns malformed records through that map with no error ([reconcile.go:2711](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/provision/reconcile.go:2711)). The census is then persisted at line 160.  
   **Failure scenario:** A remote app’s only instance record cannot decode. Its app and route disappear from the day’s census permanently, even after the record is repaired.  
   **Fix:** Refuse census creation when `unreadable` is nonempty. Test that no day object is written and that a subsequent clean read succeeds.  
   **Fault family:** Billing snapshot completeness—a permanent census must not treat an unreadable record as absent.

5. **P2 — §4: Sidecar read failures still permit statement replacement.**  
   **Evidence:** [usageattrib.go:257](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/usageattrib.go:257) retains sidecar GET errors, but [usageattrib.go:215](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/usageattrib.go:215) converts them into ordinary unknown ownership. Statements subsequently reach [economicspass.go:864](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/economicspass.go:864).  
   **Failure scenario:** One sidecar GET fails transiently. All its monthly hours are omitted, and the pass overwrites an otherwise correct statement with the reduced total. The economics page receives no corresponding records warning.  
   **Fix:** Propagate attribution read failures separately from genuinely unknown ownership. Abort statement writes on those failures; expose a warning on the read path. Add a failing-sidecar-GET test that preserves the existing statement.  
   **Fault family:** Billing snapshot completeness—failed reads must not become zero usage.

6. **P2 — §5: Route fallback reintroduces excluded records.**  
   **Evidence:** [economicspass.go:150](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/economicspass.go:150) skips trashed and customer-fleet records before marking their hosts covered; lines 156–157 then count every remaining local route.  
   **Failure scenario:** A trashed app still has a local route while withdrawal is pending. Its record is excluded, but its route restores the app to the permanent census. A placement change to a customer fleet has the same gap while the old local route remains.  
   **Fix:** Track all record-covered hosts separately from counted hosts. Apply exclusions before counting, and allow route fallback only for hosts no record covers.  
   **Fault family:** Census membership—route fallback must not override record exclusions.

7. **P2 — §5: Remote sidecar-only apps remain absent from the census.**  
   **Evidence:** The reader used at [economicspass.go:123](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/economicspass.go:123) enumerates only `instances/` ([reconcile.go:2681](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/provision/reconcile.go:2681)); the remaining census source is the console’s local routes.  
   **Failure scenario:** An app with only a sidecar on another platform box contributes zero apps and routes. The same app counts when its sidecar runs on the console box. This undercounts `app_months`.  
   **Fix:** Include eligible sidecar records in the census, using the same exclusions and host deduplication. Test a remote sidecar-only app.  
   **Fault family:** Census membership—an app’s count must not depend on its platform box.

**Census verdict for envelope `.`: APPROVE.** Read [status_instances.go:36](/home/paulca/amadan.net/carlos/platform-usage-attrib/status_instances.go:36), lines 102–159, and the formatting helpers at [color.go:137](/home/paulca/amadan.net/carlos/platform-usage-attrib/color.go:137), lines 210–237. The changes add a decoded boolean, select display text, and print a conditional note. They introduce no new root open, execution, query, path traversal, or weakened validation.

Validation: `git diff --check` passed. Targeted tests could not start because the read-only sandbox prevented Go from creating its work directory. No files were edited.

**NOT READY**