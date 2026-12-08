package console

import (
	"slices"
	"strings"
	"time"

	"github.com/carlosframework/platform/internal/replicas"
	"github.com/carlosframework/platform/internal/status"
)

// The copy unhealthy rule's evidence and its one transition (app alerts
// addendum §3.3). copyReporters is the one builder of what the root
// heartbeats say about copies; copySignal is the one function that turns
// that, a copy's listing and its membership into a verdict. No other code
// decides a copy's verdict.

// copyUnhealthyKind is the copy unhealthy rule's kind, the part of its
// rule name before the "@".
const copyUnhealthyKind = "copy_unhealthy"

// copyReading is one copy as the only fresh root heartbeat listing it read
// it in a complete sample: the hub's label and its sample time.
type copyReading struct {
	Hub       string
	SampledAt time.Time
	Copy      replicas.Copy
}

// hubReport is what one label of the root listing said about copies this
// pass. Fresh is status.BoxStale false on its decoded heartbeat; a listed
// box whose object was unread, oversize or corrupt is not fresh. Complete
// is a fresh heartbeat's own complete flag with a sample time. Listed is
// every copy the heartbeat lists, complete or not.
type hubReport struct {
	Fresh, Complete bool
	SampledAt       time.Time
	Listed          map[copyID]bool
}

// copyListers is how many fresh root heartbeats list a copy, complete or
// not, and, when exactly one does, which hub and the incarnation it lists.
type copyListers struct {
	Count            int
	Hub, Incarnation string
}

// copyVerdict is copySignal's answer for one copy.
type copyVerdict int

const (
	// copyKeep changes nothing: the copy stays as it is.
	copyKeep copyVerdict = iota
	copyFiring
	copyNotFiring
	// copyGone removes the copy's listing and its member, "no further
	// reports".
	copyGone
)

func (v copyVerdict) String() string {
	switch v {
	case copyKeep:
		return "keep"
	case copyFiring:
		return "firing"
	case copyNotFiring:
		return "not firing"
	case copyGone:
		return "gone"
	}
	return "unknown"
}

// copyReporters builds the pass's copy evidence from every label of the
// root listing (listed, the heartbeat reader's listedBoxes) and every
// decoded root heartbeat (labelled from its object key), before any row
// filter: a fresh heartbeat that activeStatusRows would drop still counts
// as a lister. hubs has a report for every label listed or decoded;
// listers counts, per copy, the fresh heartbeats that list it; readings
// holds a copy only when one fresh heartbeat lists it and that heartbeat's
// sample is complete. A nil listed is no root listing read (a failed
// LIST): it gives no evidence at all, nil hubs included, so copySignal
// never reads every hub as gone; an empty listed is a listing of nothing.
func copyReporters(listed map[string]bool, decoded []status.Box, now time.Time) (hubs map[string]hubReport, listers map[copyID]copyListers, readings map[copyID]copyReading) {
	if listed == nil {
		return nil, nil, nil
	}
	hubs = make(map[string]hubReport, len(listed))
	for label := range listed {
		hubs[label] = hubReport{}
	}
	listers = map[copyID]copyListers{}
	candidates := map[copyID]copyReading{}
	for _, b := range decoded {
		rep := hubReport{Listed: map[copyID]bool{}}
		fresh := !status.BoxStale(b, now, status.SnapshotPeriod)
		rep.Fresh = fresh
		m := b.Metrics
		if m != nil {
			if m.ReplicaCopiesSampledAt != nil {
				rep.SampledAt = *m.ReplicaCopiesSampledAt
			}
			rep.Complete = fresh && m.ReplicaCopiesComplete && m.ReplicaCopiesSampledAt != nil
			// Hosts in order, so that a heartbeat listing one copy twice
			// gives the same lister every pass: the first.
			hosts := make([]string, 0, len(m.ReplicaCopies))
			for h := range m.ReplicaCopies {
				hosts = append(hosts, h)
			}
			slices.Sort(hosts)
			for _, h := range hosts {
				for _, c := range m.ReplicaCopies[h] {
					id := copyID{Account: c.Account, App: c.App, Host: c.Host, Fleet: c.Fleet, Box: c.Box}
					if id.Account == "" || id.App == "" || id.Host == "" || id.Box == "" || rep.Listed[id] {
						continue
					}
					rep.Listed[id] = true
					if !fresh {
						continue
					}
					l := listers[id]
					l.Count++
					l.Hub, l.Incarnation = b.Label, c.Incarnation
					listers[id] = l
					if rep.Complete {
						candidates[id] = copyReading{Hub: b.Label, SampledAt: rep.SampledAt, Copy: c}
					}
				}
			}
		}
		hubs[b.Label] = rep
	}
	readings = map[copyID]copyReading{}
	for id, l := range listers {
		if l.Count != 1 {
			listers[id] = copyListers{Count: l.Count}
			continue
		}
		if r, ok := candidates[id]; ok && r.Hub == l.Hub {
			readings[id] = r
		}
	}
	return hubs, listers, readings
}

