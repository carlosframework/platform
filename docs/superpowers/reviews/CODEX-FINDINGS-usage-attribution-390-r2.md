R1 finding 1 (P1) — **resolved**: `created_at` no longer establishes ownership; untagged custom-domain readings remain unattributed.
R1 finding 2 (P1) — **resolved**: historical attribution no longer uses current records, reports, or routes.
R1 finding 3 (P1) — **resolved**: tenant-stamped bespoke units are unattributed on every box.
R1 finding 4 (P2) — **resolved**: a nonempty `unreadable` set refuses census creation.
R1 finding 5 (P2) — **resolved**: billing no longer reads sidecar records for attribution, removing the failed-read-to-zero path.
R1 finding 6 (P2) — **resolved**: excluded records’ hosts are marked covered before route fallback.
R1 finding 7 (P2) — **resolved**: the census includes sidecar records from live and trashed apps, with placement exclusions.

No outstanding P1 or P2 findings.

1. **P3 — §§2–3: Comments still describe the removed attribution algorithm.**  
   **Problem and evidence:** [apistatusinstances.go:90](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/apistatusinstances.go:90) describes creation-time, report, and route fallbacks; [status_instances.go:141](/home/paulca/amadan.net/carlos/platform-usage-attrib/status_instances.go:141) says ownership comes from instance records. Neither matches [usageattrib.go:151](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/usageattrib.go:151).  
   **Failure scenario:** A maintainer investigating attribution follows an ownership rule deliberately removed after round 1. No current runtime failure.  
   **Fix:** Update these comments to describe live tags, account namespaces, and the stamped-unit exclusion. Keep this on the follow-up list.  
   **Fault family:** Attribution documentation must match the implemented evidence requirements.

Validation: targeted tests could not start because the read-only sandbox prevented Go from creating its work directory. Mutation results were not independently rerun. Formatting checks on the inspected Go files passed. `git diff --check` reported only Markdown hard-break whitespace in the committed R1 findings. No files were edited.

**Root census, envelope `.` — APPROVE.** Reviewed [status_instances.go:36](/home/paulca/amadan.net/carlos/platform-usage-attrib/status_instances.go:36), the printer at line 102, copy values at line 154, and their formatting helpers. The changes decode a boolean and select printed text. They introduce no new root open, execution, query, path traversal, or weakened validation.

**Record-write census, `Server.handleAPIStatusInstances` — APPROVE.** Reviewed [apistatusinstances.go:98](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/console/apistatusinstances.go:98) through its response, including attribution and app-name reads. No record write is added, moved, or reclassified; the `key-site` / `lit:instances` disposition retained at [usage_attribution_390_census_test.go:17](/home/paulca/amadan.net/carlos/platform-usage-attrib/internal/provision/usage_attribution_390_census_test.go:17) remains appropriate.

**READY**