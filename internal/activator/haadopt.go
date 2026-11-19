package activator

import (
	"context"
	"log"
	"time"

	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/hostfiles"
	"github.com/carlosframework/platform/internal/lease"
	"github.com/carlosframework/platform/internal/registry"
)

type AdoptResult uint8

const (
	Deferred AdoptResult = iota
	Adopted
	AlreadyAdopted
	Superseded
)

type Adoption struct {
	Departure, Ref, IID, Lifetime string
	Pair                          registry.Pair
	Observed                      hafresh.View
	Revision                      uint64
	ScanObservation               bool
}

func adoptionBackend(b Backend, rt registry.Route) *ExecBackend {
	if split, ok := b.(*SplitBackend); ok {
		return adoptionBackend(split.pick(rt), rt)
	}
	eb, _ := b.(*ExecBackend)
	return eb
}
func adoptionPair(rt registry.Route) registry.Pair {
	return registry.Pair{Incarnation: rt.Incarnation, ServingSeq: rt.ServingSeq}
}

func (b *ExecBackend) adoptionCurrent(ctx context.Context, rt registry.Route, req Adoption) error {
	if !b.poolEligible(rt) {
		return &errLeaseRefused{reason: hafresh.ReasonPoolIneligible}
	}
	cur, err := b.Registry.Get(rt.Host)
	if err != nil {
		return err
	}
	if cur == nil || adoptionPair(*cur) != req.Pair || cur.Account != rt.Account || cur.Pool != rt.Pool || cur.App != rt.App || cur.DBPath != rt.DBPath || cur.Kind != rt.Kind || cur.HoldOp != "" || cur.ImportGate != "" || cur.Replica || cur.Tunnel != "" || cur.Status != "ready" {
		return registry.ErrHAChanged
	}
	e, ha, err := b.isHA(ctx, *cur)
	if err != nil {
		return err
	}
	if !ha || e.ID == "" || e.ID != req.Lifetime {
		return registry.ErrHAChanged
	}
	return nil
}
func adoptionNames(v hafresh.View, ref, iid, life string) bool {
	if v.Absent || v.ETag == "" || v.Lock.Generation < 0 || ref == "" || iid == "" {
		return false
	}
	if m := v.Lock.Release; m != nil {
		return m.V == 1 && m.Box == ref && m.IID == iid && m.Lifetime == life && v.Lock.Owner == hafresh.MarkerOwner(*m)
	}
	o, ok := hafresh.ParseOwner(v.Lock.Owner)
	return ok && o.HA && o.Ref == ref && o.IID == iid
}

func (b *ExecBackend) adoptionWake(ctx context.Context, host string, cached ...registry.HAWakeImport) (registry.HAWakeImport, error) {
	if b.FilesStore == nil {
		return registry.HAWakeImport{}, registry.ErrHAWake
	}
	prefix := b.filesPrefix(host)
	m, found, err := hostfiles.Load(ctx, b.FilesStore, prefix)
	if err != nil {
		return registry.HAWakeImport{}, err
	}
	if !found {
		return registry.HAWakeImport{}, registry.ErrHAWake
	}
	if err := hostfiles.ValidateWakeEntry(prefix, m); err != nil {
		return registry.HAWakeImport{}, err
	}
	if len(cached) > 0 {
		entry, present := m.Platform[hostfiles.WakeItem]
		if (present && entry.SHA256 == cached[0].WakeDigest) || (!present && cached[0].WakeDigest == "absent") {
			state := cached[0]
			state.Sequence = m.Seq
			return state, nil
		}
	}
	ws, found, err := hostfiles.LoadWake(ctx, b.FilesStore, prefix, m, nil)
	if err != nil {
		return registry.HAWakeImport{}, err
	}
	digest := "absent"
	if !found {
		ws = hostfiles.WakeState{V: 1, Host: host}
	} else {
		digest = m.Platform[hostfiles.WakeItem].SHA256
	}
	s, err := hostfiles.RegistryWake(host, ws)
	if err != nil {
		return s, err
	}
	s.Sequence = m.Seq
	s.WakeDigest = digest
	return s, nil
}

