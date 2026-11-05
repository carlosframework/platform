package regionha

import (
	"os"
	"strings"
)

// Every protocol rule the model enforces has a name here. The mutation
// harness runs one prebuilt test binary with RHASIM_MUTATE set to one rule
// name (or a comma-separated combination) and requires the sweep or the
// rule's witness to violate an invariant. A rule whose mutation nothing
// catches is either redundant or untested, and the run says which.
//
// Never edit `mutated` in place; the harness sets RHASIM_MUTATE.
var mutated = ""

// RHASIM_MUTATE sets `mutated` for one run of a prebuilt test binary, so
// the mutation harness never edits or copies the source (mutate.sh).
func init() {
	if v := os.Getenv("RHASIM_MUTATE"); v != "" {
		mutated = v
	}
}

// on reports whether a rule is enforced: false only when the mutation set
// names it.
func on(rule string) bool {
	for _, m := range strings.Split(mutated, ",") {
		if m == rule {
			return false
		}
	}
	return true
}

// allRules is the mutation list, in the plan's order (Task 14), each with
// the code it stands for. The model drives the real decisions
// (hafresh.DecideAcquire, DecideKeep); a mutation changes only what the
// model hands them or does with their answer, the way a regression in a
// caller would.
var allRules = []string{
	"sidecar-stamp-ignored",
	"sidecar-ignores-served-pools",
	"legacy-sidecar-counted-covered",
	"start-before-client",
	"started-waits-for-inventory",
	"ack-with-dead-releaser",
	"superseded-without-bound-successor",
	"reuse-staged-rows-without-manifest-digest",
	"null-is-home",
	"proof-cache-per-host",
	"proof-absence-not-cached",
	"proof-positive-not-cached",
	"ignore-termination-event",
	"skip-departure-scan",
	"scan-owners-not-releasers",
	"delete-before-import",
	"ack-before-import",
	"skip-age-on-unchanged-index",
	"replay-overwrites-delivered-timer",
	"duty-ignores-owner",
	"take-before-expiry",
	"complete-import-without-marker",
	"marker-keeps-dead-releaser",
	"release-412-is-adopted",
	"sidecar-absence-means-covered",
	"missing-edges-is-irrelevant",
	"local-progress-overrides-new-lease",
	"delete-denied-is-complete",
	"complete-old-inventory",
	"restamp-stale-recordview",
	"proof-needs-live-ec2",
	"proof-wrong-lifetime",
	"proof-before-expiry",
	"proof-authorizes-import",
	"coverage-stops-consumer",
	"blocked-departure-starves-peer",
	"finalizer-counts-as-visitor",
	"hrw-ignores-pool",
	"placement-ignores-expired-owner",
	"placement-ignores-switch",
	"placement-ignores-suspect-box",
	"placement-refusal-clears-suspect",
	"placement-requires-published-self-host",
	"placement-drops-negative-on-refusal",
	"placement-ignores-releaser",
	"placement-ignores-room",
	"placement-local-fallback",
	"placement-onward-hop",

	// the acquire table and the keep decision (I1, I2; spec §9.4, §5.3)
	"expiry-authorizes",   // DecideAcquire: another box's expired HA lease is refused, never taken
	"keep-without-marker", // no marker in the lock (a re-taken own lease) restores; the release record alone never keeps
	"keep-unclean",        // DecideKeep: an unclean marker never keeps
	"same-box-no-proof",   // DecideAcquire: this box's own expired lease only with Proofs.SameBoxEmpty
	"marker-before-final", // releaseHAClean: Final and Finish, then the record, then the marker; no write after it

	// cleanup, the shared take loop, files and the first wake (r2.1, r2.6)
	"cleanup-deletes-lock",         // every unclean release writes a marker; lease never deletes an HA lock (r2.1)
	"legacy-fallback-on-ha",        // a lost condition re-reads and reclassifies; never litestream's AcquireLease (r2.6)
	"publisher-outlives-release",   // stopFiles joins the publisher (its in-flight snapshot) before Final
	"first-wake-ignores-leftovers", // an absent lock is created only over an empty prefix

	// the legacy path, obligations and containment (r3.1, r3.2, r3.3)
	"legacy-takes-ha-lock",           // takeLegacy answers HALockError for an HA-format lock and writes nothing (r3.1)
	"obligation-in-memory-only",      // a failed marker PUT is persisted before its error returns (r3.3)
	"recover-without-sweep",          // sameBoxEmpty needs this agent's startup sweep to have proven every unit stopped (r3.2)
	"marker-before-slice-empty",      // releaseHAClean holds the release until the host's slice reads empty (r3.2)
	"failed-wake-before-slice-empty", // cleanupFailedWake and the reaper hold an HA release until the host's slice reads empty (haHostEmpty, final review F1)

	// takeover of a terminated box's hosts (P1b-1, N-HA9)
	"takeover-unconfirmed",   // Proofs.OwnerTerminated: true only once EC2 shows the owner terminated, never for a box alive or hung
	"takeover-before-expiry", // the takeover row needs the lock expired too: an upload the dead process sent lands within its lease (N-HA9)
	"no-takeover",            // a survivor of the pool takes a terminated owner's expired lock: the host comes back
}
