package activator

import (
	"context"
	"errors"
	"log"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

// What a customer-fleet box tells the console about saved copies (#1969):
// the starts it is refusing for want of one, so an owner sees why, and the
// instances it has seen one for, so the doors that tie, move or uncover
// instances can name the others first. Both are reports. Nothing here lets
// anything start.

// The reasons of StartRefusal, a closed set.
const (
	// RefusedNoSavedCopy: no replica of the host, and nothing set aside.
	RefusedNoSavedCopy = "no_saved_copy"
	// RefusedSetAside: something of the host is set aside on this box.
	RefusedSetAside = "set_aside"
	// RefusedUnusableCopy: the host has a replica, and it could not be
	// restored, or what was restored failed its check.
	RefusedUnusableCopy = "unusable_copy"
)

// StartRefusal is one tied instance this box refuses to start. CreatedAt
// and Assigned are its record's, as read under the lease of the refused
// wake; a reader that finds either changed drops the report.
type StartRefusal struct {
	Host, Account, App, Assigned, Reason string
	CreatedAt, Since, Last               time.Time
}

const (
	// startRefusalMaxAge is how long a refusal is reported after the last
	// refused wake, the config guard's rule for the same reason: the list
	// means "refused now".
	startRefusalMaxAge = 24 * time.Hour
	// startRefusalCap bounds the reported list; the total goes beside it.
	startRefusalCap = 100
	// startRefusalRecheck is how long a "no replica" answer stands for
	// further refused wakes of the same assignment: a wake can be a
	// crawler's, and the answer costs a listing per level.
	startRefusalRecheck = time.Hour
	// startRefusalCheckTimeout bounds that check; the wake has failed
	// already and waits for it.
	startRefusalCheckTimeout = 3 * time.Second
)

// startRefusals is the box's book of them, in memory.
type startRefusals struct {
	mu    sync.Mutex
	hosts map[string]*startRefusalEntry
}

type startRefusalEntry struct {
	StartRefusal
	checked time.Time // when "no replica" was last asked of the bucket
}

// errReplicaCorrupt marks a restore whose result failed its check. Its word
// is the one the restore's error has always used.
var errReplicaCorrupt = errors.New("corrupt")

// noteStartRefusal records err, what the restore of rt answered, when it is
// one the owner of a tied instance can act on. rec is the record the wake
// read under its lease; with none (a box that is not on a fleet) nothing is
// recorded. An answer that cannot be classified is not reported as one.
func (a *Service) noteStartRefusal(ctx context.Context, rt registry.Route, rec *provision.Record, err error) {
	if rec == nil || rt.Assigned == "" {
		return
	}
	now := a.now()
	book := &a.refusals
	book.mu.Lock()
	var checked time.Time // when this same refusal was last checked
	if had := book.hosts[rt.Host]; had != nil && had.Assigned == rt.Assigned && had.CreatedAt.Equal(rec.CreatedAt) && had.Reason == RefusedNoSavedCopy {
		checked = had.checked
	}
	book.mu.Unlock()

	var empty emptyStartRefusal
	reason := ""
	switch {
	case errors.Is(err, errReplicaCorrupt), errors.Is(err, lease.ErrNoRestorableBackup):
		reason = RefusedUnusableCopy
	case !errors.As(err, &empty):
		return
	case empty.setAside != nothingSetAside:
		reason = RefusedSetAside
	case !checked.IsZero() && now.Sub(checked) < startRefusalRecheck:
		reason = RefusedNoSavedCopy
	default:
		cctx, cancel := context.WithTimeout(ctx, startRefusalCheckTimeout)
		has, herr := a.hasSavedCopy(cctx, rt.Host)
		cancel()
		if herr != nil {
			log.Printf("activator: %s: start refused, and its bucket prefix cannot be read to say why: %v", rt.Host, herr)
			return
		}
		if reason = RefusedNoSavedCopy; has {
			reason = RefusedUnusableCopy
		}
		checked = now
	}

	book.mu.Lock()
	defer book.mu.Unlock()
	e := book.hosts[rt.Host]
	if e == nil || e.Assigned != rt.Assigned || !e.CreatedAt.Equal(rec.CreatedAt) || e.Reason != reason {
		e = &startRefusalEntry{StartRefusal: StartRefusal{Host: rt.Host, Account: rec.Account, App: rec.App,
			Assigned: rt.Assigned, Reason: reason, CreatedAt: rec.CreatedAt, Since: now}}
		if book.hosts == nil {
			book.hosts = map[string]*startRefusalEntry{}
		}
		book.hosts[rt.Host] = e
	}
	e.Last, e.checked = now, checked
}

// clearStartRefusal forgets host's refusal: it started.
func (a *Service) clearStartRefusal(host string) {
	a.refusals.mu.Lock()
	delete(a.refusals.hosts, host)
	a.refusals.mu.Unlock()
}

// StartRefusals is the refusals to report, newest first and capped, and how
// many there are in all.
func (a *Service) StartRefusals() ([]StartRefusal, int) {
	now := a.now()
	a.refusals.mu.Lock()
	defer a.refusals.mu.Unlock()
	var out []StartRefusal
	for host, e := range a.refusals.hosts {
		if now.Sub(e.Last) > startRefusalMaxAge {
			delete(a.refusals.hosts, host)
			continue
		}
		out = append(out, e.StartRefusal)
	}
	total := len(out)
	sort.Slice(out, func(i, j int) bool {
		if !out[i].Last.Equal(out[j].Last) {
			return out[i].Last.After(out[j].Last)
		}
		return out[i].Host < out[j].Host
	})
	if len(out) > startRefusalCap {
		out = out[:startRefusalCap]
	}
	return out, total
}

// hasSavedCopy asks the bucket whether host has any replica of its own
// (lease.HasReplica): false only for listings that all answered.
func (a *Service) hasSavedCopy(ctx context.Context, host string) (bool, error) {
	if a.cfg.Bucket == "" {
		return false, errors.New("this box has no hibernate bucket")
	}
	return hasOwnReplica(ctx, a.cfg.Bucket, a.cfg.hibernatePrefix(host), a.cfg.Region)
}

// SavedCopy is one instance this box has seen a replica of: the record's
// CreatedAt, and when the bucket last said so.
type SavedCopy struct{ CreatedAt, CheckedAt time.Time }

const (
	// SavedCopyEvery is the sweep's pace, and savedCopyBatch how many hosts
	// one sweep asks about, so a box that starts with many is spread out and
	// still knows a thousand of them within ten minutes.
	SavedCopyEvery = time.Minute
	savedCopyBatch = 100
	// savedCopyYes is when a "yes" is asked again. A copy is not deleted
	// while its instance lives, so once a day is enough; the console stops
	// trusting one after 26 hours.
	savedCopyYes = 24 * time.Hour
	// A "no" is asked again soon after it was first given (a new instance's
	// first upload) and then less and less often, to once an hour: an app
	// with no database answers it for ever, at a listing per level.
	savedCopyNoFirst = 5 * time.Minute
	savedCopyNoMax   = time.Hour
)

// savedCopies is the sweep's memory: what was answered per host, and when
// to ask again.
type savedCopies struct {
	mu    sync.Mutex
	hosts map[string]*savedCopyEntry
	store string // lease.StoreID of this box's storage, "" until resolved
}

type savedCopyEntry struct {
	minted int64 // the row's CreatedAt: another row at the host starts over
	copy   SavedCopy
	found  bool
	due    time.Time
	wait   time.Duration
}

// savedCopyRow reports whether rt is an instance whose database this box
// replicates and the console could move: a tied or untied instance of a
// customer fleet that runs as one copy.
func savedCopyRow(rt registry.Route) bool {
	_, onFleet := registry.FleetPlacement(rt.Region)
	return onFleet && rt.Kind == "instance" && rt.FleetBoxes == "" && !rt.Stateless && !rt.IsSidecar() && !rt.IsForward() && !rt.IsDemo() && rt.DBPath != ""
}

// SavedCopySweep asks the bucket about the rows of rows that are due, at
// most savedCopyBatch of them, and forgets hosts that are no longer here.
// It does nothing on a box that is not on a fleet. The record is read
// before the bucket, so a copy is never credited to a record created after
// it was seen. A read that fails keeps the last answer, which ages out.
// more says it left due rows for the next sweep.
func (a *Service) SavedCopySweep(ctx context.Context, rows []registry.Route) (more bool) {
	if a.Fleet.Mode != FleetWakeCheck || a.Fleet.Record == nil || a.cfg.Bucket == "" {
		return false
	}
	a.saved.mu.Lock()
	store := a.saved.store
	a.saved.mu.Unlock()
	if store == "" {
		id, err := lease.StoreID(ctx, a.cfg.Bucket, a.cfg.Prefix, a.cfg.Region)
		if err != nil {
			log.Printf("activator: saved copies: cannot name this box's storage: %v", err)
			return false
		}
		a.saved.mu.Lock()
		a.saved.store = id
		a.saved.mu.Unlock()
	}
	now := a.now()
	here := map[string]bool{}
	var due []registry.Route
	a.saved.mu.Lock()
	for _, rt := range rows {
		if !savedCopyRow(rt) {
			continue
		}
		here[rt.Host] = true
		e := a.saved.hosts[rt.Host]
		if e != nil && e.minted != rt.CreatedAt {
			delete(a.saved.hosts, rt.Host)
			e = nil
		}
		if e == nil || !now.Before(e.due) {
			due = append(due, rt)
		}
	}
	for host := range a.saved.hosts {
		if !here[host] {
			delete(a.saved.hosts, host)
		}
	}
	// Never asked first, then the longest due.
	sort.SliceStable(due, func(i, j int) bool {
		return a.saved.dueAt(due[i].Host).Before(a.saved.dueAt(due[j].Host))
	})
	a.saved.mu.Unlock()
	if more = len(due) > savedCopyBatch; more {
		due = due[:savedCopyBatch]
	}
	for _, rt := range due {
		if ctx.Err() != nil {
			return false
		}
		rec, err := a.Fleet.Record(ctx, rt)
		var has bool
		if err == nil && rec == nil {
			err = errNoRecordStore
		}
		if err == nil {
			has, err = a.hasSavedCopy(ctx, rt.Host)
		}
		if err != nil {
			log.Printf("activator: %s: cannot tell whether it has a saved copy: %v", rt.Host, err)
		}
		a.saved.answer(rt, rec, has, err, a.now())
	}
	return more
}

// SavedCopyFirstPass asks about every row of rows that has an answer, in
// sweeps with no pause between them. A sweep takes the rows never asked
// about first, so their number bounds it, however many are due again before
// the end.
func (a *Service) SavedCopyFirstPass(ctx context.Context, rows []registry.Route) {
	rows = slices.DeleteFunc(slices.Clone(rows), func(rt registry.Route) bool { return !savedCopyRow(rt) })
	for left := len(rows); a.SavedCopySweep(ctx, rows) && left > savedCopyBatch; {
		left -= savedCopyBatch
	}
}

func (s *savedCopies) dueAt(host string) time.Time {
	if e := s.hosts[host]; e != nil {
		return e.due
	}
	return time.Time{}
}

func (s *savedCopies) answer(rt registry.Route, rec *provision.Record, has bool, err error, now time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hosts == nil {
		s.hosts = map[string]*savedCopyEntry{}
	}
	e := s.hosts[rt.Host]
	if e == nil {
		e = &savedCopyEntry{minted: rt.CreatedAt}
		s.hosts[rt.Host] = e
	}
	if err == nil && has {
		e.found, e.copy = true, SavedCopy{CreatedAt: rec.CreatedAt, CheckedAt: now}
		e.wait, e.due = 0, now.Add(savedCopyYes)
		return
	}
	if err == nil {
		e.found = false
	}
	e.wait = min(max(2*e.wait, savedCopyNoFirst), savedCopyNoMax)
	e.due = now.Add(e.wait)
}

// SavedCopies is every instance this box last saw a replica of, and the id
// of the storage it saw them in (lease.StoreID). A host it has not asked
// about, or was told "no" or nothing about, is absent. The id is given once
// it is known, whether or not a copy was seen: the console compares it.
func (a *Service) SavedCopies() (copies map[string]SavedCopy, store string) {
	a.saved.mu.Lock()
	defer a.saved.mu.Unlock()
	for host, e := range a.saved.hosts {
		if e.found {
			if copies == nil {
				copies = map[string]SavedCopy{}
			}
			copies[host] = e.copy
		}
	}
	return copies, a.saved.store
}
