package edge

// The hub's open upgrades (tunnel WebSockets, #471 spec §4.6.1, §4.6.2,
// §4.8): what a request was admitted under, the registry of upgraded
// streams the hub has open on each channel connection, and the one object
// that owns each of them, released exactly once.
//
// The lock rules (§4.6.1): openUpgrades.mu is never held together with
// TunnelHub.mu or e.upgradesMu, and nothing runs under it but map
// operations and upgradeSelection, which reads the atomically loaded
// routing table and takes only leaf locks (the home map's snapshot read
// lock, the log throttle). A release closes streams, so it never runs under
// the lock.

import (
	"context"
	"errors"
	"io"
	"sync"
	"sync/atomic"
)

// tunnelUpgradeCap is how many upgraded streams the hub keeps open on one
// channel connection (spec §4.8). With tunnelclient.DefaultLimits it keeps
// both halves of the invariant TestLimitsInvariant asserts: below
// MaxStreams, so plain requests always have stream slots, and within
// ConnWindow less PlainHeadroom, so plain request bodies always have
// connection credit.
const tunnelUpgradeCap = 128

// tenancy is what a served host was admitted under (spec §4.6.1): the
// dispatch arm, and the account, app and fleet, link or tunnel the arm
// sends it to. Reload sets it on the upstreams it builds for ArmForward,
// ArmFleet and ArmReplica (from FleetArmVerdict's Arm, which picks the
// fleet), for ArmLink (the same, which picks the link), and for ArmTunnel
// (from the row); every other entry has the zero tenancy. An upgrade is
// matched against it whole (reserveUpgrade), so a link's upgrade is held to
// its link exactly as a fleet's is to its fleet. An
// alias copies its source's entry, and so its tenancy. Nothing else
// computes it.
type tenancy struct {
	Arm                               Arm
	Account, App, Fleet, Tunnel, Link string
}

// upgradeAdmission is what the hub's upgrade branch admitted a request
// under: its host and path, and the tenancy of the map entry it was
// dispatched on. The transport re-checks it against the map when it
// reserves (reserveUpgrade).
type upgradeAdmission struct {
	Host, Path string
	Tenancy    tenancy
}

type upgradeAdmissionKey struct{}

// withUpgradeAdmission puts a on ctx, for the tunnel transport.
func withUpgradeAdmission(ctx context.Context, a upgradeAdmission) context.Context {
	return context.WithValue(ctx, upgradeAdmissionKey{}, a)
}

// upgradeAdmissionFrom reads the admission withUpgradeAdmission put on ctx.
func upgradeAdmissionFrom(ctx context.Context) (upgradeAdmission, bool) {
	a, ok := ctx.Value(upgradeAdmissionKey{}).(upgradeAdmission)
	return a, ok
}

var (
	// errTenancyStale: the map no longer serves the admission's host and
	// path for the tenancy it was admitted under.
	errTenancyStale = errors.New("edge: the upgrade's route no longer has the tenancy it was admitted under")
	// errTunnelBusy: the channel connection has tunnelUpgradeCap upgrades
	// open.
	errTunnelBusy = errors.New("edge: the channel has its maximum of open upgrades")
	// errTunnelNoUpgrade: the channel did not advertise the upgrade
	// capability when it registered.
	errTunnelNoUpgrade = errors.New("edge: the channel's box cannot carry upgrades")
	// errNoAdmission: an upgrade reached the transport without coming
	// through the upgrade branch.
	errNoAdmission = errors.New("edge: an upgrade with no admission")
)

// openUpgrades is the hub's registry of reserved upgrades: by host, for
// the sweep, and counted per channel connection, for the cap. A count is
// keyed by the connection itself, so a replaced connection's streams,
// which fail and release, decrement the old entry, which goes at zero.
type openUpgrades struct {
	mu      sync.Mutex
	byHost  map[string]map[*upgradeReservation]struct{}
	perConn map[*tunnelConn]int

	// beforeReserve and afterInsert are test seams in reserveUpgrade, nil
	// in production: one runs before it takes mu, the other after it has
	// inserted a reservation and dropped mu, before it returns.
	beforeReserve, afterInsert func()
}

// releaser names who released a reservation first. Tests read it;
// production never does.
type releaser int

const (
	relNone      releaser = iota // not released
	relTransport                 // the transport, on its own error paths
	relBody                      // the response body's Close
	relBackstop                  // the inbound request's end
	relSweep                     // a Reload that no longer serves its tenancy
)

// upgradeReservation is one upgraded stream's hold on its channel (spec
// §4.6.2). It is taken by reserveUpgrade and released by release, exactly
// once, whichever of its releasers comes first.
type upgradeReservation struct {
	reg  *openUpgrades
	host string
	path string
	ten  tenancy
	tc   *tunnelConn
	// sel is the admitting request's context: the sweep selects host and
	// path again as that request was selected (upgradeSelection).
	sel context.Context

	cancel context.CancelFunc // the stream's context
	once   sync.Once
	first  atomic.Int32 // the releaser that acted

	mu           sync.Mutex // guards the fields below against release
	released     bool
	pipe, body   io.Closer
	stopBackstop func() bool
}

