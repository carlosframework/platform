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
}
