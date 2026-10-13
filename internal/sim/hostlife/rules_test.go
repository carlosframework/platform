package hostlife

import (
	"os"
	"strings"
)

// Every protocol rule the model enforces has a name here. The mutation
// harness (spec §14.2) runs one prebuilt test binary with HOSTLIFE_MUTATE
// set to one rule name (or a comma-separated combination), and requires at
// least one seed to fail. A rule whose mutation no seed catches is either
// redundant or untested, and the run says which.
//
// Never edit `mutated` in place; the harness sets HOSTLIFE_MUTATE.
var mutated = ""

// HOSTLIFE_MUTATE sets `mutated` for one run of a prebuilt test binary, so
// the mutation harness never edits or copies the source (mutate.sh).
func init() {
	if v := os.Getenv("HOSTLIFE_MUTATE"); v != "" {
		mutated = v
	}
}

func on(rule string) bool {
	for _, m := range strings.Split(mutated, ",") {
		if m == rule {
			return false
		}
	}
	return true
}

// allRules is the mutation list, in spec order. The comment names the
// finding or spec section each rule answers.
var allRules = []string{
	// claim spec
	"claim-op-exclusive",       // C2/§4: one operation at a time
	"claim-cas-opid",           // C2: every CAS conditional on op.id
	"revalidate-before-effect", // C3: a worker re-reads under its lease before acting
	"sign-before-safeuntil",    // C3/§3.1: a paused round signs only before its lease's SafeUntil
	"sign-at-check",            // model 18: signed at the check, so S3's age limit bounds any later pause
	"sdk-no-resign",            // claim rev 5 C3 (CC19): the SDK\'s retry resends the original signature
	"location-per-incarnation", // claim rev 4 C3a (J2-R2-1): no location shared between incarnations
	"fresh-admission",          // C4: admission reads the claim fresh
	"exec-admission",           // C4/K1: op.exec names this box (and the role column, which is op.exec here)
	"recovery-pass",            // C2/§8: console claim-recovery pass
	"fresh-incarnation",        // §5.1/R3-12
	"touched-incomplete",       // §9/J-N5: adopted legacy parks every region
	"legacy-discovery",         // this model's finding: park legacy residue at adoption
	"obligations-block-ops",    // this model's finding: no op over a pending chore
	"park-by-version",          // C3/J-N1: destructive calls name versions
	"park-all-versions",        // §6.2 step 5: noncurrent versions too
	"park-skip-lock",           // §6.2 step 2/J-N6
	"retirement-ids",           // §6.2/J-D5/J-N7
	"hostguard",                // §6.4/J-N8
	"fence-by-installation",    // claim rev 6.5 §6.4 (R3-3): a new installation of a retired incarnation sets its own active stamp; the mutation is rev 5.2's marker, retired for good
	"fence-stamp",              // claim rev 6.5 §6.4 (R4-2): a writer is admitted only if its stamp equals the active stamp; the mutation admits any writer for the incarnation while one is active
	"purge-reserve-first",      // §5.3/J-N9
	"purge-adopts",             // this model's finding: purge claims unclaimed legacy records first
	"purge-journal",            // this model's finding: the reservation is the purge's journal
	"admission-registration",   // claim rev 4 §5.1 step 0, §5.3 step 1b (J2-R2-2)
	"registration-recovery",    // CC16: a registration is a lease, so a dead create cannot block purge
	"registration-check",       // claim rev 5.1 §5.3: the creator re-reads its registration before its claim CAS (cheap, not sufficient)
	"purge-claim-fence",        // claim rev 5.1 §5.3 (CC21): purge fences a free host claim before removing a registration
	"fence-etag",               // claim rev 5.2 §5.1 (CC22): the creator's claim CAS is If-Match the ETag read at registration (If-None-Match: * if absent); a 412 restarts the create
	"claim-never-deleted",      // claim rev 5.2 C5a (CC22): a claim object is never deleted; a fence on an absent claim is released by writing free
	"cancelled-creates",        // claim rev 4 §5.1 (J2-R2-7): a late record PUT is removed
	"orphan-no-deadline",       // CC17: ... whenever it lands, not only before `until`
	"orphan-order",             // claim rev 6 §5.1 step 5 (R3-2): read the record, then the claim fresh, then DeleteIfMatch; the mutation reads the claim first
	"door-by-version",          // §6.5/J-N10
	"door-reread",              // claim rev 4 §6.5 (J2-R2-4): O2 refuses if the holder or op changed
	"strict-spawn",             // §6.1/J-D3
	"evidence-whole-tree",      // §6.1: stray and non-strict processes
	"evidence-from-state",      // §6.1/R2-2
	"watchdog-independent",     // §7.1 self-fencing outside the agent
	"declare-lost-compute",     // §7.2 compute fencing (this model's finding)
	"lost-quarantine",          // §7.2
	"floor-boot-recovery",      // §10/J-N12
	"participant-rows",         // claim §2/R2-4
	"stale-hold-release",       // this model's finding: release a hold whose op ended
	"restore-by-generation",    // C3a + moves rev 6 §5.1: restore replays the claim's generation only
	"restore-overlap",          // rev 7.5 §5.1 (R4-1): the planner takes a file whose range overlaps the one restored so far (litestream's rule); the mutation requires min == current+1 and discards a compacted continuation
	"restore-gap-closed",       // rev 7.5 §5.1 (R4-1): a current file that starts beyond current+1 once nothing extends the range is a gap, and the restore refuses; the mutation returns what it has
	"restore-anchor",           // rev 7.6 §5.1 (R5-1): a cold restore with no level-0 file at its position writes the anchor [cur,cur] before replication starts; the mutation leaves the position to litestream's open
	"root-advance",             // rev 7.6 §5.1 (R5-3): the restore roots at the newest current successor snapshot at or past the pinned one; the mutation roots at the pinned snapshot only
	"anchor-acked",             // rev 7.7 §5.1 step 7 (R6-1): replication opens only once the anchor PUT is acknowledged, and the position is read from the listing; the mutation opens at once with whatever the listing shows
	"return-stamp",             // claim rev 6.5 (R6-4): the CAS that returns execution to the source writes holder.stamp = the source installation's stamp from the journal; the mutation leaves the target's
	"recovery-generation",      // claim rev 6.6 §6.4a (R7-1): a wake with lost replication state is a cold recovery, an installing CAS into a fresh generation; the mutation restarts in the same generation (rev 7.7)
	"closed-marker",            // claim rev 6.6 §6.4a (R7-1): a generation is continued only if closed.json exists with max_txid at the remote maximum and the box's active stamp, and the marker is consumed; the mutation takes any marker as intact
	"close-waits",              // claim rev 6.6 §6.4a (R7-1): a clean close writes closed.json only after every upload returned; the mutation writes it at once
	"newest-l0",                // rev 7.8 §5.1 step 8 (R7-3): every retention path keeps the newest level-0 file; the mutation is rev 7.6's deletion of inputs and of every file below the previous snapshot
	"build-completion",         // rev 7.8 §7.6 (R7-4): generation.json is published only from a completed build, snapshot and anchor acknowledged; the mutation publishes from the intent
	"writer-session",           // claim rev 6.8 §6.4a (R8-1): a warm admission needs the certificate of the observed holder.session and moves the session forward, so a certificate is one-use; the mutation takes the newest certificate of any session and moves nothing
	"admit-everywhere",         // claim rev 6.8 §6.4a (R8-2): every path that opens replication is an AdmitWriter, a committed landing's serving, a probe restart, a reverted source, an opened rollback included; the mutation gates ordinary wakes only
	"exec-writer",              // claim rev 6.8.1 (D1): the AdmitWriter CAS requires op.exec to be this box, in every operation; the mutation admits any box the phase table reaches
	"remote-baseline",          // claim rev 6.9 §6.4a (R9-1): a box never reuses its local database; every admitted writer purges it and restores from the certified remote baseline; the mutation keeps a local database of the generation it opens, as today's activator does
	"writes-lost",              // claim rev 6.9 §6.4a (R9-2): a cold admission whose observed session had no certificate records writes_lost {box: holder.writer_box, generation, session, remote_max_txid} and alerts; the mutation loses the writes silently
	"admit-before-start",       // claim rev 6.10 §6.4a (R10-1): the admitting CAS comes before the app starts, so nothing the app acknowledges is outside a session; the mutation admits after readiness, as rev 7.10 did, and a background acknowledgement before the CAS is lost silently
	"baseline-live",            // claim rev 6.10 (R10-2): an unfinished admission's predecessor is live until generation.json names the new generation; the retire chore is queued then; the mutation queues it at the CAS and sweeps the predecessor as dead
	"admit-bind-op",            // claim rev 6.9 §6.4a (R9-4): the AdmitWriter CAS is bound to the observed op.id and phase, serving's "" compared literally; the mutation compares session and generation alone
	"valid-ltx",                // rev 7.9 §5.1 step 9 (R8-3): an empty generation gets no LTX file, never a zero-TXID snapshot or anchor; the mutation writes [1,0] and [0,0]
	"close-evidence",           // claim rev 6.8 §6.4a (R8-5): a certificate needs every request of the writer's lifetime returned with success and no retry after a timeout; the mutation looks at the level-0 queue alone
	"quiet-before-ack",         // this model's finding (late writes after a park)
	"straggler-sweep",          // claim rev 5 §6.2a (CC15): the at-rest sweep
	"sweep-staging",            // CC20: the sweep also covers moves/<host>/
	"sweep-namespace",          // claim rev 6 §6.2a (R3-4): the sweep discovers locations from the namespace; the mutation reads the capped retired_incarnations
	"live-set-region",          // claim rev 6.5 §6.2a (R4-3): the live set is {authoritative region, location, generation}; the mutation exempts matching keys in every region
	// moves spec
	"record-first-close",        // rev 7.23 §7.5, §19 K8 (ruling M4): a move's close CASes the record (move into last_move) before the claim's release, and the recovery pass releases from last_move; the mutation is rev 7.22's claim-first close, whose record half the recovery pass wrote after the release
	"seal-by-version",           // J-N2: landing copies sealed versions
	"staging-quiet",             // J-N2: staging retired after its writers' horizon
	"commit-before-open",        // INV-5
	"hold-op-open",              // §5.2 conditional open
	"start-check",               // INV-4: markers agree
	"start-check-claim-gen",     // rev 6 §5.1 (R2-8): and name the generation the claim expects
	"generation-conditional",    // rev 7.1 §5.1 (model 29): generation.json is written If-Match the marker it supersedes
	"markers-last",              // R2-6
	"revert-journal",            // J-N11
	"fence-converts-moving",     // moves rev 7.20 §7.10, claim rev 6.28 §4: a terminated source of a pre-flip move converts the op to relocating at pinning (exec none, stamp and generation kept, obligations untouched, the lane's park queued); a replacement box of the region takes it; without the rule the move never converges
	"rollback-journal",          // R2-3
	"dirty-return",              // INV-2
	"seal-return",               // rev 7.11 §7.8: a rollback whose source replica stops short of the stopped database returns the seal
	"clean-return-identity",     // claim rev 6.12, R11-4: the predecessor is the last admitted writer, and a clean return with src_covered declares nothing
	"foreign-region-uncovered",  // claim rev 6.14 item 5: a predecessor in another region stays uncovered, never queued into its region from here (R12-3)
	"cover-at-park",             // claim rev 6.14 item 6: CoverRegionPredecessors inside the CAS that queues a region's whole-location park (R12-3)
	"session-scoped-loss",       // rev 7.13 §14.2.3: a writes_lost record exempts the writes of the session it names, no other (R12-1)
	"probe-window",              // rev 7.13 §7.7: a probe attempt's deadline is checked before the start and before readiness is accepted (R12-2)
	"absent-marker-origin",      // rev 7.12 §6.4: the sweep reads an absent generation.json as the origin (R11-1), isolated from baseline-live
	"persisted-park-scope",      // claim rev 6.15 §2: a remote chore's park scope is persisted, so a retry after an agent restart keeps the original evidence time (R13-4)
	"holderless-park",           // claim rev 6.15 §6.2a: a free host's sweep is a holderless parking op that blocks the successor create until FreeAfterPark (R13-4)
	"covered-baseline-refused",  // claim rev 6.22 §6.2a: walking an unfinished run, a covered foreign link is passed over and a covered local generation reached as a needed baseline refuses the start (R13-1)
	"restore-selected-baseline", // rev 7.15 §5.1: the start restores the generation the run walk selected, rooted at [1, 1], as the oracle does; not the marker's alone (R14-1)
	"unique-declarations",       // claim rev 6.22 item 2: writes_lost plus additional_writes_lost, unique by (box, session); the source's cut session joins the list and is never declared twice (R14-2)
	"scope-membership",          // claim rev 6.24 §2: a park executes strictly within its scope's namespace; the legacy instances/<host> scope excludes child incarnations and an instances scope never touches moves/ (R16-1, R16-2)
	"lost-return-park",          // rev 7 §7.10 (model 27): declare-lost parks a return lane the lost target had begun (rev 7.2: a biased schedule stops the target mid-return)
	"target-park",               // R2-5/INV-10
	"abort-target-owner",        // J-N13
	"timer-freeze",              // J-N14 runner bookkeeping
	"timer-canonical",           // J-N14 prune path
	"cut-deadline",              // J-N15
	"readiness-key",             // T2
	"source-readiness",          // S1: the source can run the instance before the cut
	"readiness-quiet",           // T12: the target region's quiet_after has passed
	"files-carried",             // §8 (the kpmg outage)
	"config-before-probe",       // L3 (the kpmg outage)
	"recovery-current-inputs",   // rev 6 §7.7 (J2-R2-5): a recovery probe is not bound to the move's pinned inputs
	// region HA (two boxes per region, L18)
	"create-choice-once",        // region HA §5.2, claim P5-D2/P5-D6: the create's executor is chosen once and recorded in the intent; recovery never substitutes, it cancels a create whose box is gone
	"reloc-start-guard",         // region HA §5.8, claim §4 CC11 as L11 amends it (plan 1b-next RelocationStartGuard): a park-generation in the region never blocks a relocation start; a park-replica in the region and a park-local on the target or a live source do
	"reloc-exec-ack-barrier",    // claim D6, region HA §5.8 (requireAcks): every participant's execution lease is current before the operation leaves starting or hands op.exec to the target
	"reloc-release-first",       // region HA §5.8 releasing, A3-2 (PinAfterRelease): pinning cites the source's journaled release; the mutation pins while the source still runs
	"reloc-pin-reaches-release", // region HA §5.8 (JournalPin): a pin after a release reaches its final_txid; the mutation pins the listing as it stands
	"reloc-failover-pin-delay",  // region HA §5.8 (JournalPin, FailoverPinDelay): a failover pins no earlier than the fence's observed_at plus 30 s; a loss bound, not a safety bound (expected miss)
	"reloc-exec-only-installs",  // region HA §5.8 Exclusion, HA2: only op.exec builds P and makes the local install; the mutation lets every box of the region materialize
	"reloc-install-receipt",     // region HA §5.8 B1-2 (RecordLocalInstall, ToProbing): probing needs a receipt for exactly op.exec and install_stamp; the mutation lets a replacement inherit its predecessor's and skip its install
	"reloc-no-reinstall",        // region HA §5.8 B2-5 (RecordLocalInstall after preparedOpened): after P's first admission the local install is never remade; the mutation reapplies the pinned wake state on every agent restart
	"reloc-released-coverage",   // claim §6.4a item 2, L9 (AdmitWriter): released only on the admission opening P whose predecessor is exactly the flushed release's box and session and whose pin reached final_txid; the mutation grants it to every first opening of P, a failover's included
	"reloc-row-cases",           // region HA §5.3, L12 (hostbox.RelocationRow): the former executor's row is held once its admission fence closed; the mutation reopens it as a stale hold (an admission fence: caught with exec-admission and its partners)
	"reloc-replacement-cap",     // region HA §5.8 (replaceTargetSlot, MaxTargetReplacements): a third replacement of the target marks the operation stuck; an operator bound (expected miss)
	"reloc-enrolled-only",       // region HA §2, HA7 (eligibleBoxes): an unenrolled reference is never chosen as a target; Task 3 gives it its witness
	// plan 1b-next rev 16's additions to the phase table (rev 2 of this plan)
	"reloc-drain-needs-writer",      // 1b-next ruling 11 (Worker.Start): a host that never admitted a writer is never drained, only failed over; liveness (expected miss)
	"reloc-ack-before-pinning",      // 1b-next rev 4 N6 (PinAfterRelease requires requireAcks from releasing): a target replaced in releasing acknowledges before the operation leaves the phase; defence in depth (expected miss)
	"reloc-pin-claim-gen",           // 1b-next ruling 16 (JournalPin, RecoveryPinKey pin-<gen>.json): a pin is journaled only against the claim version it was selected against; the mutation journals a pin selected before a nested reset
	"reloc-pin-evidenced-empty",     // 1b-next ruling 15 (JournalPin, StorePinner's Empty evidence): an empty pin needs a release flushed at 0 or a holder that never had a writer; otherwise stuck for an operator; the mutation pins the empty listing and the install loses the durable writes (caught by its witness, INV-2)
	"reloc-release-deadline",        // 1b-next ruling 14 (Worker.releaseOverdue, ReleaseDeadline): a release not journaled 10 minutes after releasing or probe-failed began marks the operation stuck; the mutation waits forever (INV-3)
	"reloc-probe-attempts",          // 1b-next ruling 19 (BeginProbeAttempt, MaxProbeAttempts): each probe attempt is counted in the claim before it is made, the fourth is probe-failed; liveness (expected miss)
	"reloc-ensure-local",            // 1b-next rev 15 finding 2 (Effects.EnsureLocal): before P's first admission the local install is verified, and restored under the same install_stamp if a lost lease's scoped cleanup retired it; the mutation admits over a missing install
	"reloc-verify-receipt",          // 1b-next rev 16 finding 1 (Effects.VerifyReceipt, MarkStuck in probing): after P opens, a missing or different receipt marks the operation stuck before any further admission; the mutation makes the attempt anyway
	"reloc-prepared-opened-journal", // 1b-next rev 12 S1 (prepared_opened, PreparedOpened): P's opening is journaled with its admission and outlives holder.admissions' trim; the mutation reads the trimmed list and remakes the install after P opened
	// termination, the fence and the replacement table (Task 3)
	"fence-terminated-only",     // region HA §5.9 "What never counts", H10, H19 (termfence.Verify, VerifyFence): only a terminated, enrolled box is fenced; the mutation fences a stopped box, which may start again with its disk
	"fence-discharge-qualified", // region HA §5.9, L3, H19 (fenceBox with LocalDischarge): a fenced box's park-local chores are discharged automatically only when every volume record qualifies; the mutation discharges regardless (INV-26)
	"fence-declares-timers",     // moves §7.10, region HA §5.9 (the D4 loss record, timer knowledge partial): the timers acknowledged on a fenced box are declared lost and alerted; the mutation drops them silently
	"fence-reassigns-regional",  // 1b-next rev 6 finding 2 (fenceBox, as DeclareLost's reassign_regional): the fence passes the dead box's park-generation and park-replica chores to its region; the mutation leaves them with the dead box, where nothing runs them
	"reloc-source-loss",         // region HA §5.8 B1-6 (FenceSource): a source terminated before its release is journaled makes the operation a failover, which declares its writes; the mutation takes it as released at what the remote holds
	"reloc-replacement-table",   // region HA §5.8 (ReplaceTarget): a target lost after P's first admission is a nested failover from holder.generation; the mutation resumes at installed with the same P (the admission rules refuse the reopening: expected miss, see expected-outcomes.txt)
	"reloc-replace-not-owing",   // 1b-next rev 6 finding 1 (replaceTargetSlot's ErrPendingChore, Worker.next's LocalChoreBoxes): a replacement target never owes a park-local for the host, in the chooser and inside the CAS; the mutation lifts both for a relocation's target
	"reloc-exhausted-fence",     // 1b-next ruling 23 as rev 9 amended it (FenceExhaustedTarget): an exhausted target's fence while the live source is op.exec records stuck and changes nothing else; the mutation is rev 8's, op.exec none at pinning, revoking the source without its stop evidence
	// the files publisher, the files pin and the files live set (Task 4)
	"files-pin-exact",         // region HA §5.8 the pinned recovery set, B2-4 (RecoveryPin.FilesManifest, StorePinner, ruling 21's retained copy): the local install applies the manifest version the pin names; the mutation reads the newest at install time. A determinism rule: a later PUT adds a version nothing reads (expected miss)
	"files-live-set",          // region HA §5.6, L13, claim §6.2a (the classifier's files live set, 1b-next rev 12 finding 1's referenced origins): a park-generation never archives the live manifest of the chain, holder.generation's, P's or the pinned one; the mutation archives them with their dead generation
	"files-prepared-seq-zero", // claim rev 6.30 R18-1, moves rev 7.22 §7.6, 1b-next rev 15 finding 1 (CopyPinnedManifest, PreparedAuthority.FilesSeq 0): P's prepared manifest is at sequence 0 and the session publisher starts at 1; the mutation keeps the source's sequence, so a later pin takes the stale prepared manifest over the session's (INV-28)
	// plan 1b-next rev 17 to 19's fixes for the model's findings F1 to F3 (rev 3 of this plan)
	"reloc-no-spare-bound",     // 1b-next ruling 26 (rev 17, F1): probe-failed with no eligible spare is stuck ReleaseDeadline after probe_failed_since, never sent to the source; the mutation waits for ever (INV-3)
	"reloc-dead-target-bound",  // 1b-next rev 18 finding 2 (FenceTargetWithoutSpare): a dead target with no spare is fenced into stuck ReleaseDeadline after its observed_at; the mutation waits for ever (INV-3)
	"reloc-abandoned-prepared", // 1b-next ruling 27, rev 18 finding 3 (abandonPrepared, abandoned_prepared): every unopened P that is replaced or dropped, on every path, is parked at completion; the mutation records none (INV-10)
	"files-pin-needs-key",      // 1b-next ruling 25 as rev 18 amended it (F2, L21): a nonempty database with an admitted writer pins only a manifest carrying instance.key, else stuck; the mutation pins it keyless and the install mints a fresh key (INV-4)
	// Astra's round 1 on this plan (rev 4)
	"reloc-stuck-refuses-admission",    // 1b-next relocationAdmission's stuck check (ruling 9, R1-16): a stuck operation admits no writer, the live source's ordinary wake included; the mutation admits it
	"ha-sole-box-eligibility",          // region HA §2 with region HA on: the last remaining box of a region is checked for enrollment, key, executable, lost and park-local like any other; the mutation keeps the one-box shortcut
	"reloc-pin-delay-every-fence",      // JournalPin checks every retained fence observation, after a release too (a target replaced after the source's release); the mutation skips the delay once a release exists
	"reloc-deadline-from-observed-at",  // FenceTargetWithoutSpare's deadline runs from the fence record's observed_at; the mutation runs it from the termination, which no worker saw
	"tie-hash-host",                    // claim P5-D2, 1b-next R18-2 (ExecutorChooser hashes the record's host): the tie-break is SHA-256(host + "\x00" + box); the mutation hashes a constant name
	"files-origins-referenced",         // 1b-next rev 12 finding 1 (filesPin's referencedOrigins, R11-1): the pin authorizes the generations the pinned manifest's objects lie in, never only those the trimmed admission list names; the mutation refuses an unchanged file's old origin and the failover waits for ever (INV-3)
	"files-objects-region-bound",       // §5.6 region binding (filesPin: the object in this region's data bucket): a host that came from another region uploads its unchanged files again before naming them; the mutation keeps naming the source region's objects and the failover can never pin (INV-3)
	"files-live-set-moves-parks",       // finding F4 (rev 4), claim §6.2a: moves' parks (a push's whole-location park, a landing's install park, a rollback's return park) keep the files live set; the mutation archives it with the rest and the next failover can never pin the live files (INV-3)
	"reloc-clear-after-cleanup",        // 1b-next ruling 20 and rev 6 R4-5 (Finish clears the record only after a successful scoped cleanup): a failed cleanup keeps the controller record, which blocks executable updates (claim §11's witness); the mutation clears it and an update runs over the unfinished cleanup (INV-29)
	"fence-converts-committed-landing", // finding F5 (rev 4; claim §11 "automatic target loss racing the record commit CAS"): a landing whose record committed and whose target is then terminated becomes a failover in the target's region; the mutation leaves it to the operator, and it never completes (INV-3)
	"reloc-release-needs-receipt",      // rev 11 (Astra round 8; 1b-next rev 19 Task 7 Release, RecoveryReleaseDrain): recorded positions finish a release only for the controller that recorded them, or with root's durable receipt after a restart; the mutation replays the positions alone (TestReleaseRefusedAfterACrashBeforeTheReceipt, TestOperatorStopsATargetWithNoReceipt)
	"operator-stop-unrecoverable-only", // rev 10 (Astra round 7; plan ruling 13, no 1b-next code): the operator stops a live target that has not released only when its release is unrecoverable (no recorded flush, and the session's replicator or its files gone); otherwise the resolve resumes the release; the mutation stops every such target (TestOperatorResumesASlowRelease, TestOperatorResumesARecordedFlush)
	"reloc-release-needs-flush",        // rev 9 (Astra round 6; 1b-next rev 19 Task 7 Release, relocationFlushDB, ReleaseFlushFiles, ReleasePositions): a release needs the session's own replicator and the box's own files directory, or the positions it recorded for this stop; otherwise none, and the deadline makes the operation stuck; the mutation journals the remote position with Flushed false (TestReleaseRefusedAfterACrashBeforeTheFlush, TestReleaseReplaysTheRecordedFlush)
	"reloc-fence-pending-blocks",       // rev 8 (Astra round 5; 1b-next rev 19 Worker.Step returns w.replace(...) before its phase switch): while a relocation participant's fence is pending (a dead target, no spare, before its deadline) no regional phase transition runs; the participant's own release still does; the mutation goes on into the phase switch (TestPendingTargetFenceHoldsThePhase)
	"reloc-name-before-pin",            // rev 7 (Astra round 4 finding 1; 1b-next rev 19 Worker.pinning): a relocation at pinning with no target names one before it selects a pin, on every path; the mutation pins first, and a manifest that lands while no box is eligible is left out (a loss bound: TestConvertedMoveWaitsForATargetBeforeItsPin)
	"reloc-failover-start-guard",       // rev 7 (Astra round 4 finding 3; 1b-next rev 19 Worker.Start, StartRelocation): a serving executor's failover starts only with an eligible target, the app admitting the registration (and its recheck) and RelocationStartGuard with the source fenced; the mutation starts at once (TestFailoverStartWaitsForAdmission, TestFailoverStartWaitsForParkReplica)
	"reloc-failover-ack-before-pin",    // rev 5 and 6 (Astra rounds 2 and 3; 1b-next rev 19 PinFailover): an initial failover (op.PinFailover, the model's starting) selects its pin only after the target is named and every participant acknowledged; converted moves, nested failovers and replays pin first, as Worker.pinning does; the mutation pins first, and a manifest that lands while the target's controller is unavailable is left out (a loss bound: TestFailoverPinWaitsForTheAcknowledgement)
	"reloc-name-drops-move-target",     // final review Important 1 (1b-next 151261fe, NameTarget; moves §7.10, region HA §5.8): naming a converted move's same-region target takes the move's own target (move_target_box, in the other region) off the participants in the same CAS; the mutation keeps it on the barrier, and a stopped move target holds the relocation at pinning for ever (liveness, expected miss; TestConvertedMoveDropsTheMoveTargetFromTheBarrier)
	"park-evidence-every-box",          // final review Important 2 (cf566b41; hostops RetirementEvidence.VerifyObligation, collectEvidence over the inventory; claim §6.2a): in a two-box region a park-replica or park-superseded run by a box that is not the executor waits for every live box of the region not on lost to publish its stop evidence for the operation; the mutation parks on the owner's evidence alone, and the sibling writer's replicator ships into the parked region (INV-10, seed 819; witness)
	// Astra's joint round 1 on the two-box model
	"files-live-region",      // joint round 1 finding 1, claim §6.2a (the live set is {authoritative region, location, generation}; region HA §5.6, L13): the files live set is region-qualified: holder.generation's manifests, the pin's, P's, the chain's newest and the objects they or a box's files directory name are live only in the files home (filesHome: the authoritative region, and while a relocation runs its source region holds the whole files live set), and the newest manifest is read only in the key's own region; the mutation reads every region, so a manifest PUT landing in the former region after a move's cleanup protects itself and the object it names, and the sweep never retires them (INV-10; witness)
	"files-home-move-phases", // joint round 1 review I1, claim §6.2a and moves §5.1's authoritative-region table: the files home also holds the source region while moving (op.exec none from stopped on), while landing until the move commits (op.Committed: admission does not rule out a clean rollback, joint round 2), and while restoring until the source's return CAS (releasing and released; after a dirty return the newest admission decides until the source's probe is admitted, so the return's install park retires the pre-move generations, moves' D6, a5e8c13f: TestDirtyReturnParksPreMoveFiles); the mutation keeps op.exec's region and a relocation's source only, so a park-generation queued during the move archives the live manifest in stopped, or after the target's admission before a clean rollback, and the source-region failover pins no keyed manifest (INV-30, INV-3 with INV-30 off; wMoveStoppedKeepsLiveFiles, wRollbackKeepsSourceFiles)
	// L18 joint round findings 2 to 4 (regionha_completion_test.go; 1b-next 596fa8b1 and a092ddc2)
	"reloc-probe-stop",                 // finding 2, ruling 49 (Participant's EndProbe, RecordProbeStop, CompleteRelocation's probeStopped): the passed probe's session is stopped with root's receipt and the stop journaled before the serving CAS, bounded by ruling 67; the mutation completes over the running probe, which strands its session across the kind change (INV-31; wProbeStopBeforeServing)
	"reloc-probe-fence-owner",          // finding 2, ruling 75 (relocationStopProbe's FenceAndStopAs, relocationReleaseHold's LiftFenceAs): the probe stop installs its owned activator fence only on an unfenced host or meets its own, and refuses any other owner's with nothing stopped; the lift lifts only its own; the mutation installs over, and lifts, any fence (INV-32; wProbeStopMeetsAnotherFence, wLiftAfterRestartMeetsAnotherFence)
	"reloc-completion-discharge-first", // finding 2, ruling 66 (relocationReleaseHold, DischargeCompleted): C10's discharge succeeds, while the row is still held for the op and the holder is still the stopped probe session, before the hold is released or the fence lifted, and reconcile never releases that hold as stale; the mutation releases and lifts first, and a serving wake moves the holder off the undischarged session (INV-31; wDischargeFailsHoldsTheRow)
	"reloc-completion-mark-last",       // finding 2, ruling 80 (relocationReleaseHold, MarkCompletedDischarged): the mark is written last, after the discharge, the hold's release and the lift; the mutation marks first, so a discharge that then fails is never retried and the barrier lets a successor name the undischarged box (INV-31; wMarkLastAfterAFailedDischarge)
	"reloc-completion-from-claim",      // finding 2, ruling 80 (RelocationRuntime.once, finishCompletion): the pass finds every unmarked completion on this box from the claim record, never from the row, so a mark that failed after the hold's release is retried; the mutation finds it from the row's hold, and the completion is never marked, so nothing ever starts from the host again (INV-3; wFailedMarkRetriedFromTheClaim)
	"reloc-completion-barrier",         // finding 2, ruling 77 (completionBarrier in StartGuard and RelocationStartGuard): no move, delete, purge, push or relocation starts from serving while the completion is unmarked, unless the completion box is on lost or is a failover's cited fenced source; the mutation starts a drain and a move over the undischarged box (INV-31; wSuccessorWaitsForTheDischarge)
	"reloc-completion-claim-mode",      // finding 2, ruling 82 (newCompletionRuntime): the completion pass runs whenever claim mode is on, region HA on or off; the mutation runs it with region HA on only, and a completion pending when region HA is turned off never finishes (INV-3; wCompletionWithRegionHAOff)
	"reloc-completed-handover",         // finding 2, N6 (wireCompletedHandover, relocationCompletedHandover): the first serving wake after a completion hands over from the probe's receipt and stops nothing; the mutation routes it to main's stop, whose serving-shaped fence replaces the probe's, and the handover refuses for good (INV-3; wServingWakeHandsOver)
	"reloc-completed-catchup-hold",     // finding 3, ruling 85 (hostbox completedHold, 1b-next a092ddc2): a source whose reconcile runs only after the target completed holds its row for the completed op until its park-local retires it; the mutation leaves the row its release left ready (INV-33; wDelayedSourceHoldsItsRow)
	"reloc-completion-fenced-exempt",   // ruling 86 (1b-next ca282378: StartGuard's fencedCompletion, ProductionAuthority.completionFence): a delete or purge whose caller verified the completion box's termination fence passes the barrier, as a failover with its fenced source does; the mutation verifies nothing, and a completion box terminated before its discharge while a purge holds admission closed blocks both the purge and the failover for ever (INV-3; wPurgeOverAFencedCompletionBox)
	"reloc-probe-stop-flush",           // ruling 87 (1b-next 6a4eadde, EndProbe through flushStopped): the probe stop stops the writers, flushes the database and files and records the positions before the activator's fence and root's stop, and with another owner's fence it refuses after the flush; a restart before the record has no replicator, so it refuses until ruling 67's deadline; the mutation stops with nothing flushed, and the first serving wake declares writes the probe session acknowledged (INV-34; wProbeStopFlushes)
	"dirty-return-needs-admission",     // Astra joint round 4 item 2 (moves movesinstall.go's targetAdmitted, movessources.go's restoring case): a dirty return ends the source region's files protection, and its install parks the pre-move generations, only when the claim records an admission of this move's generation by the target; src_covered false makes a return dirty without one, and then the pre-move generation stays the source's live state and nothing is parked; the mutation drops the admission check, and the install park retires the manifest the source's next install would pin (INV-30; wDirtyReturnWithoutAdmission)
	"reloc-admits-probe-only",          // L18 joint round 2 finding 3 (hostclaim relocatingAdmission): a relocating claim admits only op.exec's cold probe in probing, so between StopWriters' launch-journal closure and Collect's admission fence no wake of the source admits a writer; the mutation admits the source's wake in starting and releasing, as the model did before (TestNoAdmissionBetweenStopAndFence)
	"reloc-c1-failed-release-refused",  // finding 4, claim ask C1 open (QueueRelocationRelease requires the source in releasing): a live failed target cannot release in probe-failed and reaches stuck at the release deadline, and the operator's resolve stops it; the mutation releases as if C1 had landed (a fidelity guard: TestFailedTargetCannotReleaseWithoutC1)
	"reloc-c11-later-attempt-refused",  // finding 4, claim ask C11 open (Preflight's ErrLaterAttemptUnlaunchable, ruling 58): after P's opening a later cold probe attempt is refused before it is counted, which is probe-failed; the mutation counts and makes it as if C11 had landed (a fidelity guard: TestLaterAttemptRefusedWithoutC11)
}