// AdoptHost owns both import and authority replay. Its temporary entry excludes
// ordinary wakes; no activator mutex is held during registry or object I/O.
func (a *Service) AdoptHost(ctx context.Context, rt registry.Route, req Adoption) (AdoptResult, error) {
	b := adoptionBackend(a.backend, rt)
	if b != nil && !b.poolEligible(rt) {
		return Deferred, &errLeaseRefused{reason: hafresh.ReasonPoolIneligible}
	}
	if b == nil || b.Registry == nil || haLegacyRoute(rt) || req.Departure == "" || req.Lifetime == "" || req.Ref == "" || req.IID == "" || !b.self().Complete() {
		return Deferred, registry.ErrHAChanged
	}
	if b.self() != lease.CurrentSelf() {
		return Deferred, registry.ErrHAChanged
	}
	if err := b.haContained(rt); err != nil {
		return Deferred, err
	}
	if err := b.adoptionCurrent(ctx, rt, req); err != nil {
		return Deferred, err
	}
	if !adoptionNames(req.Observed, req.Ref, req.IID, req.Lifetime) {
		return Deferred, registry.ErrHAChanged
	}
	in, _, err := a.dutyInput(ctx, rt)
	if err != nil {
		return Deferred, err
	}
	if in.LocalDenied {
		return Deferred, nil
	}
	a.mu.Lock()
	if a.shuttingDown || a.fences[rt.Host] != 0 || a.disabled(rt) {
		a.mu.Unlock()
		return Deferred, nil
	}
	if live := a.entries[rt.Host]; live != nil {
		awake := a.ownedLocked(live, false) == nil
		a.mu.Unlock()
		if !awake {
			return Deferred, nil
		}
		return a.adoptionAwakeSuccessor(ctx, b, rt, req)
	}
	e := &actEntry{host: rt.Host, route: rt, state: actWaking, ready: make(chan struct{}), duty: true}
	a.putEntryLocked(rt.Host, e)
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.entries[rt.Host] == e {
			a.cancelHeldLegsLocked(e, 0)
			delete(a.entries, rt.Host)
		}
		e.err = ErrDutyDeferred
		close(e.ready)
		a.mu.Unlock()
	}()

	ctx, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(a.lifeCtx, cancel)
	defer func() { stop(); cancel() }()
	reg := b.Registry
	progress, exists, err := reg.HAAdoption(ctx, rt.Host, req.Lifetime, req.Departure)
	if err != nil {
		return Deferred, err
	}
	if exists && (progress.DepartureRef != req.Ref || progress.DepartureIID != req.IID || progress.LockGeneration > req.Observed.Lock.Generation) {
		return Deferred, registry.ErrHAChanged
	}
	read := func() (hafresh.View, error) {
		return lease.ReadLock(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(rt.Host), b.Cfg.Region)
	}
	view := req.Observed
	// A scanner already paid for this staging observation. Acquire still reads
	// and compares its exact revision before any write; replay needs a fresh read.
	if !req.ScanObservation || exists {
		view, err = read()
		if err != nil {
			return Deferred, err
		}
	}
	self := b.self()
	selfMarker := func(v hafresh.View) bool {
		return adoptionNames(v, self.Ref, self.IID, req.Lifetime) && v.Lock.Release != nil && !v.Lock.Release.Clean && v.Lock.Generation == progress.AcquiredGeneration
	}
	phase := func(next string, generation int64, wake *registry.HAWakeImport) error {
		if err := b.adoptionCurrent(ctx, rt, req); err != nil {
			return err
		}
		d, ok, err := reg.HADuty(rt.Host, req.Lifetime)
		if err != nil {
			return err
		}
		if !ok {
			return registry.ErrHAChanged
		}
		old := progress.Phase
		progress.Phase = next
		progress.AcquiredGeneration = generation
		if wake != nil {
			progress.WakeDigest = wake.WakeDigest
			progress.Sequence = wake.Sequence
		}
		ok, err = reg.CompareHAAdoption(ctx, rt.Host, req.Pair, d.Revision, old, progress)
		if err == nil && !ok {
			err = registry.ErrHAChanged
		}
		return err
	}
	if exists && (progress.Phase == "marker_pending" || progress.Phase == "adopted") && selfMarker(view) {
		if progress.Phase == "adopted" {
			if err := b.adoptionCurrent(ctx, rt, req); err != nil {
				return Deferred, err
			}
			_, ok, err := reg.HAAdoption(ctx, rt.Host, req.Lifetime, req.Departure)
			if err != nil {
				return Deferred, err
			}
			if !ok {
				return Deferred, registry.ErrHAChanged
			}
			return AlreadyAdopted, nil
		}
		if err := phase("adopted", progress.AcquiredGeneration, nil); err != nil {
			return Deferred, err
		}
		return Adopted, nil
	}
	// A successor's identity must be bound by the departure controller. A changed
	// lock without that binding remains pending, including a missing lock.
	if view.Lock.Generation > req.Observed.Lock.Generation && a.AdoptionIdentity != nil {
		ref, iid := "", ""
		if m := view.Lock.Release; m != nil {
			ref, iid = m.Box, m.IID
		} else if o, ok := hafresh.ParseOwner(view.Lock.Owner); ok {
			ref, iid = o.Ref, o.IID
		}
		ownPending := exists && ref == self.Ref && iid == self.IID && (view.Lock.Generation == progress.AcquiredGeneration || (progress.Phase == "acquiring" && view.Lock.Generation+1 == progress.AcquiredGeneration)) && progress.Phase != "adopted"
		if !ownPending && !(ref == req.Ref && iid == req.IID) && adoptionNames(view, ref, iid, req.Lifetime) {
			ok, err := a.AdoptionIdentity(ctx, ref, iid)
			if err != nil {
				return Deferred, err
			}
			if ok {
				if err = b.adoptionCurrent(ctx, rt, req); err != nil {
					return Deferred, err
				}
				return Superseded, nil
			}
		}
	}
	departed := view.ETag == req.Observed.ETag && view.Lock.Generation == req.Observed.Lock.Generation && adoptionNames(view, req.Ref, req.IID, req.Lifetime)
	ownReplay := exists && progress.Phase != "adopted" && (view.Lock.Generation == progress.AcquiredGeneration || (progress.Phase == "acquiring" && view.Lock.Generation+1 == progress.AcquiredGeneration)) && adoptionNames(view, self.Ref, self.IID, req.Lifetime)
	if !departed && !ownReplay {
		return Deferred, nil
	}
	if view.Lock.Release == nil && !a.now().After(view.Lock.ExpiresAt) {
		return Deferred, nil
	}
	// An unsettled marker opens a lease term after its write (the acquire
	// would answer held until then).
	if m := view.Lock.Release; m != nil {
		if opens := hafresh.MarkerOpensAt(*m, lease.LeaseTTL); !opens.IsZero() && !a.now().After(opens) {
			return Deferred, nil
		}
	}
	var staged []registry.HAWakeImport
	if !exists {
		s, err := b.adoptionWake(ctx, rt.Host)
		if err != nil {
			return Deferred, err
		}
		if err = b.adoptionCurrent(ctx, rt, req); err != nil {
			return Deferred, err
		}
		staged = append(staged, s)
		s.DepartureRef, s.DepartureIID = req.Ref, req.IID
		s.Lifetime, s.Revision, s.Receipt, s.LockETag, s.LockGeneration = req.Lifetime, req.Revision, req.Departure, req.Observed.ETag, req.Observed.Lock.Generation
		imported, err := reg.ImportHAWake(ctx, rt.Host, req.Pair, s)
		if err != nil {
			return Deferred, err
		}
		if imported == registry.ImportDeferred {
			return Deferred, nil
		}
		progress, exists, err = reg.HAAdoption(ctx, rt.Host, req.Lifetime, req.Departure)
		if err != nil {
			return Deferred, err
		}
		if !exists {
			return Deferred, registry.ErrHAChanged
		}
	}
	// Persist the expected generation before the conditional write. Recovery of
	// this process's held lock waits for expiry and SameBoxEmpty; a wake under
	// the switch's `fast` reads the adoption-held mark below instead and holds
	// the unexpired lock (sameBoxEmptyLive), since this acquire never marks
	// acquiredHere.
	expected := view.Lock.Generation + 1
	if err = phase("acquiring", expected, nil); err != nil {
		return Deferred, err
	}
	ctx = context.WithValue(ctx, adoptionCauseKey{}, req.Ref)
	// No GenerationsFast: adoption keeps today's table under `fast` (safe,
	// only slower). A box that takes no generations lock (Option A:
	// generationsEligible) refuses to adopt one.
	eligible, _ := generationsEligible(haGetenv)
	proofs := hafresh.Proofs{LocalEligible: func() bool { return b.poolEligible(rt) }, SameBoxEmpty: b.sameBoxEmpty(ctx, rt), OwnerTerminated: b.ownerTerminated(ctx, rt), GenerationsEligible: eligible}
	if b.TerminationProofs != nil {
		adapter := *b.TerminationProofs
		adapter.Observe = func(iid string, gone bool, err error) { b.reportTakeover(ctx, rt, iid, gone, err) }
		if b.OwnerTerminated != nil {
			proofs.OwnerTerminated = func(iid string) (bool, error) { return b.OwnerTerminated(ctx, iid) }
		}
		ctx = lease.WithTerminationProof(ctx, &adapter)
	}
	held, err := lease.AcquireHAForDuty(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(rt.Host), b.Cfg.Region, hafresh.Marker{Box: self.Ref, IID: self.IID, Lifetime: req.Lifetime}, proofs, func(v hafresh.View) error {
		if v.ETag != view.ETag || v.Lock.Generation != view.Lock.Generation {
			return ErrDutyDeferred
		}
		if err := b.adoptionCurrent(ctx, rt, req); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return Deferred, err
	}
	// Adoption-held until a release succeeds: a failed one may leave the
	// lock this process's until it expires.
	b.sameBox.markAdoptionHeld(rt.Host)
	release := func(ctx context.Context) error {
		err := held.Release(ctx)
		if err == nil {
			b.sameBox.clearAdoptionHeld(rt.Host)
		}
		return err
	}
	released := false
	defer func() {
		if !released {
			releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = release(releaseCtx)
		}
	}()
	if err = phase("acquired", expected, nil); err != nil {
		return Deferred, err
	}
	// The newly acquired lease's manifest outranks all earlier local progress.
	exact, err := b.adoptionWake(ctx, rt.Host, staged...)
	if err != nil {
		return Deferred, err
	}
	if err = b.adoptionCurrent(ctx, rt, req); err != nil {
		return Deferred, err
	}
	if err = held.Err(); err != nil {
		return Deferred, err
	}
	exact.Lifetime = req.Lifetime
	exact.ExpectedPair = &req.Pair
	if err = reg.ReplaceHAWake(ctx, rt.Host, exact); err != nil {
		return Deferred, err
	}
	if err = phase("marker_pending", expected, &exact); err != nil {
		return Deferred, err
	}
	if err = held.Err(); err != nil {
		return Deferred, err
	}
	released = true
	if err = release(ctx); err != nil {
		return Deferred, err
	}
	view, err = read()
	if err != nil {
		return Deferred, err
	}
	if !selfMarker(view) {
		return Deferred, nil
	}
	if err = phase("adopted", expected, nil); err != nil {
		return Deferred, err
	}
	log.Printf("ha_adoption host=%s cause=departure-finalize generation=%d", rt.Host, expected)
	return Adopted, nil
}

