package activator

import (
	"bytes"
	"context"
	"crypto/sha256"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/carlosframework/platform/internal/boxchoice"
	"github.com/carlosframework/platform/internal/hafresh"
	"github.com/carlosframework/platform/internal/provision"
	"github.com/carlosframework/platform/internal/registry"
	"github.com/carlosframework/platform/internal/schedule"
)

type DutyDecision uint8

const (
	Defer       DutyDecision = iota
	DutyAttempt              // Attempt is already the swap API's type name.
	Inspect
	AdvanceOldTick
)
const (
	DutyLocalRelease = "local-release"
	DutyAdopted      = "adopted"
)

// ErrDutyDeferred is internal background control flow, never a visitor refusal.
var ErrDutyDeferred = schedule.ErrDutyDeferred

type DutyInput struct {
	HA                                             bool
	Host, Lifetime                                 string
	Self                                           hafresh.Self
	OwnedAwake, LocalDenied, ViewKnown, Suppressed bool
	Basis                                          string
	Eligible                                       []string
	Observed                                       *hafresh.View
}

func DecideDuty(i DutyInput) DutyDecision {
	if i.LocalDenied {
		return Defer
	}
	if !i.HA {
		return DutyAttempt
	}
	if i.OwnedAwake {
		return DutyAttempt
	}
	if i.Lifetime == "" || i.Self.Ref == "" || i.Self.IID == "" {
		return Defer
	}
	if i.Suppressed {
		return Defer
	}
	if v := i.Observed; v != nil {
		if v.Absent {
			winner, ok := dutyHRW(i.Host, i.Eligible)
			if i.ViewKnown && ok && winner == i.Self.Ref {
				return DutyAttempt
			}
		} else if m := v.Lock.Release; m != nil {
			if v.HAOn() && m.V == 1 && m.Lifetime == i.Lifetime && m.Box == i.Self.Ref && m.IID == i.Self.IID {
				return DutyAttempt
			}
		} else if o, ok := hafresh.ParseOwner(v.Lock.Owner); ok && o.HA && o.Ref == i.Self.Ref && o.IID == i.Self.IID {
			return DutyAttempt
		}
		return Defer
	}
	if i.Basis == DutyLocalRelease || i.Basis == DutyAdopted {
		return DutyAttempt
	}
	// Discovery can recognize a self release even without a usable view.
	// The acquire callback refuses an absent lock unless self wins HRW.
	return Inspect
}

func DutyForTick(d DutyDecision, t registry.Timer, now time.Time) DutyDecision {
	if d == Defer && schedule.OldDutyTick(t, now) {
		return AdvanceOldTick
	}
	return d
}

// DutyStore is the B2 persistence boundary. CompareDuty must guard the host's
// current lifetime and revision atomically; a mismatch returns false.
// A pending import must never be stored as DutyAdopted.
type DutyStore interface {
	Get(string) (*registry.Route, error)
	HADuty(string, string) (DutyState, bool, error)
	BindHADuty(context.Context, string, registry.Pair, string, uint64) (bool, error)
	LoadDuty(context.Context, string, string) (DutyState, error)
	CompareDuty(context.Context, string, string, uint64, DutyState) (bool, error)
}

type DutyState = registry.DutyState

type localDuties struct {
	mu     sync.Mutex
	states map[string]DutyState
	view   func(registry.Route) boxchoice.WakeSnapshot
	epochs map[string]uint64
}

type dutyContextKey struct{}
type dutyAcquiredKey struct{}
type dutyRestriction struct{ allow func(hafresh.View) error }

func (a *Service) SetDutyView(view func(registry.Route) boxchoice.WakeSnapshot) {
	a.duties.mu.Lock()
	a.duties.view = view
	a.duties.mu.Unlock()
}

// InvalidateDutyHolder is called after confirmation, outside confirmer locks.
func (a *Service) InvalidateDutyHolder(ref, iid string) {
	a.duties.mu.Lock()
	defer a.duties.mu.Unlock()
	if a.duties.epochs == nil {
		a.duties.epochs = map[string]uint64{}
	}
	a.duties.epochs[ref+"\x00"+iid]++
}

func dutyBackend(b Backend, rt registry.Route) interface {
	isHA(context.Context, registry.Route) (provision.LifetimeEntry, bool, error)
	self() hafresh.Self
} {
	switch b := b.(type) {
	case *SplitBackend:
		return dutyBackend(b.pick(rt), rt)
	case interface {
		isHA(context.Context, registry.Route) (provision.LifetimeEntry, bool, error)
		self() hafresh.Self
	}:
		return b
	}
	return nil
}

