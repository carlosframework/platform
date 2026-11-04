package regionha

import (
	"fmt"
	"strings"

	"github.com/carlosframework/platform/internal/hafresh"
)

// The invariants (plan Task 14; spec §21.1):
//
//   - I1, single writer. At every step at most one unit of a host runs,
//     fleet-wide (so at most one box runs it: a second unit on the same box,
//     an orphan beside a new wake, is a second writer too). Every replica
//     write and every manifest write came from the lease holder of that
//     moment: lock.json's owner parses (hafresh.ParseOwner) to the writing
//     box's reference, instance id and agent pid. No two replica writes for
//     a host share a TXID.
//   - I2, no stale serving. When a box starts serving a host, its database
//     (position and content) and its files are S3's: the replica chain's
//     head and the manifest. A copy kept on a clean marker is S3's state by
//     construction; anything else that is kept is not.
//   - I5, liveness of the release (spec §21.1 I5, the part P1a owns),
//     checked once every fault has cleared: a host asleep is never stranded,
//     with no lock over data an HA lease wrote, or behind a lease whose
//     marker was owed and never written. The designed exceptions hold: a
//     host whose agent crashed waits behind its own expired lease for its
//     box's recovery (§9.6), and leftover objects under an absent lock
//     refuse the first wake (the leftover action's, not a lease's).
//     After a termination (P1b-1, r1.4, r2.2): a host behind the lease of a
//     box terminated in truth is held by a live box of its pool once the
//     finalization has given each one a confirmation and a fault-free wake
//     (finalTakeovers). With no live box, I5 does not apply to that host.
//
// MODEL is the model's own consistency: a lock that does not decode.

// fail records a violation of invariant inv, once per invariant id.
func (w *world) fail(inv, format string, args ...any) {
	msg := fmt.Sprintf(format, args...)
	w.logf("VIOLATION %s: %s", inv, msg)
	for _, v := range w.violations {
		if invariantOf(v) == inv {
			return
		}
	}
	w.violations = append(w.violations, inv+": "+msg)
}

// invariantOf is the invariant id a violation string was recorded under.
func invariantOf(violation string) string {
	if i := strings.Index(violation, ": "); i >= 0 {
		return violation[:i]
	}
	return violation
}

// check is I1's state half, at every step boundary: at most one running
// unit of each host.
func (w *world) check() {
	for _, h := range w.hosts {
		var where []string
		for _, b := range w.boxes {
			for _, u := range b.Units[h] {
				if u.Running {
					kind := "main"
					switch {
					case u.Straggler:
						kind = "straggler"
					case u.Orphan:
						kind = "orphan"
					}
					where = append(where, fmt.Sprintf("box%d(%s, agent %s)", b.ID, kind, b.Agent))
				}
			}
		}
		if len(where) > 1 {
			w.fail("I1", "%s runs %d units at once: %s (lock %s)", h, len(where), strings.Join(where, ", "), w.lockString(h))
		}
	}
}

// checkHolder is I1's write half: what is about to be written to h's
// prefix comes from the lock's holder, b's agent pid.
func (w *world) checkHolder(b *box, pid int, h, what string) {
	v := w.view(h)
	if !v.Absent && v.Lock.Release == nil {
		if o, ok := hafresh.ParseOwner(v.Lock.Owner); ok && o.Ref == b.Self.Ref && o.IID == b.Self.IID && o.PID == pid {
			return
		}
	}
	w.fail("I1", "%s: %s by box%d (pid %d), which does not hold the lease (lock %s)", h, what, b.ID, pid, w.lockString(h))
}

// checkServe is I2, as b starts serving h.
func (w *world) checkServe(b *box, h string) {
	if !w.groupAllowed(b) {
		w.fail("A1", "tenant served before group admission")
	}
	l, p := b.Local[h], w.s3[h]
	if l.TXID != p.MaxTXID || l.Ver != p.HeadVer || l.Files != p.Files {
		w.fail("I2", "box%d serves %s from txid %d (content %d, files %+v), but S3 holds txid %d (content %d, files %+v) (lock %s)",
			b.ID, h, l.TXID, l.Ver, l.Files, p.MaxTXID, p.HeadVer, p.Files, w.lockString(h))
	}
}

// checkLiveness is I5, after final() has cleared every fault.
func (w *world) checkLiveness() {
	for _, h := range w.hosts {
		awake := false
		for _, b := range w.boxes {
			awake = awake || b.Entries[h] != nil
		}
		if awake {
			continue
		}
		p := w.s3[h]
		if p.ETag == "" {
			if !p.empty() && !p.Planted {
				w.fail("I5", "%s is stranded: no lock.json over a prefix a lease wrote (txid %d, manifest gen %d)", h, p.MaxTXID, p.Gen)
			}
			continue
		}
		v := w.view(h)
		if o, dead := w.terminatedOwner(v); dead {
			// The lease's box is gone with its obligations; the takeover is
			// the release. Read from world truth, never the confirmer.
			if len(w.survivors()) > 0 {
				w.fail("I5", "%s is stranded behind the lease of %s, terminated at step %d, while a live box of its pool could take it (lock %s)",
					h, o.IID, w.terminated[o.IID], w.lockString(h))
			}
			continue
		}
		if v.Lock.Release == nil && w.owed[h][p.ETag] {
			w.fail("I5", "%s is stranded: the release marker owed for %s was never written (lock %s)", h, p.ETag, w.lockString(h))
		}
	}
}

func (w *world) requirePlaced(b *box, h string) {
	if b.Entries[h] == nil || b.Placement.Begins == 0 {
		w.fail("I5", "%s did not recover through an actual request on %s before the suspect deadline", h, b.Self.Ref)
	}
}