type adoptionCauseKey struct{}

// bindDutyLifetime joins current record facts to the registry's monotonic revision.
func (b *ExecBackend) bindDutyLifetime(ctx context.Context, rt registry.Route, life string) (registry.DutyState, error) {
	return bindDutyLifetime(ctx, b.Registry, rt, life)
}
func bindDutyLifetime(ctx context.Context, store DutyStore, rt registry.Route, life string) (registry.DutyState, error) {
	d, ok, err := store.HADuty(rt.Host, life)
	if err != nil || ok {
		return d, err
	}
	changed, err := store.BindHADuty(ctx, rt.Host, adoptionPair(rt), life, d.Revision)
	if err != nil {
		return d, err
	}
	if !changed {
		return d, registry.ErrHAChanged
	}
	return store.LoadDuty(ctx, rt.Host, life)
}

// A live local holder can discharge a departure without changing its wake state.
func (a *Service) adoptionAwakeSuccessor(ctx context.Context, b *ExecBackend, rt registry.Route, req Adoption) (AdoptResult, error) {
	if a.AdoptionIdentity == nil {
		return Deferred, nil
	}
	v, err := lease.ReadLock(ctx, b.Cfg.Bucket, b.Cfg.hibernatePrefix(rt.Host), b.Cfg.Region)
	if err != nil {
		return Deferred, err
	}
	self := b.self()
	if v.Lock.Release != nil || v.Lock.Generation <= req.Observed.Lock.Generation || !adoptionNames(v, self.Ref, self.IID, req.Lifetime) {
		return Deferred, nil
	}
	bound, err := a.AdoptionIdentity(ctx, self.Ref, self.IID)
	if err != nil {
		return Deferred, err
	}
	if !bound {
		return Deferred, nil
	}
	if err = b.adoptionCurrent(ctx, rt, req); err != nil {
		return Deferred, err
	}
	if !a.HoldsAwake(rt.Host) {
		return Deferred, nil
	}
	return Superseded, nil
}
