package provision

import (
	"fmt"
	"slices"
	"sync"
	"time"
)

// LifetimeEntry is what a box knows of a host's current record for region
// HA (P1a): the record's lifetime, its creation time, and whether the host
// is HA. ID is Incarnation(account, app, host, CreatedAt), the lifetime a
// release marker names and the keep decision compares.
type LifetimeEntry struct {
	ID               string
	Created          time.Time
	HA               bool
	SidecarPlacement string
}

// LifetimeEntryOf is rec's entry: the one place a record becomes one, for
// the reconcile pass's index and for a box's record read on an index miss.
func LifetimeEntryOf(rec Record) (LifetimeEntry, error) {
	id, err := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		return LifetimeEntry{}, err
	}
	return LifetimeEntry{ID: id, Created: rec.CreatedAt, HA: rec.HA}, nil
}

// LifetimeIndex is the box's in-memory index of its in-scope records'
// lifetime entries, filled by the reconcile pass (ReconcileConfig.
// Lifetimes) and read by the activator before every wake of a provisioned
// instance. The zero value is ready to use; its methods are safe from any
// goroutine.
//
// HA is sticky per host: once a record said HA, or MarkHA was called (the
// lock was HA-format), Lookup answers HA for that host from then on,
// whatever a later Replace or Merge carries. A record that cannot become
// an entry (its identity is malformed) is left out: a miss, which the
// activator answers with a record read of its own.
type LifetimeIndex struct {
	mu             sync.Mutex
	sidecars       map[string]LifetimeEntry
	m              map[string]LifetimeEntry
	ha             map[string]bool
	replicaRecords map[string]Record
}

// Replace makes recs, by host, the whole index: called after a complete
// scan, so a host the scan no longer holds is forgotten. Sticky HA marks
// survive it.
func (x *LifetimeIndex) Replace(recs map[string]Record) {
	m := entriesOf(recs)
	x.mu.Lock()
	defer x.mu.Unlock()
	x.m = m
	x.replicaRecords = make(map[string]Record, len(m))
	for h := range m {
		x.replicaRecords[h] = replicaRecordSnapshot(recs[h])
	}
	x.stickLocked(m)
}

// Merge adds or updates recs, by host, keeping every other entry: called
// after a partial scan, which proves nothing about a host it did not see.
func (x *LifetimeIndex) Merge(recs map[string]Record) {
	m := entriesOf(recs)
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.m == nil {
		x.m = map[string]LifetimeEntry{}
	}
	if x.replicaRecords == nil {
		x.replicaRecords = map[string]Record{}
	}
	for h, e := range m {
		x.m[h] = e
		x.replicaRecords[h] = replicaRecordSnapshot(recs[h])
	}
	x.stickLocked(m)
}

// Lookup is host's entry. ok is false when the index holds no entry for
// the host; a host only marked HA answers ok with an empty ID, so the
// caller still reads the record for its lifetime.
func (x *LifetimeIndex) Lookup(host string) (LifetimeEntry, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	e, ok := x.m[host]
	if !ok {
		e, ok = x.sidecars[host]
	}
	if x.ha[host] {
		e.HA = true
		ok = true
	}
	return e, ok
}

// MarkHA marks host HA for good: a later Replace or Merge never clears it.
func (x *LifetimeIndex) MarkHA(host string) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.ha == nil {
		x.ha = map[string]bool{}
	}
	x.ha[host] = true
}

func (x *LifetimeIndex) stickLocked(m map[string]LifetimeEntry) {
	for h, e := range m {
		if e.HA {
			if x.ha == nil {
				x.ha = map[string]bool{}
			}
			x.ha[h] = true
		}
	}
}

func entriesOf(recs map[string]Record) map[string]LifetimeEntry {
	m := make(map[string]LifetimeEntry, len(recs))
	for h, rec := range recs {
		if e, err := LifetimeEntryOf(rec); err == nil {
			m[h] = e
		}
	}
	return m
}

// ReplicaRecord returns release-preparation facts from the existing reconcile
// read. A launch must still check the record freshly at its final exec gate.
func (x *LifetimeIndex) ReplicaRecord(host string) (Record, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	rec, ok := x.replicaRecords[host]
	return replicaRecordSnapshot(rec), ok
}

func replicaRecordSnapshot(rec Record) Record {
	snapshot := Record{Account: rec.Account, App: rec.App, Host: rec.Host, CreatedAt: rec.CreatedAt, HA: rec.HA}
	if rec.ReplicaAssignment != nil {
		a := *rec.ReplicaAssignment
		a.Boxes = append([]string(nil), a.Boxes...)
		a.Retiring = append([]string(nil), a.Retiring...)
		snapshot.ReplicaAssignment = &a
	}
	if rec.Coordinator != nil {
		c := *rec.Coordinator
		snapshot.Coordinator = &c
	}
	if rec.ReplicaDeploy != nil {
		d := *rec.ReplicaDeploy
		d.Order = slices.Clone(d.Order)
		d.Completed = slices.Clone(d.Completed)
		snapshot.ReplicaDeploy = &d
	}
	return snapshot
}

func SidecarLifetimeEntryOf(rec SidecarRecord) (LifetimeEntry, error) {
	if err := ValidateSidecarShape(rec); err != nil {
		return LifetimeEntry{}, err
	}
	if rec.Host != SidecarHost(rec.Name, rec.App, rec.Account) {
		return LifetimeEntry{}, fmt.Errorf("sidecar record disagrees with its own path")
	}
	id, err := Incarnation(rec.Account, rec.App, rec.Host, rec.CreatedAt)
	if err != nil {
		return LifetimeEntry{}, err
	}
	return LifetimeEntry{ID: id, Created: rec.CreatedAt, HA: rec.HA}, nil
}

func (x *LifetimeIndex) Sidecars(entries map[string]LifetimeEntry, complete bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	if complete || x.sidecars == nil {
		x.sidecars = map[string]LifetimeEntry{}
	}
	for host, e := range entries {
		x.sidecars[host] = e
	}
	x.stickLocked(entries)
}