func (a *Service) dutyState(ctx context.Context, host, life string) (DutyState, error) {
	if a.DutyStore != nil {
		rt, err := a.DutyStore.Get(host)
		if err != nil {
			return DutyState{}, err
		}
		if rt == nil {
			return DutyState{}, registry.ErrHAChanged
		}
		b := dutyBackend(a.backend, *rt)
		if b == nil {
			return DutyState{}, registry.ErrHAChanged
		}
		current, ha, err := b.isHA(ctx, *rt)
		if err != nil {
			return DutyState{}, err
		}
		if !ha || current.ID != life {
			return DutyState{}, registry.ErrHAChanged
		}
		return bindDutyLifetime(ctx, a.DutyStore, *rt, life)
	}
	a.duties.mu.Lock()
	defer a.duties.mu.Unlock()
	return a.duties.states[host+"\x00"+life], nil
}
func (a *Service) saveDuty(ctx context.Context, host, life string, old DutyState, next DutyState) error {
	if a.DutyStore != nil {
		ok, err := a.DutyStore.CompareDuty(ctx, host, life, old.Revision, next)
		if err != nil {
			return err
		}
		if !ok {
			return ErrDutyDeferred
		}
		return nil
	}
	a.duties.mu.Lock()
	defer a.duties.mu.Unlock()
	if a.duties.states == nil {
		a.duties.states = map[string]DutyState{}
	}
	key := host + "\x00" + life
	if a.duties.states[key].Revision != old.Revision {
		return ErrDutyDeferred
	}
	next.Revision = old.Revision + 1
	a.duties.states[key] = next
	return nil
}

func (a *Service) dutyInput(ctx context.Context, rt registry.Route) (DutyInput, DutyState, error) {
	i := DutyInput{Host: rt.Host}
	if !a.LocalEligible(rt) {
		i.LocalDenied = true
		return i, DutyState{}, nil
	}
	if haLegacyRoute(rt) {
		return i, DutyState{}, nil
	}
	b := dutyBackend(a.backend, rt)
	if b == nil {
		i.HA = rt.HA
		return i, DutyState{}, nil
	}
	life, ha, err := b.isHA(ctx, rt)
	if err != nil {
		return i, DutyState{}, err
	}
	i.HA = ha
	i.Lifetime = life.ID
	if !ha {
		return i, DutyState{}, nil
	}
	i.Self = b.self()
	i.Lifetime = life.ID
	i.OwnedAwake = a.HoldsAwake(rt.Host)
	a.mu.Lock()
	i.LocalDenied = a.shuttingDown || a.fences[rt.Host] != 0 || a.disabled(rt)
	a.mu.Unlock()
	// A draining box starts no duty and adopts nothing (§25.4 step 1).
	i.LocalDenied = i.LocalDenied || a.IsDraining()
	i.LocalDenied = i.LocalDenied || rt.Replica || rt.Tunnel != "" || rt.ImportGate != "" || (rt.Status != "" && rt.Status != "ready")
	a.duties.mu.Lock()
	view := a.duties.view
	a.duties.mu.Unlock()
	var snap boxchoice.WakeSnapshot
	if view != nil {
		snap = view(rt)
	}
	i.LocalDenied = i.LocalDenied || snap.LocalDenied
	i.ViewKnown = snap.Usable
	for _, c := range snap.Serving {
		i.Eligible = append(i.Eligible, c.BoxID)
	}
	st, err := a.dutyState(ctx, rt.Host, life.ID)
	if err != nil {
		return i, st, err
	}
	i.Basis = st.Basis
	if st.HolderRef != "" {
		key := a.dutyViewKey(snap, st.HolderRef, st.HolderIID)
		i.Suppressed = st.ViewKey == key
		// Missing evidence cannot turn an outage into repeated lock probes.
		if !snap.Usable {
			i.Suppressed = st.HolderEpoch == a.dutyEpoch(st.HolderRef, st.HolderIID)
		}
	}
	if !st.NotBefore.IsZero() {
		i.Suppressed = a.now().Before(st.NotBefore)
	}
	return i, st, nil
}

func (a *Service) dutyViewKey(s boxchoice.WakeSnapshot, ref, iid string) string {
	epoch := a.dutyEpoch(ref, iid)
	if ref != "" && ref != "@unknown" {
		present := false
		if s.Peers != nil {
			present = s.Peers[ref]
		} else {
			for _, c := range s.Serving {
				if c.BoxID == ref {
					present = true
				}
			}
		}
		return strconv.FormatBool(present) + "/" + strconv.FormatUint(epoch, 10)
	}
	refs := make([]string, 0, len(s.Serving))
	for _, c := range s.Serving {
		refs = append(refs, c.BoxID)
	}
	slices.Sort(refs)
	return strings.Join(refs, "\x00") + "/" + strconv.FormatUint(epoch, 10)
}

func (a *Service) Duty(ctx context.Context, rt registry.Route) (DutyDecision, error) {
	i, _, err := a.dutyInput(ctx, rt)
	if err != nil {
		return Defer, err
	}
	return DecideDuty(i), nil
}

func (a *Service) restrictDuty(ctx context.Context, rt registry.Route) (context.Context, error) {
	i, st, err := a.dutyInput(ctx, rt)
	if err != nil {
		return ctx, err
	}
	if DecideDuty(i) == Defer {
		return ctx, dutyRefusal(i, st)
	}
	return context.WithValue(ctx, dutyContextKey{}, dutyRestriction{allow: func(v hafresh.View) error { return a.allowDuty(ctx, rt, i.Lifetime, v) }}), nil
}

