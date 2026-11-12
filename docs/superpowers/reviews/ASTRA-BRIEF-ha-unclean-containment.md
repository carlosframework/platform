# Astra review brief: region HA containment, unsettled release markers wait a lease term

Repo worktree: /home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean, branch
ha-unclean-marker-waits, commit 08aed1c1 on origin/main ae1b8cca. Review `git diff ae1b8cca..08aed1c1`.
Code and spec reading only: no edits, no pushes. If you build or test, leave GOCACHE unset. One round.

## Background
Your own wake-race review (~/.cache/ha-flakes/wake-race/FINDINGS.md, P1 B) found that an unclean HA
release lets a successor take the lock at once, restore to P, and write its own L0 [P+1..P+1] into the
shared prefix, while the old holder's timed-out upload of the same key can still be applied by S3 and
replace it. Paul ruled (2026-11-12): containment now, storage generations later (designed separately,
not in scope here). The containment brief: "an UNCLEAN release marker no longer allows immediate
takeover. Successor waits until the lock's expiry exactly like the expired-owner rows; clean markers
unchanged (held requests' fast handover depends on them)."

## What the commit does (verify it; do not trust it)
- hafresh.Marker gains `settled` (omitempty). Settled = no replica write outstanding: the replicator's
  finalization (final sync + store close) succeeded, or nothing replicated under the lease.
- hafresh.DecideAcquire takes a lease term. Clean or settled marker: take. Unsettled: ActHeld (reason the
  marker owner, Decision.Until = At + term) until now > At + term, then take. No termination proof for
  markers. A marker with zero At is treated as open (every production marker has At; many test fixtures
  lack it). The author chose At + term over recording the lease's ExpiresAt: At is stamped after
  finalize, so it bounds every send time, and it does not depend on renewer health.
- Writers: Replicator.ReleaseMarker (settled = finalize err nil), closeHA (same), Held.Release and
  Held.ReleaseMarker (settled unless the handle built a store: new Held.stored set in newStore), the
  acquire's late-ack cleanup (settled). activator.releaseHAClean goes through Replicator.ReleaseMarker.
- AcquireHA's HeldError.ExpiresAt is Decision.Until (Retry-After). Adoption (haadopt.go) defers on an
  unsettled marker before importing. Spec rev 6.7 (§5.2, §9.4, §9.8, §9.9). The sim models settled.
- Tests: internal/hafresh/acquire_test.go (table, JSON), internal/lease/unclean_marker_test.go (settled
  paths taken at once; unsettled held then taken; the HA late-write witness), activator haadopt cases.

## Questions, in order
A. Does the rule close the containment's intent: no successor (any box, same box included, adoption
   included) creates a new history in the shared prefix while a write the old holder sent before its
   marker could still land, up to the N-HA9 margin? Walk every marker writer and every acquire path
   (AcquireHA, AcquireHAForDuty, adoption, the drain's take, haplacement/forwarding, legacy readers that
   read markers as free). Is any path still taking an unsettled marker early, or marking settled when a
   write may be in flight (e.g. Store.Close's cancelled monitor passes on a "successful" finalize; a
   failed Replicate; Checkpoint; files and wake-state publishes under the lease)?
B. Is At + term the right bound vs the lease's ExpiresAt or the S3 object's Last-Modified? Clock skew,
   a marker obligation retried much later (owed.go, RetryPending: is At the time of the first attempt?),
   a far-future At, zero At.
C. Availability: what newly waits 15 minutes in normal operation? Which unclean releases are settled
   (files incomplete, failed wakes) and which are not? Is ActHeld with the marker owner handled sanely
   by callers (errLeaseHeld, haforward's holder header, held requests §25, the coordinator, the suspect-
   holder observer, wakefaillog)? Retry storms?
D. Mixed fleet and rollout: old binaries ignore `settled`; new binaries read old markers as unsettled.
   Anything that strands a host or loops?
E. G6's write fence deliberately produces unclean releases (a fence trips, the holder stops). How do the
   two combine: time to recover after a fence trips, and is anything worse than "15 minutes down"?
F. Tests: do they witness the rule (would a regression be caught)? Anything important untested?

## Output
Findings with P1 / P2 / P3 severities and file:line citations. Answer A-F in order, each with a short
verdict line first. Be concise.
