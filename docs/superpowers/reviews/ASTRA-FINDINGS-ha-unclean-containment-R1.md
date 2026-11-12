Static review of `ae1b8cca..08aed1c1`: **one P1 and one P2**. No files changed; no tests run.

**A. P1 — successful finalization does not prove `settled`.**

**Fault family: completion of the previous holder’s storage requests.** `ReleaseMarker` sets `Settled = err == nil`, and `closeHA` does the equivalent. However, Litestream’s `Store.Close` cancels background requests, joins their goroutines, and returns database-close errors—not the outstanding requests’ server-side outcomes. An unclean release can therefore carry `settled:true` while a cancelled snapshot, compaction or retention request can still land. The successor immediately acquires and starts using the same prefix. This bypasses the requested containment even within the lease-term margin. See [release.go:304](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/lease/release.go:304), [release.go:328](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/lease/release.go:328), and [Litestream store.go:236](/home/paulca/go/pkg/mod/github.com/benbjohnson/litestream@v0.5.14/store.go:236).

**Fix:** preserve the explicitly required clean-marker exception, but make replicated **unclean** releases wait unless completion is actually established. A successful final sync alone cannot grant that exception.

For markers correctly classified as unsettled, the acquisition paths are sound: ordinary acquire, duty acquire, same-box recovery and drain take share the decision table; adoption also checks before importing. Placement and forwarding supply routing advice, not acquisition authority. Current legacy acquisition refuses HA markers. Failed `Replicate` and `Checkpoint` releases conservatively remain unsettled.

Files and wake state need a distinction: object uploads use immutable keys and manifest publication uses compare-and-swap, so they do not share the unconditional L0 overwrite mechanism. Nevertheless, a timed-out files publication can remain outstanding despite successful replica finalization; `settled` does not establish completion of all lease-scoped writes. See [publisher.go:199](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/hostfiles/publisher.go:199) and [publisher.go:342](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/hostfiles/publisher.go:342).

**B. Verdict — `At + term` is a reasonable mitigation under the existing clock assumptions.**

Production callers stamp `At` after finalization. Unlike the previous lease expiry, it therefore leaves a whole nominal term after the last possible send. Obligation retries preserve the original body and timestamp; a delayed retry should not restart that interval. See [release.go:58](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/lease/release.go:58) and [owed.go:284](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/lease/owed.go:284).

This remains a clock-dependent margin, not a completion guarantee. Allowed opposing clock offsets can shorten it by roughly four seconds. A far-future `At` extends the outage without a cap; zero `At` explicitly bypasses the wait. Existing production writers supply timestamps, but missing timestamps should ideally fail closed rather than receive a production exception for test fixtures. See [lock.go:43](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/hafresh/lock.go:43).

**C. P2 — clean releases now prevent pool withdrawal from completing.**

**Fault family: agreement between local and remote release evidence.** `releaseHAClean` writes the local record with `Settled == false`; `Replicator.ReleaseMarker` changes its private copy to `true`. Pool withdrawal compares the complete markers, finds them different, then rejects the fallback because the remote marker still names this box. A normally sleeping host can consequently remain pending indefinitely unless another owner acquires it. See [harelease.go:223](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/activator/harelease.go:223), [release.go:304](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/lease/release.go:304), and [poolwithdrawal.go:190](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/activator/poolwithdrawal.go:190).

**Fix:** construct consistent release evidence before writing either record, or explicitly define which fields withdrawal compares. Add a real-release-to-withdrawal regression test.

The intended new waits cover failed finalizations, abandonment, and releases after building a store—including successful checkpoints. Pre-replication failed wakes and adoption remain immediate. Files-only failures remain immediate under the current implementation.

`HeldError` carries the correct deadline. Marker owners fail `ParseOwner`, so forwarding reports no holder rather than redirecting to the releaser. Resident pacing uses the deadline. Background duties, however, only persist `NotBefore` for owner locks, and lease-loss recovery retries every ten seconds: these continue probing during the wait. See [haduties.go:315](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/activator/haduties.go:315).

**D. Verdict — compatible encoding, incomplete containment during rollout.**

Old binaries still take these markers immediately. New binaries wait on old unclean markers with timestamps; old clean markers remain immediate. The added field does not itself create an acquisition loop, but containment cannot be claimed fleet-wide until every possible acquirer is upgraded. `expires_at` remains 1970, so expiry-only readers also receive no protection. See [lock.go:76](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/hafresh/lock.go:76).

**E. Verdict — recovery is not bounded by “15 minutes down.”**

If G6 stops the holder and finalization fails, recovery waits until **15 minutes after `At`**, then still needs acquisition and restore. Stopping and finalization precede that timestamp. If the marker cannot be published, the existing expired-owner rules apply; another box still needs termination proof. Conversely, merely setting `Clean=false` does **not** guarantee a wait because of A.

G6’s implementation is outside this reviewed commit; these are the integration conditions it must satisfy.

**F. Verdict — the new tests witness the failed-final-sync case, but miss the exemptions.**

The delayed-write test checks immediate refusal, lets the old write land inside the term, then verifies restored successor data. Removing the wait would fail it. See [unclean_marker_test.go:250](/home/paulca/amadan.net/carlos/platform/.claude/worktrees/ha-unclean/internal/lease/unclean_marker_test.go:250).

Missing coverage: successful finalization with an outstanding monitor request; real clean release followed by pool withdrawal; failed `Replicate`/checkpoint releases; delayed obligation replay preserving the deadline; and uncertain files/wake publication.

**NOT READY — P1 A remains; P2 C also needs correction.**