// copySignal is the copy unhealthy rule's one transition (spec §3.3), for
// one copy: its listing (nil: none), whether it is a firing member now,
// how many fresh root heartbeats list it and its reading (both from
// copyReporters), the pass's hub reports, and the threshold n. The rules
// apply in order; the first that matches answers.
func copySignal(listing *copyListing, firingMember bool, listers int, reading *copyReading, hubs map[string]hubReport, n time.Duration) copyVerdict {
	// 0. More than one hub lists it: a second reading is not evidence.
	if listers > 1 {
		return copyKeep
	}
	if reading != nil {
		switch reading.Copy.State {
		// 1. Running and healthy.
		case "running":
			if reading.Copy.Healthy {
				return copyNotFiring
			}
		// 2. Not running for at least n, on the hub's monotonic clock.
		case "down", "failed", "unknown":
			if copyNotRunningPast(reading.Copy.NotRunningFor, n) {
				return copyFiring
			}
		}
	}
	// 3. No hub lists it, and the hub that last listed it omitted it from a
	// fresh complete sample taken after the listing, or has left the
	// listing. An unknown listing time orders against no sample. A nil
	// hubs is no listing read at all, never every hub gone.
	if listers == 0 && listing != nil && hubs != nil {
		h, ok := hubs[listing.Hub]
		if !ok {
			return copyGone
		}
		if h.Fresh && h.Complete && !listing.SampledAt.IsZero() && h.SampledAt.After(listing.SampledAt) && !h.Listed[listing.ID] {
			return copyGone
		}
	}
	// 4. One hub lists it, and it is a firing member or that hub's sample
	// is incomplete.
	if listers == 1 && (firingMember || reading == nil) {
		return copyKeep
	}
	// 5. A reading that fired nothing above.
	if reading != nil {
		return copyNotFiring
	}
	// 6. Otherwise.
	return copyKeep
}

// copyNotRunningPast says a copy not running for secs whole seconds has
// been so for at least n. A missing duration (zero) or a negative one
// never is; a duration too large for time.Duration is compared in seconds.
func copyNotRunningPast(secs int64, n time.Duration) bool {
	need := int64(n / time.Second)
	if n%time.Second != 0 {
		need++
	}
	return secs > 0 && secs >= need
}

// copyListingUpdate is the listing a copy should have after this pass's
// sightings, and whether it differs from prev (nil: none). Only a copy
// that exactly one fresh root heartbeat lists moves its listing: to that
// hub and incarnation, with the hub's sample time when it wrote one,
// complete or not, and an unknown time (zero) for an undated legacy
// sighting.
func copyListingUpdate(prev *copyListing, id copyID, l copyListers, hubs map[string]hubReport) (copyListing, bool) {
	if l.Count != 1 {
		if prev != nil {
			return *prev, false
		}
		return copyListing{}, false
	}
	next := copyListing{ID: id, Hub: l.Hub, Incarnation: l.Incarnation, SampledAt: hubs[l.Hub].SampledAt}
	if prev != nil && prev.ID == next.ID && prev.Hub == next.Hub && prev.Incarnation == next.Incarnation && prev.SampledAt.Equal(next.SampledAt) {
		return *prev, false
	}
	return next, true
}

// copyRule is the incident rule for the box a copy runs on:
// copy_unhealthy@<fleet>/<box>, or copy_unhealthy@<box> without a fleet.
func copyRule(id copyID) string {
	if id.Fleet == "" {
		return copyUnhealthyKind + "@" + id.Box
	}
	return copyUnhealthyKind + "@" + id.Fleet + "/" + id.Box
}

// copyMember is a copy's member key, <account>/<app>/<host>, also the
// snooze subject.
func copyMember(id copyID) string {
	return id.Account + "/" + id.App + "/" + id.Host
}

// copyMemberLabel is a member key as people read it, <account>/<app>
// (<host>), for messages, History and pages. A string that is not a key is
// returned as it is.
func copyMemberLabel(key string) string {
	parts := strings.Split(key, "/")
	if len(parts) != 3 || slices.Contains(parts, "") {
		return key
	}
	return parts[0] + "/" + parts[1] + " (" + parts[2] + ")"
}
