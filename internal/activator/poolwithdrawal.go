package activator

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"maps"

	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
)

type poolWithdrawal struct {
	route    registry.Route
	owner    string
	done     bool
	err      error
	reported bool
}

func (a *Service) PreparePoolWithdrawal(ctx context.Context, rt registry.Route) error {
	a.ReapPoolWithdrawals()
	pending := provision.PoolWithdrawalPending
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b := adoptionBackend(a.backend, rt)
	if b == nil || b.Registry == nil || a.Routes == nil || !rt.PoolWithdrawalSupported() {
		return pending("ownership")
	}
	current, err := a.Routes.Get(rt.Host)
	eligible := a.LocalEligible(rt)
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil || current == nil || !samePoolWithdrawalRoute(*current, withdrawalRow(rt)) || eligible {
		return pending("changed", err)
	}
	if a.shuttingDown {
		return pending("shutdown")
	}
	if e := a.entries[rt.Host]; e != nil && (!samePoolRoute(e, rt) || e.route.Kind != rt.Kind || e.route.DBPath != rt.DBPath || e.route.ClaimOwnership != rt.ClaimOwnership) {
		return pending("changed")
	}
	owner := "pool-withdrawal/" + rt.Host
	if a.seedExclusions[rt.Host] != nil || a.tokenPreparations[rt.Host] != nil || (a.fences[rt.Host] != 0 && (a.fences[rt.Host] != 1 || a.fenceOwners[rt.Host] != owner)) {
		return pending("fence")
	}
	if a.fences == nil {
		a.fences = map[string]uint64{}
	}
	if a.fenceOwners == nil {
		a.fenceOwners = map[string]string{}
	}
	a.fences[rt.Host], a.fenceOwners[rt.Host] = 1, owner
	if a.poolWithdrawals == nil {
		a.poolWithdrawals = map[string]*poolWithdrawal{}
	}
	if old := a.poolWithdrawals[rt.Host]; old != nil {
		if !old.done {
			return pending("stopping")
		}
		if samePoolWithdrawalRoute(old.route, rt) {
			if old.err == nil {
				return nil
			}
			if !old.reported {
				old.reported = true
				return old.err
			}
		}
	}
	job := &poolWithdrawal{route: rt, owner: owner}
	a.poolWithdrawals[rt.Host] = job
	go a.provePoolWithdrawal(b, job)
	return pending("stopping")
}

func (a *Service) provePoolWithdrawal(b *ExecBackend, job *poolWithdrawal) {
	log.Printf("ha_pool_withdrawal_proof_start host=%s", job.route.Host)
	ctx, cancel := context.WithTimeout(a.life(), 5*time.Minute)
	defer cancel()
	err := a.poolWithdrawalProof(ctx, b, job)
	a.mu.Lock()
	job.err, job.done = err, true
	a.mu.Unlock()
	if err != nil {
		log.Printf("ha_pool_withdrawal_proof_finish host=%s result=error error=%v cause=%v", job.route.Host, err, errors.Unwrap(err))
	} else {
		log.Printf("ha_pool_withdrawal_proof_finish host=%s result=success", job.route.Host)
	}
}