// attach gives the reservation the stream's pipe and response body, either
// of which may be nil, for release to close. Attached after the release,
// they are closed at once.
func (r *upgradeReservation) attach(pipe, body io.Closer) {
	r.mu.Lock()
	if !r.released {
		r.pipe, r.body = pipe, body
		r.mu.Unlock()
		return
	}
	r.mu.Unlock()
	closeAll(pipe, body)
}

func closeAll(cs ...io.Closer) {
	for _, c := range cs {
		if c != nil {
			c.Close()
		}
	}
}

// release ends the reservation, once: it cancels the stream's context,
// closes the attached pipe and body, takes the reservation out of the
// registry, gives its channel's slot back and stops the backstop. Later
// calls do nothing.
//
// The context goes first. x/net's response body Close returns at once only
// when the stream's context has ended; otherwise it waits for the stream's
// cleanup, which a stuck tunnel never lets finish.
func (r *upgradeReservation) release(by releaser) {
	r.once.Do(func() {
		r.first.Store(int32(by))
		r.cancel()
		r.mu.Lock()
		r.released = true
		pipe, body, stop := r.pipe, r.body, r.stopBackstop
		r.mu.Unlock()
		closeAll(pipe, body)
		r.reg.remove(r)
		if stop != nil {
			stop()
		}
	})
}

// firstReleaser is the releaser whose call acted, relNone before any.
func (r *upgradeReservation) firstReleaser() releaser { return releaser(r.first.Load()) }

// remove takes r out of the registry and gives its slot back. It runs
// once per reservation, from release; the sweep may have taken r out of
// byHost already.
func (o *openUpgrades) remove(r *upgradeReservation) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if set := o.byHost[r.host]; set != nil {
		delete(set, r)
		if len(set) == 0 {
			delete(o.byHost, r.host)
		}
	}
	if n := o.perConn[r.tc] - 1; n > 0 {
		o.perConn[r.tc] = n
	} else {
		delete(o.perConn, r.tc)
	}
}

// reserveUpgrade takes a reservation for an admitted upgrade on channel
// connection tc, or refuses it. Under the registry's lock, the current map
// must still serve a's host and path for a's tenancy (else errTenancyStale),
// selected as the inbound request was (upgradeSelection: a case 3 path
// target keeps its upgrade while its front holds), and tc must have fewer
// than capN upgrades open (else errTunnelBusy).
// Nothing is held after a refusal.
//
// It returns the reservation and the stream's context, which release
// cancels: the caller runs the stream under it. A backstop on inbound, the
// request's context, releases the reservation when the request ends,
// whatever happened to the response.
func (e *Edge) reserveUpgrade(inbound context.Context, a upgradeAdmission, tc *tunnelConn, capN int) (*upgradeReservation, context.Context, error) {
	o := &e.open
	if o.beforeReserve != nil {
		o.beforeReserve()
	}
	o.mu.Lock()
	up, ok := e.upgradeSelection(inbound, a.Host, a.Path)
	if !ok || a.Tenancy.Arm == ArmNone || up.tenancy != a.Tenancy {
		o.mu.Unlock()
		return nil, nil, errTenancyStale
	}
	if o.perConn[tc] >= capN {
		o.mu.Unlock()
		return nil, nil, errTunnelBusy
	}
	ctx, cancel := context.WithCancel(inbound)
	r := &upgradeReservation{reg: o, host: a.Host, path: a.Path, ten: a.Tenancy, tc: tc, sel: inbound, cancel: cancel}
	if o.byHost == nil {
		o.byHost = make(map[string]map[*upgradeReservation]struct{})
	}
	if o.perConn == nil {
		o.perConn = make(map[*tunnelConn]int)
	}
	if o.byHost[a.Host] == nil {
		o.byHost[a.Host] = make(map[*upgradeReservation]struct{})
	}
	o.byHost[a.Host][r] = struct{}{}
	o.perConn[tc]++
	o.mu.Unlock()
	if o.afterInsert != nil {
		o.afterInsert()
	}

	stop := context.AfterFunc(inbound, func() { r.release(relBackstop) })
	r.mu.Lock()
	if r.released {
		r.mu.Unlock()
		stop()
	} else {
		r.stopBackstop = stop
		r.mu.Unlock()
	}
	return r, ctx, nil
}

// sweepUpgrades closes every open upgrade the current map no longer serves
// for the tenancy it was admitted under (spec §4.6.1): its host and path,
// selected as the admitting request was (upgradeSelection), no longer
// resolve, or resolve to an upstream with another tenancy. Reload
// calls it right after its swap, under reloadMu, so it judges against the
// map that Reload published.
//
// Under the registry's lock it only looks up and deletes; each lost
// reservation is then released on its own goroutine, after the lock is
// dropped, because a release closes streams and a Reload must never wait
// on the network. release's own remove tolerates the byHost entry being
// gone and gives the channel's slot back once.
func (e *Edge) sweepUpgrades() {
	o := &e.open
	var lost []*upgradeReservation
	o.mu.Lock()
	for host, set := range o.byHost {
		for r := range set {
			if up, ok := e.upgradeSelection(r.sel, r.host, r.path); ok && up.tenancy == r.ten {
				continue
			}
			delete(set, r)
			lost = append(lost, r)
		}
		if len(set) == 0 {
			delete(o.byHost, host)
		}
	}
	o.mu.Unlock()
	for _, r := range lost {
		go r.release(relSweep)
	}
}