func (a *Service) allowDuty(ctx context.Context, rt registry.Route, lifetime string, v hafresh.View) error {
	i, st, err := a.dutyInput(ctx, rt)
	if err != nil {
		return err
	}
	if !i.HA || (lifetime != "" && i.Lifetime != lifetime) {
		return ErrDutyDeferred
	}
	if DecideDuty(i) == Defer {
		return dutyRefusal(i, st)
	}
	i.Observed = &v
	if DecideDuty(i) == DutyAttempt {
		if !v.Absent && v.Lock.Release == nil && !a.now().After(v.Lock.ExpiresAt) {
			next := st
			next.NotBefore = v.Lock.ExpiresAt.Add(time.Nanosecond)
			if err := a.saveDuty(ctx, rt.Host, i.Lifetime, st, next); err != nil {
				return err
			}
			return ErrDutyDeferred
		}
		return nil
	}
	ref, iid := "", ""
	if m := v.Lock.Release; m != nil {
		ref, iid = m.Box, m.IID
	} else if o, ok := hafresh.ParseOwner(v.Lock.Owner); ok && o.HA {
		ref, iid = o.Ref, o.IID
	}
	a.duties.mu.Lock()
	view := a.duties.view
	a.duties.mu.Unlock()
	var snap boxchoice.WakeSnapshot
	if view != nil {
		snap = view(rt)
	}
	next := DutyState{HolderRef: ref, HolderIID: iid, ViewKey: a.dutyViewKey(snap, ref, iid), HolderEpoch: a.dutyEpoch(ref, iid)}
	if ref == "" {
		next.HolderRef = "@unknown"
		next.ViewKey = a.dutyViewKey(snap, "@unknown", "")
	}
	if err := a.saveDuty(ctx, rt.Host, i.Lifetime, st, next); err != nil {
		return err
	}
	i.Suppressed = true
	return dutyRefusal(i, next)
}

func dutyRefusal(i DutyInput, st DutyState) error {
	if i.LocalDenied || i.OwnedAwake || i.Lifetime == "" || i.Self.Ref == "" || i.Self.IID == "" || !i.Suppressed || !st.NotBefore.IsZero() {
		return ErrDutyDeferred
	}
	if st.HolderRef != "" && st.HolderRef != "@unknown" && (st.HolderRef != i.Self.Ref || st.HolderIID != i.Self.IID) {
		return schedule.ErrDutyNotOwner
	}
	return ErrDutyDeferred
}

// WithDuty wakes through the ordinary singleflight and holds the resulting
// lease while work runs. Restored secrets therefore precede producer writes.
func (a *Service) WithDuty(ctx context.Context, rt registry.Route, work func(context.Context) error) error {
	call, err := a.restrictDuty(ctx, rt)
	if err != nil {
		return err
	}
	// A provisioned instance can discover sticky HA only at its lock read.
	// Complete that ordinary wake before producer writes even when the cached
	// record currently says legacy. Other route kinds retain their old path.
	if haLegacyRoute(rt) || (!rt.ActivatorOwned() && !rt.IsSidecar()) {
		return work(call)
	}
	done, err := a.begin(call, rt, false, nil)
	if err != nil {
		return err
	}
	defer done()
	if !a.HoldsAwake(rt.Host) {
		return ErrDutyDeferred
	}
	err = work(call)
	if err == nil && !a.HoldsAwake(rt.Host) {
		return ErrDutyDeferred
	}
	return err
}

func (a *Service) rememberDutyRelease(ctx context.Context, rt registry.Route, m hafresh.Marker) {
	if m.Lifetime == "" {
		return
	}
	st, err := a.dutyState(ctx, rt.Host, m.Lifetime)
	if err != nil {
		return
	}
	_ = a.saveDuty(ctx, rt.Host, m.Lifetime, st, DutyState{Basis: DutyLocalRelease})
}

func dutyHRW(host string, refs []string) (string, bool) {
	best := ""
	var score [32]byte
	for _, ref := range refs {
		if ref == "" {
			continue
		}
		h := sha256.Sum256([]byte(host + "\x00" + ref))
		cmp := bytes.Compare(h[:], score[:])
		if best == "" || cmp > 0 || (cmp == 0 && ref < best) {
			best = ref
			score = h
		}
	}
	return best, best != ""
}

func (a *Service) dutyEpoch(ref, iid string) uint64 {
	a.duties.mu.Lock()
	defer a.duties.mu.Unlock()
	return a.duties.epochs[ref+"\x00"+iid]
}

// A visitor may take a host previously suppressed here. Forget that peer
// as soon as the acquire succeeds, even if a later wake step fails.
func (a *Service) rememberDutyAcquired(ctx context.Context, rt registry.Route, m hafresh.Marker) {
	if m.Lifetime == "" {
		return
	}
	st, err := a.dutyState(ctx, rt.Host, m.Lifetime)
	if err != nil {
		return
	}
	_ = a.saveDuty(ctx, rt.Host, m.Lifetime, st, DutyState{Basis: "local-holder"})
}
