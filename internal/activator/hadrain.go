package activator

import "sync/atomic"

// Planned-handover drain state, as the activator reads it (region HA spec
// §25.4 steps 1 and 4, §25.5 "Silence"). The box's own state lives with the
// agent, which publishes it in its edges file (internal/host); peers' states
// come from this edge's fold of their files. Both are sources set once at
// wiring; unset, nothing drains and nothing changes.
//
// The drain withdraws placement only. Name authority, admission and holder
// reachability are unchanged: a draining box still answers as a holder and
// a forwarder.
type drainSources struct {
	local atomic.Pointer[func() bool]
	peer  atomic.Pointer[func(ref string) bool]
}

// SetDrainingSource sets where IsDraining reads this box's own drain state.
func (a *Service) SetDrainingSource(fn func() bool) {
	if fn == nil {
		a.drain.local.Store(nil)
		return
	}
	a.drain.local.Store(&fn)
}

// IsDraining is whether this box is in the drain state: it then places
// nothing on itself (§25.4 step 1), from the moment the state is set, before
// its own publication folds back.
func (a *Service) IsDraining() bool {
	fn := a.drain.local.Load()
	return fn != nil && (*fn)()
}

// SetPeerDrainView sets how the activator learns that another box is in
// the drain state: the edge's fold of that box's edges file.
func (a *Service) SetPeerDrainView(fn func(ref string) bool) {
	if fn == nil {
		a.drain.peer.Store(nil)
		return
	}
	a.drain.peer.Store(&fn)
}

// peerDraining is whether ref's folded edges file says it is draining.
func (a *Service) peerDraining(ref string) bool {
	fn := a.drain.peer.Load()
	return ref != "" && fn != nil && (*fn)(ref)
}

// DropHoldersNaming forgets every holder-cache entry naming ref. The edge
// calls it when its fold first sees ref's file say drained (§25.4 step 4):
// no lease names ref any more, so nothing should be forwarded there as to
// a holder.
func (a *Service) DropHoldersNaming(ref string) {
	a.holders.dropRef(ref)
}

// AllowHoldersNaming ends DropHoldersNaming's refusal of ref: the edge's
// fold sees ref's file no longer say drained (a later publication: a
// cancelled drain, or a restarted member that serves again).
func (a *Service) AllowHoldersNaming(ref string) {
	a.holders.allowRef(ref)
}
