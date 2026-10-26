1. **P2 — Seeded and imported creates omit labels.** Spec §4 and §5 surface 17; plan 1 task 8, plan 2 task 2.

   `region_label` is added only to the ordinary create response at [apiinstances.go:1849](/home/paulca/amadan.net/carlos/platform-region-labels/internal/console/apiinstances.go:1849). Seeded and imported requests return earlier through separate responders that still set only `RegionName`: [apiinstanceseed.go:385](/home/paulca/amadan.net/carlos/platform-region-labels/internal/console/apiinstanceseed.go:385), [apiinstanceimport.go:244](/home/paulca/amadan.net/carlos/platform-region-labels/internal/console/apiinstanceimport.go:244).

   For `carlos instances create --from`, [instances_seed.go:208](/home/paulca/amadan.net/carlos/platform-region-labels/instances_seed.go:208) also overwrites the final GET’s label with the original full-place value. With London available, successful output therefore retains `UK · London` instead of `London (uk)`.

   **Fix:** Populate `region_label` from the cached map in both responders and preserve it through `followSeed`. Add targeted coverage for both response variants and seeded CLI output, retaining the older-console fallback.

   **Fault family:** Complete label propagation across every instance-create path.

No P1 or P3 findings. Targeted tests could not start because the read-only sandbox blocked Go’s work-directory creation; test results remain unverified.

**READY AFTER FIXES**