func (a *Service) poolWithdrawalProof(ctx context.Context, b *ExecBackend, job *poolWithdrawal) error {
	rt := job.route
	pending := provision.PoolWithdrawalPending
	stopCtx, stopCancel := context.WithTimeout(ctx, 10*time.Millisecond)
	evidence, err := a.FenceAndStopAs(stopCtx, rt.Host, 1, job.owner)
	stopCancel()
	if err != nil && !errors.Is(err, ErrStopUnproven) {
		return pending("stop", err)
	}
	a.mu.Lock()
	busy := a.entries[rt.Host] != nil || a.unprovenWakes[rt.Host] != nil || len(a.straySidecars[rt.Host]) != 0 || a.releaseOps[rt.Host] != nil
	for owed := range a.owedReleases {
		busy = busy || owed.host == rt.Host
	}
	history := a.stopHistory[rt.Host]
	a.mu.Unlock()
	if busy || (history != nil && !history.complete()) {
		return pending("stop")
	}
	if evidence == nil || history == nil || history.noStart {
		if b.StartupSwept == nil || !b.StartupSwept() || b.sameBox.acquiredHere(rt.Host) {
			return pending("startup")
		}
	}
	if err := b.poolWithdrawalEmpty(rt); err != nil {
		return pending("cgroup", err)
	}
	if rt.Kind == "static" && (history != nil || rt.Hibernate || rt.Socket != "" || rt.Addr != "" || rt.Addrs != "" || rt.DBPath != "" || rt.Runtime != "" || rt.Args != "") {
		return pending("ownership")
	}
	if (b.Cfg.Record == nil || rt.WakeIncarnation == "") && rt.Kind != "static" {
		return pending("record")
	}
	ha := rt.HA
	life := ""
	var view hafresh.View
	if rt.Kind != "static" {
		facts, err := b.Cfg.Record(ctx, rt)
		if err != nil {
			return pending("record", err)
		}
		ha = ha || facts.HA
		if b.Lifetimes != nil {
			if known, ok := b.Lifetimes.Lookup(rt.Host); ok {
				ha = ha || known.HA
			}
		}
		view, err = b.readHolderView(ctx, rt)
		if err != nil {
			return pending("release", err)
		}
		ha = ha || view.HAOn()
		if !ha && evidence == nil && !view.Absent {
			return pending("release")
		}
		life = facts.ID
		if life != rt.WakeIncarnation {
			return pending("lifetime")
		}
	}
	if !lease.ObligationStoreReady() {
		return pending("release")
	}
	for _, o := range lease.PendingObligations() {
		if o.Bucket == b.Cfg.Bucket && o.Key == b.Cfg.hibernatePrefix(rt.Host)+"/lock.json" {
			return pending("release")
		}
	}
	if ha {
		if err := b.haContained(rt); err != nil {
			return pending("cgroup", err)
		}
		if life == "" {
			return pending("lifetime")
		}
		body, rerr := readRecordFile(recordPath(b.pathsFor(rt), rt.Host))
		var rec hafresh.LocalRecord
		if rerr == nil {
			rerr = json.Unmarshal(body, &rec)
		}
		if errors.Is(rerr, fs.ErrNotExist) && b.StartupSwept != nil && b.StartupSwept() && !b.sameBox.acquiredHere(rt.Host) {
			if _, err := statFileID(b.pathsFor(rt).dbPath); !errors.Is(err, fs.ErrNotExist) {
				return pending("release", err)
			}
		} else {
			m, self := rec.Marker, b.self()
			if rerr != nil || view.Absent || m.FilesGen == "" || !m.Clean || m.V != 1 || m.Box != self.Ref || m.IID != self.IID || m.Lifetime != life {
				return pending("release", rerr)
			}
			// The local record never carries the marker's format (Gen): a
			// generations host's marker is the same release (SameRecord),
			// owned by its own format's owner.
			if released := view.Lock.Release; released != nil && released.SameRecord(m) {
				if view.Lock.Owner != hafresh.MarkerOwner(*released) {
					return pending("release")
				}
			} else {
				owner, known := hafresh.ParseOwner(view.Lock.Owner)
				if released := view.Lock.Release; released != nil && released.V == 1 && view.Lock.Owner == hafresh.MarkerOwner(*released) {
					owner, known = hafresh.Owner{Ref: released.Box, IID: released.IID}, true
				}
				if !known || owner.Ref == "" || owner.IID == "" || (owner.Ref == self.Ref && owner.IID == self.IID) || b.StartupSwept == nil || !b.StartupSwept() {
					return pending("release")
				}
				// The local record precedes the remote marker; a failed publish
				// leaves an owed obligation, checked above. The clean marker
				// therefore reached S3. A live box's lock cannot pass to another
				// owner without a marker, so it describes our latest release.
			}
		}
	}
	timers, err := b.Registry.TimersFor(rt.Host)
	if err != nil {
		return pending("duties", err)
	}
	current, err := b.Registry.Get(rt.Host)
	if err != nil || current == nil || !samePoolWithdrawalRoute(*current, withdrawalRow(rt)) || b.poolEligible(rt) {
		return pending("changed", err)
	}
	if current.NextDue != 0 || len(timers) != 0 {
		return pending("duties")
	}
	return nil
}

func withdrawalRow(rt registry.Route) registry.Route { rt.WakeIncarnation = ""; return rt }

func samePoolWithdrawalRoute(a, b registry.Route) bool {
	ac, bc := a.BuildState, b.BuildState
	a.BuildState, b.BuildState = "", ""
	if a != b {
		return false
	}
	if ac == bc {
		return true
	}
	var av, bv map[string]json.RawMessage
	if json.Unmarshal([]byte(ac), &av) != nil || av == nil || json.Unmarshal([]byte(bc), &bv) != nil || bv == nil {
		return false
	}
	delete(av, "read_at")
	delete(bv, "read_at")
	return maps.EqualFunc(av, bv, func(a, b json.RawMessage) bool { return bytes.Equal(a, b) })
}

// poolWithdrawalEmpty proves both layouts empty: every slice of the copy,
// a capped worker's own included (hostSlicesEvents, spec §6.5), and the
// flat cgroup. A listing or read error is unproven.
func (b *ExecBackend) poolWithdrawalEmpty(rt registry.Route) error {
	exists, populated, err := b.hostSlicesEvents(rt)
	if err != nil || (exists && populated) {
		return ErrStopUnproven
	}
	exists, populated, err = b.flatHostEvents(rt.Host)
	if err != nil || (exists && populated) {
		return ErrStopUnproven
	}
	return nil
}

func (a *Service) ReapPoolWithdrawals() {
	if a.Routes == nil {
		return
	}
	a.mu.Lock()
	jobs := make(map[string]*poolWithdrawal)
	for host, job := range a.poolWithdrawals {
		if job.done {
			jobs[host] = job
		}
	}
	a.mu.Unlock()
	for host, job := range jobs {
		current, err := a.Routes.Get(host)
		if err != nil || (current != nil && samePoolWithdrawalRoute(*current, withdrawalRow(job.route)) && !a.LocalEligible(*current)) {
			continue
		}
		a.mu.Lock()
		lifted := false
		if a.poolWithdrawals[host] == job && job.done {
			delete(a.poolWithdrawals, host)
			if a.fences[host] == 1 && a.fenceOwners[host] == job.owner && a.seedExclusions[host] == nil {
				delete(a.fences, host)
				delete(a.fenceOwners, host)
				lifted = true
			}
		}
		a.mu.Unlock()
		if lifted {
			a.noteHeldAdmissible(host)
		}
	}
}
