# Instance restore #658 — round 3 findings

Reviewed rev 4 at `2176ad6b3ac3811dccbcc58198d7218bd48effaf`. The brief names `a4279dec34226358cc71d1d16e4fc76cfa003629`; the design is unchanged between those commits. Read both authority specs and checked the relevant code in this checkout. The diff against the amadan remote's `origin/main` contains only the six instance-restore design, brief and findings documents. No unmerged implementation was used. No subagents or test suites were run.

## Round 2 dispositions

1. **P1 timestamp provenance — resolved.** §4 stage 2 item 3 requires a positive origin recorded from the original mark operation, with lifetimes on, active mode and a fresh mark. It no longer compares timestamps. Activation finishes its inventory marks before publishing active mode (`internal/console/hostsused_activate.go:441`, `:443`, `:469`), and refuses pending allocations, retirements and migrations (`:334`, `:346`). The activation command holds the console's serve lock (`cmd/console/hostsused.go:118`); the serving console holds the same lock (`cmd/console/main.go:322`). Managed enrollment can still rewrite `At` (`internal/console/managedhistory.go:60`), but that no longer changes the origin evidence. The remaining regression-coverage omission is P2 finding 1 below.
2. **P1 empty allocation history — resolved.** The revised rule requires an origin row, all non-void rows bound to A/P/L, and a row at the retired slot's incarnation (`docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:64`). Lifetimes-off creation writes a record without an allocation (`internal/console/hostsused.go:709`, `:717`); migration is a separate intent and writer (`internal/console/lifetimes_migrate.go:139`, `:338`). Neither can supply the required origin. Purging and recreating an app mints a new lifetime (`internal/console/lifetimes_store.go:387`, `:401`), which the all-rows comparison rejects.
3. **P2 refusal precedence — resolved.** Stage 1 now checks only the mark and slot's account/app ownership; stage 2 owns eligibility and its detailed refusals. The early placement and locked recheck are explicit (`docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:38`, `:56`, `:60`). This permits the rightful owner's R2/R4–R8 responses without exposing them to a different account or app. An inventory mark without an owner remains S1, as the stated stage-1 rule requires.

## P1

None found.

## P2

### 1. The guard does not specify the unmarked historical data needed to reproduce the provenance regression

**Section:** §4 Guard and §8 witnesses (`docs/superpowers/specs/2026-11-07-instance-restore-658-design.md:71`, `:109`).

**Problem and evidence:** The simulation drives the real current create, delete and recovery paths, including lifetimes-off creates in incomplete mode. Those paths cannot generate the original untracked-owner setup from an empty store: the lifetimes-off writer still calls `markBeforeCreate` before publishing (`internal/console/hostsused.go:709`, `:713`, `:717`), and `markHost` writes a mark even in incomplete mode (`:605`, `:616`, `:621`). `MarkHostUsed` preserves the first mark on conflict (`internal/provision/hostsused.go:82`, `:83`). The specified action list has no initial legacy disk/object state without marks or allocations, and the explicit witnesses do not require it either.

**Failure scenario:** A simulator starts empty and creates Q's data through today's lifetimes-off path. Q receives the first mark. P later creates the same host before activation, but Q's mark survives, so P's restore fails stage 1. This does not exercise round 1 P1 finding 1 or round 2 P1 finding 1: those require Q's old warm database with **no mark**, followed by P obtaining the first create mark without waking the database. A regression that accepts P's pre-activation mark through the old timestamp rule can therefore escape this simulation. Merely adding clock rollback to the generated operations does not produce the missing historical state.

**Concrete fix:** Require a deterministic starting fixture, also available to the random generator, containing Q's warm database under H on an inventoried platform box, with no replica objects, mark, slot or allocation history. Track Q's ownership in the data oracle independently of those absent control-plane records. Then run P's lifetimes-on create in incomplete mode without a wake, roll the clock backwards, activate using a listing that includes Q's file, delete P's record normally, and attempt restore. Assert that P has no origin and receives R8 despite owning both the surviving mark and slot. Keep this trace alongside the existing lifetimes-off → cutover → purge/recreate witness. The trace should expose the old timestamp admission if substituted for the origin check.

**Fault family:** Regression coverage for hostname data provenance across owners and app lifetimes. This is a missing test requirement, not an identified bypass of rev 4's origin rule.

## Other checks

- The only production `BeginAllocation` caller is the shared lifetime create protocol, after its mark step (`internal/console/lifetimes_create.go:128`, `:142`, `:146`). Seed/import creation uses that same protocol (`internal/console/apiinstanceseed.go:84`, `:86`), so the implementation must preserve the spec's explicit exclusion of seeds when setting the origin. The mark observation must be carried out of `markHost`: today's `markPass` combines fresh marks with pre-activation conflicts (`internal/console/hostsused.go:596`, `:621`). The spec requires the stronger observation and is implementable without changing the mark's create-only semantics.
- Recovery reads and replays the persisted allocation; it does not begin a replacement allocation or reconstruct origin evidence (`internal/console/lifetimes_recovery.go:74`, `:84`, `:231`, `:237`). Its mark check requires an existing mark once active or invalidated (`internal/console/hostsused.go:561`, `:567`). Lifetimes-off and sidecar writers remain behind their own mark checks; migration rewrites an existing record. No additional production origin writer was found.
- The plain repeated-restore sequence fits the lineage rule: the original non-void allocation retains the origin; each restore adds a higher incarnation carrying `restore_of`; all remain bound to the same app lifetime. Allocation chooses a number above both the stored maximum and the slot (`internal/console/lifetimes_create.go:108`, `:113`, `:123`). Terminal allocation rows retain their other columns (`internal/console/lifetimes_store.go:110`, `:116`). Losing an origin or a matching incarnation through a database rollback causes refusal rather than reconstruction.
- The retirement proof remains consistent with the code: N1 uses the captured ETag (`internal/console/lifetimes_retire.go:317`, `:323`); tombstoning preserves the sequence (`internal/provision/lifetime.go:157`), and the canonical writer advances it (`internal/provision/record_sequence.go:167`, `:172`). §5 excludes unproven terminal outcomes. The proposed evidence must survive recovery and be persisted before tombstone removal, as required by proving it before N3.
- The whole-prefix staging refusal matches promotion's read boundary (`internal/activator/backend_exec.go:3849`, `:3862`). Seed exclusion covers the purge before the warm-file test (`internal/activator/backend_exec.go:988`, `internal/activator/seedplace.go:282`, `:290`). Neither #661 nor the accepted sibling-box wake behavior is reopened here.

This is round 3 of 3. Apply the P2 coverage fix without another review round; no P1 remains outstanding.

**READY AFTER FIXES**
