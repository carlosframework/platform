// Name settling (#443): the issuer does not order a certificate for a name
// until every other edge in the deployment has had the chance to learn it.
//
// Why. The CA validates one order from several places at once, and DNS for a
// platform name answers with whichever edge is nearest each of them (latency
// or geo routing), so some of those validations arrive at an edge that is not
// the issuer. That edge answers the challenge from the bucket (certsync.go's
// alpnTokenCert and challengeResponse), but only for names it already knows,
// which is the bound that stops a stranger's SNI from turning into bucket
// reads. It learns another box's names from its home map, polled every
// homeMapInterval. The issuer, meanwhile, orders the moment it sees a name:
// the cert warm's wake (#386) runs about a second after a route is minted,
// and a client's first handshake does the same. So on the box that homes a
// new name, the order went out seconds before the other edges could know the
// name, their validations failed, and the order failed with them ("no viable
// challenge type found"). autocert then refuses the name for a minute, the
// warm backs off for an hour, and steering keeps most handshakes on edges
// that never order, so a new host stayed dark for minutes (dev's ie hosts,
// 2026-10-26 to 10-28: five of five).
//
// The rule: a name the issuer first saw less than nameSettleWindow ago is
// not ordered yet. The window is one home map poll plus a margin, which is
// long enough for every other edge to have polled once since the name was
// published. It applies only where there IS another edge (a home map that
// lists another box): a single box has nobody to wait for.
//
// It holds NEW orders only in practice. HostPolicy runs before autocert's
// cache read, so a held name is not served from autocert's cache either; on
// the issuer the mirror and the local cache sit behind autocert
// (certMirror.wrapGetCertificate), so a name that already has a certificate
// (one that moved here) keeps being served through the window.
package edge

import (
	"errors"
	"sync"
	"time"
)

// nameSettleMargin is added to the poll interval to cover the home box's
// edges file write (internal/host's 2 s registry watch plus the put) and the
// other box's own poll, which lists and reads every edges file.
const nameSettleMargin = 15 * time.Second

// nameSettleWindow is how long the issuer waits after first seeing a name
// before it orders for it. Derived from homeMapInterval so the two cannot
// drift apart.
func nameSettleWindow() time.Duration { return homeMapInterval + nameSettleMargin }

// errNameSettling is the hold's sentinel. Its text is generic for
// errNotIssuer's reason: autocert's HTTPHandler writes a HostPolicy error to
// the wire verbatim.
var errNameSettling = errors.New("acme: not available yet")

// settlingError is the hold as HostPolicy returns it, carrying how long is
// left so the cert warm can come back on time rather than on a guess.
type settlingError struct {
	left time.Duration
}

func (e *settlingError) Error() string { return errNameSettling.Error() }

func (e *settlingError) Is(target error) bool { return target == errNameSettling }

// settleLeft extracts the time left from a hold, and false for any other
// error.
func settleLeft(err error) (time.Duration, bool) {
	var se *settlingError
	if errors.As(err, &se) {
		return se.left, true
	}
	return 0, false
}

// nameAges records when this box first saw each name it can order for: its
// own routes and every name another box publishes. The names present when it
// is built are dated zero (always settled), so a restart holds nothing; a
// name that appears later is dated when it was first noticed.
//
// It rebuilds only when the route map or the home map snapshot changes, and
// both are replaced whole rather than edited (Edge.Reload, homeMap.refreshHosts),
// so a pointer comparison is enough and the handshake path pays a map lookup.
// A rebuild drops names that have gone, so the map stays the size of the
// deployment, and a name that comes back is new again.
type nameAges struct {
	now func() time.Time

	mu    sync.Mutex
	own   *map[string]upstream
	homes *homeSnapshot
	first map[string]time.Time
}

func newNameAges(e *Edge, now func() time.Time) *nameAges {
	a := &nameAges{now: now}
	a.mu.Lock()
	a.rebuild(e, true)
	a.mu.Unlock()
	return a
}

// wait is how long until host may be ordered: zero when it may be now.
// A name the tracker has never seen is not held. That covers names that are
// in neither map (the tunnel host) and keeps an unexpected shape on today's
// behaviour rather than holding it forever.
func (a *nameAges) wait(e *Edge, host string) time.Duration {
	if !e.homes.Load().hasPeer() {
		return 0
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rebuild(e, false)
	first, ok := a.first[host]
	if !ok || first.IsZero() {
		return 0
	}
	return max(first.Add(nameSettleWindow()).Sub(a.now()), 0)
}

// rebuild re-reads both name sets when either has changed. Called with a.mu
// held.
func (a *nameAges) rebuild(e *Edge, baseline bool) {
	own := e.upstreams.Load()
	var snap *homeSnapshot
	if hm := e.homes.Load(); hm != nil {
		snap = hm.snapshot()
	}
	if !baseline && own == a.own && snap == a.homes {
		return
	}
	// The first snapshot that comes from a successful read is a baseline of
	// its own: when the boot refresh failed, the map starts empty, and the
	// poll that finally lands is not news about every name in it.
	homesBaseline := baseline || a.homes == nil || !a.homes.read
	a.own, a.homes = own, snap
	now := a.now()
	next := make(map[string]time.Time, len(a.first))
	note := func(h string, old bool) {
		if _, dup := next[h]; dup {
			return
		}
		switch t, ok := a.first[h]; {
		case ok:
			next[h] = t
		case old:
			next[h] = time.Time{}
		default:
			next[h] = now
		}
	}
	if own != nil {
		for h := range *own {
			note(h, baseline)
		}
	}
	if snap != nil {
		for h := range snap.hosts {
			note(h, homesBaseline)
		}
	}
	a.first = next
}

// hasPeer reports whether another box publishes an edges file, which is what
// makes this a deployment with more than one edge. With no box label every
// file counts, which only ever errs towards holding.
func (m *homeMap) hasPeer() bool {
	if m == nil {
		return false
	}
	for _, f := range m.snapshot().files {
		if f.Box != "" && f.Box != m.self {
			return true
		}
	}
	return false
}

// holdIfSettling is HostPolicy's last step on the issuer.
func (a *nameAges) holdIfSettling(e *Edge, host string) error {
	if left := a.wait(e, host); left > 0 {
		return &settlingError{left: left}
	}
	return nil
}
